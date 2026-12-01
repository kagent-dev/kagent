package e2e_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"testing"
	"time"

	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

type sandboxFixture struct {
	*e2efixture.Sandboxes
	ctx       context.Context
	client    apiv1.SandboxServiceClient
	processes guestpb.ProcessServiceClient
	files     guestpb.FileSystemServiceClient
	template  *apiv1.ResourceReference
	system    apiv1.SystemServiceClient
}

func newSandboxFixture(t *testing.T) *sandboxFixture {
	t.Helper()
	target := interactionTarget(t)
	image := kagentenv.E2ERuntimeImage.Get()
	require.NotEmpty(t, image, "KAGENT_E2E_RUNTIME_IMAGE must be set to a digest-pinned Go ADK image")
	namespace := kagentenv.E2ESandboxNamespace.Get()
	if namespace == "" {
		namespace = kagentenv.E2ESandboxNamespace.DefaultValue()
	}
	pool := kagentenv.E2ESandboxWorkerPool.Get()
	if pool == "" {
		pool = kagentenv.E2ESandboxWorkerPool.DefaultValue()
	}
	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "x-user-id", e2efixture.UserID), 6*time.Minute)
	t.Cleanup(cancel)
	ref := &apiv1.ResourceReference{Namespace: namespace, Name: "scratch-" + uuid.NewString()[:8]}
	sandboxes := e2efixture.NewSandboxes(ctx, t, e2efixture.Conn(t, target), ref, image, pool)
	return &sandboxFixture{Sandboxes: sandboxes, ctx: ctx, client: sandboxes.Client, processes: sandboxes.Processes, files: sandboxes.Files, template: ref, system: sandboxes.System}
}

func (f *sandboxFixture) create(t *testing.T, ttl time.Duration) *apiv1.Sandbox {
	t.Helper()
	return f.Create(f.ctx, t, ttl)
}

func (f *sandboxFixture) wait(t *testing.T, id string, state apiv1.RuntimeState) *apiv1.Sandbox {
	t.Helper()
	return f.Wait(f.ctx, t, id, state)
}

func (f *sandboxFixture) guestContext(id string) context.Context {
	return e2efixture.GuestContext(f.ctx, id)
}

func (f *sandboxFixture) read(t *testing.T, id, path string) []byte {
	t.Helper()
	return f.Read(f.ctx, t, id, path)
}

