package e2efixture

import (
	"context"
	"io"
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"k8s.io/apimachinery/pkg/util/wait"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	sandboxapi "github.com/kagent-dev/kagent/go/api/sandbox"
)

// Sandboxes creates and drives Sandboxes from one SandboxTemplate.
type Sandboxes struct {
	Client    apiv1.SandboxServiceClient
	Processes guestpb.ProcessServiceClient
	Files     guestpb.FileSystemServiceClient
	System    apiv1.SystemServiceClient
	Template  *apiv1.ResourceReference
}

// NewSandboxes creates a SandboxTemplate named ref for the digest-pinned image
// on the worker pool, through the public API, and deletes it on cleanup.
func NewSandboxes(ctx context.Context, t *testing.T, conn *grpc.ClientConn, ref *apiv1.ResourceReference, image, pool string) *Sandboxes {
	t.Helper()
	value, err := structpb.NewStruct(map[string]any{
		"spec": map[string]any{
			"workload": map[string]any{"image": image},
			"substrate": map[string]any{
				"workerPoolRef":  map[string]any{"name": pool},
				"snapshotPolicy": map[string]any{"location": "s3://ate-snapshots/" + ref.Namespace},
			},
		},
	})
	require.NoError(t, err)
	catalog := apiv1.NewSandboxTemplateServiceClient(conn)
	_, err = catalog.CreateSandboxTemplate(ctx, &apiv1.CreateSandboxTemplateRequest{
		Ref: ref, Resource: &apiv1.StructuredObject{ApiVersion: "api.kagent.dev/v1alpha3", Kind: "SandboxTemplate", Value: value},
	})
	require.NoError(t, err, "create SandboxTemplate")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(OutgoingContext(context.Background()), time.Minute)
		defer cancel()
		_, err := catalog.DeleteSandboxTemplate(cleanup, &apiv1.DeleteSandboxTemplateRequest{Ref: ref})
		if status.Code(err) != codes.NotFound {
			require.NoError(t, err)
		}
	})
	return &Sandboxes{Client: apiv1.NewSandboxServiceClient(conn), Processes: guestpb.NewProcessServiceClient(conn), Files: guestpb.NewFileSystemServiceClient(conn), Template: ref, System: apiv1.NewSystemServiceClient(conn)}
}

// Create creates a Sandbox that expires after ttl, deletes it on cleanup, and
// waits until it is READY.
func (s *Sandboxes) Create(ctx context.Context, t *testing.T, ttl time.Duration) *apiv1.Sandbox {
	t.Helper()
	request := &apiv1.CreateSandboxRequest{SandboxTemplate: s.Template, RequestId: uuid.NewString(), Ttl: durationpb.New(ttl)}
	var instance *apiv1.Sandbox
	var lastErr error
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		response, err := s.Client.CreateSandbox(ctx, request)
		lastErr = err
		if status.Code(err) == codes.FailedPrecondition {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		instance = response.GetSandbox()
		return true, nil
	})
	require.NoError(t, err, "SandboxTemplate %s/%s did not prepare; last create error: %v", s.Template.Namespace, s.Template.Name, lastErr)
	t.Logf("sandbox %s: %s (%s)", instance.Id, instance.State, instance.Operation)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(OutgoingContext(context.Background()), time.Minute)
		defer cancel()
		_, err := s.Client.DeleteSandbox(ctx, &apiv1.DeleteSandboxRequest{SandboxId: instance.Id})
		require.NoError(t, err)
	})
	return s.Wait(ctx, t, instance.Id, apiv1.RuntimeState_RUNTIME_STATE_READY)
}

// Wait waits up to two minutes for the Sandbox to reach state with no
// operation in progress.
func (s *Sandboxes) Wait(ctx context.Context, t *testing.T, id string, state apiv1.RuntimeState) *apiv1.Sandbox {
	t.Helper()
	var current *apiv1.Sandbox
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		response, err := s.Client.GetSandbox(ctx, &apiv1.GetSandboxRequest{SandboxId: id})
		if err != nil {
			return false, err
		}
		current = response.GetSandbox()
		return current.State == state && current.Operation == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, nil
	})
	require.NoError(t, err, "sandbox %s did not reach %s; last sandbox: %v", id, state, current)
	return current
}

// GuestContext routes guest API calls in ctx to the Sandbox id.
func GuestContext(ctx context.Context, id string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, sandboxapi.IDHeader, id)
}

// Read returns the contents of a file in the Sandbox.
func (s *Sandboxes) Read(ctx context.Context, t *testing.T, id, path string) []byte {
	t.Helper()
	stream, err := s.Files.ReadFile(GuestContext(ctx, id), &guestpb.ReadFileRequest{Path: path})
	require.NoError(t, err)
	var data []byte
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return data
		}
		require.NoError(t, err)
		data = append(data, chunk.GetChunk()...)
	}
}

// Write writes data to a file in the Sandbox in one chunk.
func (s *Sandboxes) Write(ctx context.Context, t *testing.T, id, path string, data []byte) {
	t.Helper()
	writer, err := s.Files.WriteFile(GuestContext(ctx, id))
	require.NoError(t, err)
	require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Path: path, Mode: 0o600}))
	require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Chunk: data}))
	written, err := writer.CloseAndRecv()
	require.NoError(t, err)
	require.EqualValues(t, len(data), written.BytesWritten)
}

// Run runs command in the Sandbox until it exits and returns its stdout and stderr.
func (s *Sandboxes) Run(ctx context.Context, t *testing.T, id string, command ...string) (string, string) {
	t.Helper()
	process, err := s.Processes.StartProcess(GuestContext(ctx, id), &guestpb.StartProcessRequest{Command: command})
	require.NoError(t, err)
	outputs, err := s.Processes.StreamProcessOutput(GuestContext(ctx, id), &guestpb.StreamProcessOutputRequest{ProcessId: process.ProcessId, Follow: true})
	require.NoError(t, err)
	var stdout, stderr []byte
	for {
		chunk, err := outputs.Recv()
		if err == io.EOF {
			return string(stdout), string(stderr)
		}
		require.NoError(t, err)
		stdout = append(stdout, chunk.GetStdout()...)
		stderr = append(stderr, chunk.GetStderr()...)
	}
}