func TestSandboxLifecycle(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	sandbox := f.create(t, 5*time.Minute)
	id := sandbox.Id
	other := metadata.NewOutgoingContext(f.ctx, metadata.Pairs("x-user-id", "another-owner"))
	_, err := f.client.GetSandbox(other, &apiv1.GetSandboxRequest{SandboxId: id})
	require.Equal(t, codes.NotFound, status.Code(err))
	listed, err := f.client.ListSandboxes(other, &apiv1.ListSandboxesRequest{})
	require.NoError(t, err)
	require.Empty(t, listed.Sandboxes)

	data := bytes.Repeat([]byte{0, 1, 2, 255, 'a'}, 65000)
	writer, err := f.files.WriteFile(f.guestContext(id))
	require.NoError(t, err)
	require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Path: "binary.dat", Mode: 0600}))
	for offset := 0; offset < len(data); offset += 64000 {
		require.NoError(t, writer.Send(&guestpb.WriteFileRequest{Chunk: data[offset:min(offset+64000, len(data))]}))
	}
	written, err := writer.CloseAndRecv()
	require.NoError(t, err)
	require.EqualValues(t, len(data), written.BytesWritten)
	require.Equal(t, data, f.read(t, id, "binary.dat"))

	start := &guestpb.StartProcessRequest{
		Command: []string{"sh", "-c", "printf once >> count; printf hello; printf warning >&2"},
	}
	process, err := f.processes.StartProcess(f.guestContext(id), start)
	require.NoError(t, err)
	outputs, err := f.processes.StreamProcessOutput(f.guestContext(id), &guestpb.StreamProcessOutputRequest{ProcessId: process.ProcessId, Follow: true})
	require.NoError(t, err)
	var stdout, stderr []byte
	for {
		chunk, err := outputs.Recv()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		stdout = append(stdout, chunk.GetStdout()...)
		stderr = append(stderr, chunk.GetStderr()...)
	}
	require.Equal(t, "hello", string(stdout))
	require.Equal(t, "warning", string(stderr))
	finished, err := f.processes.GetProcess(f.guestContext(id), &guestpb.GetProcessRequest{ProcessId: process.ProcessId})
	require.NoError(t, err)
	require.True(t, exitedCleanly(finished))
	require.Equal(t, "once", string(f.read(t, id, "count")))
	again, err := f.processes.StartProcess(f.guestContext(id), start)
	require.NoError(t, err)
	require.NotEqual(t, process.ProcessId, again.ProcessId)
	require.Eventually(t, func() bool {
		current, err := f.processes.GetProcess(f.guestContext(id), &guestpb.GetProcessRequest{ProcessId: again.ProcessId})
		return err == nil && exitedCleanly(current)
	}, 10*time.Second, 100*time.Millisecond)
	require.Equal(t, "onceonce", string(f.read(t, id, "count")))

	long, err := f.processes.StartProcess(f.guestContext(id), &guestpb.StartProcessRequest{Command: []string{"sleep", "300"}})
	require.NoError(t, err)
	_, err = f.processes.SignalProcess(f.guestContext(id), &guestpb.SignalProcessRequest{ProcessId: long.ProcessId, Signal: guestpb.Signal_SIGNAL_KILL})
	require.NoError(t, err)
	active, err := f.processes.StartProcess(f.guestContext(id), &guestpb.StartProcessRequest{Command: []string{"sleep", "300"}})
	require.NoError(t, err)
	_, err = f.client.SuspendSandbox(f.ctx, &apiv1.SuspendSandboxRequest{SandboxId: id})
	require.NoError(t, err)
	f.wait(t, id, apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED)
	_, err = f.client.ResumeSandbox(f.ctx, &apiv1.ResumeSandboxRequest{SandboxId: id})
	require.NoError(t, err)
	f.wait(t, id, apiv1.RuntimeState_RUNTIME_STATE_READY)
	require.Equal(t, data, f.read(t, id, "binary.dat"))
	// VOLUMES restores restart the guest with durable files and a fresh process registry.
	for _, processID := range []string{process.ProcessId, active.ProcessId} {
		_, err = f.processes.GetProcess(f.guestContext(id), &guestpb.GetProcessRequest{ProcessId: processID})
		require.Equal(t, codes.NotFound, status.Code(err))
	}
	require.Equal(t, "onceonce", string(f.read(t, id, "count")))
	resumed, err := f.processes.StartProcess(f.guestContext(id), start)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		current, err := f.processes.GetProcess(f.guestContext(id), &guestpb.GetProcessRequest{ProcessId: resumed.ProcessId})
		return err == nil && exitedCleanly(current)
	}, 10*time.Second, 100*time.Millisecond)
	require.Equal(t, "onceonceonce", string(f.read(t, id, "count")))
	_, err = f.client.DeleteSandbox(f.ctx, &apiv1.DeleteSandboxRequest{SandboxId: id})
	require.NoError(t, err)
	f.wait(t, id, apiv1.RuntimeState_RUNTIME_STATE_DELETED)
}

func TestSandboxMCP(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	// Preparation and guest execution are exercised independently of agent invocation.
	sandbox := f.create(t, 5*time.Minute)
	call := func(name string, args map[string]any, out any) {
		t.Helper()
		result := mcpCall(t, mcpEndpoint(t), "tools/call", map[string]any{"name": name, "arguments": args}, false)["result"].(map[string]any)
		require.NotEqual(t, true, result["isError"], "%#v", result)
		require.NoError(t, json.Unmarshal([]byte(mcpResultText(result)), out))
	}
	var created struct {
		ID string `json:"id"`
	}
	request := map[string]any{"namespace": f.template.Namespace, "template": f.template.Name, "request_id": uuid.NewString(), "ttl_seconds": 60}
	call("create_sandbox", request, &created)
	f.wait(t, created.ID, apiv1.RuntimeState_RUNTIME_STATE_READY)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(f.ctx), time.Minute)
		defer cancel()
		_, err := f.client.DeleteSandbox(ctx, &apiv1.DeleteSandboxRequest{SandboxId: created.ID})
		require.NoError(t, err)
	})
	var retry struct {
		ID string `json:"id"`
	}
	call("create_sandbox", request, &retry)
	require.Equal(t, created.ID, retry.ID)
	var write struct {
		Bytes int `json:"bytes_written"`
	}
	call("write_sandbox_file", map[string]any{"sandbox_id": sandbox.Id, "path": "mcp.txt", "data_base64": base64.StdEncoding.EncodeToString([]byte("from MCP"))}, &write)
	require.Equal(t, 8, write.Bytes)
	text := func(name string, args map[string]any) string {
		t.Helper()
		result := mcpCall(t, mcpEndpoint(t), "tools/call", map[string]any{"name": name, "arguments": args}, false)["result"].(map[string]any)
		require.NotEqual(t, true, result["isError"], "%#v", result)
		require.Nil(t, result["structuredContent"], "content tools must not return structured output")
		return mcpResultText(result)
	}
	require.Equal(t, "1\tfrom MCP\n", text("read_sandbox_file", map[string]any{"sandbox_id": sandbox.Id, "path": "mcp.txt"}))
	var process struct {
		ID string `json:"process_id"`
	}
	call("start_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "command": []string{"cat", "mcp.txt"}}, &process)
	require.NotEmpty(t, process.ID)
	var state struct {
		State    string `json:"state"`
		ExitCode *int32 `json:"exit_code"`
	}
	require.Eventually(t, func() bool {
		call("get_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "process_id": process.ID}, &state)
		return state.State == "PROCESS_STATE_EXITED"
	}, 10*time.Second, 100*time.Millisecond)
	require.NotNil(t, state.ExitCode)
	require.Zero(t, *state.ExitCode)

	call("start_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "command": []string{"sleep", "60"}}, &process)
	state.ExitCode = nil
	call("get_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "process_id": process.ID}, &state)
	require.Equal(t, "PROCESS_STATE_RUNNING", state.State)
	require.Nil(t, state.ExitCode)
	call("kill_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "process_id": process.ID}, &state)
	require.Eventually(t, func() bool {
		call("get_sandbox_process", map[string]any{"sandbox_id": sandbox.Id, "process_id": process.ID}, &state)
		return state.State == "PROCESS_STATE_EXITED"
	}, 10*time.Second, 100*time.Millisecond)
	require.NotNil(t, state.ExitCode)
	require.EqualValues(t, 137, *state.ExitCode)
	var deleted struct {
		State string `json:"state"`
	}
	call("delete_sandbox", map[string]any{"sandbox_id": created.ID}, &deleted)
	f.wait(t, created.ID, apiv1.RuntimeState_RUNTIME_STATE_DELETED)
}

func TestSandboxExpiration(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	sandbox := f.create(t, 15*time.Second)
	f.wait(t, sandbox.Id, apiv1.RuntimeState_RUNTIME_STATE_DELETED)
}

func TestSandboxTemplateRevisionRetention(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t)
	first := f.create(t, 5*time.Minute)
	kube := e2efixture.KubeClient(t)
	template := &v1alpha3.SandboxTemplate{}
	key := types.NamespacedName{Namespace: f.template.Namespace, Name: f.template.Name}
	require.NoError(t, kube.Get(f.ctx, key, template))
	marker := "prepared-v2"
	template.Spec.Env = []v1alpha3.RuntimeEnvVar{{Name: "REVISION_MARKER", Value: marker}}
	require.NoError(t, kube.Update(f.ctx, template))
	require.Eventually(t, func() bool {
		require.NoError(t, kube.Get(f.ctx, key, template))
		return template.Status.ObservedGeneration == template.Generation && meta.IsStatusConditionTrue(template.Status.Conditions, "Ready")
	}, time.Minute, time.Second)
	second := f.create(t, 5*time.Minute)
	require.NotEqual(t, first.PreparedRevision, second.PreparedRevision)
	current, err := f.client.GetSandbox(f.ctx, &apiv1.GetSandboxRequest{SandboxId: first.Id})
	require.NoError(t, err)
	require.Equal(t, first.PreparedRevision, current.Sandbox.PreparedRevision)
	// Deleting configuration must not remove the pinned runtime inputs.
	require.NoError(t, kube.Delete(f.ctx, template))
	require.Eventually(t, func() bool {
		return apierrors.IsNotFound(kube.Get(f.ctx, key, &v1alpha3.SandboxTemplate{}))
	}, time.Minute, time.Second)
	_, err = f.client.CreateSandbox(f.ctx, &apiv1.CreateSandboxRequest{SandboxTemplate: f.template, RequestId: uuid.NewString()})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	for _, instance := range []*apiv1.Sandbox{first, second} {
		_, err := f.client.SuspendSandbox(f.ctx, &apiv1.SuspendSandboxRequest{SandboxId: instance.Id})
		require.NoError(t, err)
		f.wait(t, instance.Id, apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED)
		_, err = f.client.ResumeSandbox(f.ctx, &apiv1.ResumeSandboxRequest{SandboxId: instance.Id})
		require.NoError(t, err)
		f.wait(t, instance.Id, apiv1.RuntimeState_RUNTIME_STATE_READY)
		started, err := f.processes.StartProcess(f.guestContext(instance.Id), &guestpb.StartProcessRequest{
			Command: []string{"sh", "-c", "printf '%s' \"$REVISION_MARKER\" > marker"},
		})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			process, err := f.processes.GetProcess(f.guestContext(instance.Id), &guestpb.GetProcessRequest{ProcessId: started.ProcessId})
			require.NoError(t, err)
			return exitedCleanly(process)
		}, time.Second*10, time.Millisecond*100)
		want := ""
		if instance.Id == second.Id {
			want = marker
		}
		require.Equal(t, want, string(f.read(t, instance.Id, "marker")))
	}
}

// This test requires an endpoint that survives pod replacement, such as a
// NodePort or ingress; kubectl port-forward terminates with the original pod.
func TestSandboxControllerRestart(t *testing.T) {
	f := newSandboxFixture(t)
	instance := f.create(t, 5*time.Minute)
	process, err := f.processes.StartProcess(f.guestContext(instance.Id), &guestpb.StartProcessRequest{
		Command: []string{"sh", "-c", "printf once >> restart-count; sleep 5; printf survived"},
	})
	require.NoError(t, err)
	actor, err := e2efixture.FindSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
	require.NoError(t, err)
	require.NotNil(t, actor)
	kube := e2efixture.KubeClient(t)
	pods := &corev1.PodList{}
	require.NoError(t, kube.List(f.ctx, pods, ctrlclient.InNamespace(f.template.Namespace), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}))
	require.NotEmpty(t, pods.Items)
	for i := range pods.Items {
		require.NoError(t, kube.Delete(f.ctx, &pods.Items[i]))
	}
	require.Eventually(t, func() bool {
		current := &corev1.PodList{}
		if err := kube.List(f.ctx, current, ctrlclient.InNamespace(f.template.Namespace), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}); err != nil {
			return false
		}
		for _, pod := range current.Items {
			old := false
			for _, previous := range pods.Items {
				old = old || previous.UID == pod.UID
			}
			if old {
				continue
			}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					return true
				}
			}
		}
		return false
	}, 90*time.Second, time.Second, "replacement controller did not become ready")
	require.Eventually(t, func() bool {
		response, err := f.client.GetSandbox(f.ctx, &apiv1.GetSandboxRequest{SandboxId: instance.Id})
		return err == nil && response.Sandbox.State == apiv1.RuntimeState_RUNTIME_STATE_READY
	}, 90*time.Second, time.Second)
	after, err := e2efixture.FindSubstrateActor(f.ctx, f.system, f.template.Namespace, substrate.ActorName(instance.Id))
	require.NoError(t, err)
	require.Equal(t, actor.GetMetadata().GetUid(), after.GetMetadata().GetUid(), "controller restart must preserve compute")
	// The replacement controller can become ready before the process's sleep
	// finishes. Observe completion instead of using rollout time as a delay.
	require.Eventually(t, func() bool {
		finished, err := f.processes.GetProcess(f.guestContext(instance.Id), &guestpb.GetProcessRequest{ProcessId: process.ProcessId})
		return err == nil && exitedCleanly(finished)
	}, 10*time.Second, 100*time.Millisecond, "process did not complete after controller replacement")
	require.Equal(t, "once", string(f.read(t, instance.Id, "restart-count")))
}

func exitedCleanly(process *guestpb.Process) bool {
	return process.GetState() == guestpb.ProcessState_PROCESS_STATE_EXITED && process.GetExitCode() == 0
}
