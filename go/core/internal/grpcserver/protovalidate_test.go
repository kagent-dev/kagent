package grpcserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	protovalidatemiddleware "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
)

func TestProtovalidateUnaryInterceptor(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}

	handled := false
	_, err = protovalidatemiddleware.UnaryServerInterceptor(validator)(
		t.Context(),
		&apiv1.CreateSessionRequest{},
		&grpc.UnaryServerInfo{},
		func(context.Context, any) (any, error) {
			handled = true
			return nil, nil
		},
	)
	if handled {
		t.Fatal("handler called for invalid request")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("validation code = %v, want %v", status.Code(err), codes.InvalidArgument)
	}
	if details := status.Convert(err).Details(); len(details) != 1 {
		t.Fatalf("validation details = %d, want 1", len(details))
	}
}

func TestSessionRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		request proto.Message
		valid   bool
	}{
		{"ordinary name", &apiv1.CreateSessionRequest{Agent: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}, RequestId: "request-1", Name: "Deploy 🚀"}, true},
		{"list without namespace", &apiv1.ListSessionsRequest{}, true},
		{"missing target namespace", &apiv1.ListSessionsRequest{Agent: &apiv1.ResourceReference{Name: "assistant"}}, false},
		{"leading whitespace", &apiv1.CreateSessionRequest{Agent: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}, RequestId: "request-1", Name: " title"}, false},
		{"control character", &apiv1.CreateSessionRequest{Agent: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}, RequestId: "request-1", Name: "first\nsecond"}, false},
		{"invalid template filter", &apiv1.ListSessionsRequest{Agent: &apiv1.ResourceReference{Namespace: "team-a", Name: "NOT A NAME"}}, false},
		{"valid rename", &apiv1.UpdateSessionNameRequest{SessionId: "11111111-1111-4111-8111-111111111111", Name: "New title"}, true},
		{"invalid rename id", &apiv1.UpdateSessionNameRequest{SessionId: "not-a-uuid", Name: "New title"}, false},
		{"valid upgrade", &apiv1.UpgradeSessionRequest{SessionId: "11111111-1111-4111-8111-111111111111"}, true},
		{"valid checkpoint rename", &apiv1.UpdateCheckpointNameRequest{CheckpointId: "11111111-1111-4111-8111-111111111111", Name: "Before the detour"}, true},
		{"empty checkpoint rename", &apiv1.UpdateCheckpointNameRequest{CheckpointId: "11111111-1111-4111-8111-111111111111"}, true},
		{"checkpoint without selected task", &apiv1.CreateCheckpointRequest{SessionId: "11111111-1111-4111-8111-111111111111", RequestId: "request"}, false},
		{"checkpoint selected task", &apiv1.CreateCheckpointRequest{SessionId: "11111111-1111-4111-8111-111111111111", RequestId: "request", ExpectedHeadTaskId: "task"}, true},
		{"checkpoint rename control character", &apiv1.UpdateCheckpointNameRequest{CheckpointId: "11111111-1111-4111-8111-111111111111", Name: "first\nsecond"}, false},
		{"share without ttl", &apiv1.CreateSessionShareRequest{SessionId: "11111111-1111-4111-8111-111111111111"}, true},
		{"share positive ttl", &apiv1.CreateSessionShareRequest{SessionId: "11111111-1111-4111-8111-111111111111", Ttl: durationpb.New(time.Hour)}, true},
		{"share zero ttl", &apiv1.CreateSessionShareRequest{SessionId: "11111111-1111-4111-8111-111111111111", Ttl: durationpb.New(0)}, false},
		{"share negative ttl", &apiv1.CreateSessionShareRequest{SessionId: "11111111-1111-4111-8111-111111111111", Ttl: durationpb.New(-time.Second)}, false},
		{"share allowing fork", &apiv1.CreateSessionShareRequest{SessionId: "11111111-1111-4111-8111-111111111111", AllowFork: true}, true},
		{"share update", &apiv1.UpdateSessionShareRequest{ShareId: "11111111-1111-4111-8111-111111111111", Refresh: true}, true},
		{"share update with malformed share", &apiv1.UpdateSessionShareRequest{ShareId: "share-1"}, false},
		{"fork through a share names no checkpoint", &apiv1.ForkSessionRequest{RequestId: "request-1"}, true},
		{"fork with malformed checkpoint", &apiv1.ForkSessionRequest{CheckpointId: "snapshot-1", RequestId: "request-1"}, false},
		{"report idle valid session id", &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: "11111111-1111-4111-8111-111111111111"}, true},
		{"report idle empty session id", &runtimev1.TaskStoreServiceReportIdleRequest{}, false},
		{"report idle invalid session id", &runtimev1.TaskStoreServiceReportIdleRequest{SessionId: "not-a-uuid"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validator.Validate(test.request)
			if (err == nil) != test.valid {
				t.Fatalf("Validate() error = %v, valid = %t", err, test.valid)
			}
		})
	}
}

func TestInvalidSessionAndCheckpointIDsNeverReachHandlers(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	requests := []proto.Message{
		&apiv1.GetSessionRequest{SessionId: "invalid"},
		&apiv1.UpdateSessionNameRequest{SessionId: "invalid"},
		&apiv1.RevertSessionRequest{SessionId: "invalid"},
		&apiv1.UpgradeSessionRequest{SessionId: "invalid"},
		&apiv1.DeleteSessionRequest{SessionId: "invalid"},
		&apiv1.CreateSessionShareRequest{SessionId: "invalid"},
		&apiv1.ListSessionSharesRequest{SessionId: "invalid"},
		&apiv1.RevokeSessionShareRequest{ShareId: "invalid"},
		&apiv1.CreateCheckpointRequest{SessionId: "invalid", RequestId: "request"},
		&apiv1.GetCheckpointRequest{CheckpointId: "invalid"},
		&apiv1.ListCheckpointsRequest{SessionId: "invalid"},
		&apiv1.DeleteCheckpointRequest{CheckpointId: "invalid"},
		&apiv1.ForkSessionRequest{CheckpointId: "invalid", RequestId: "request"},
		&apiv1.UpdateCheckpointNameRequest{CheckpointId: "invalid"},
		&runtimev1.TaskStoreServiceReportIdleRequest{SessionId: "invalid"},
	}
	for _, request := range requests {
		t.Run(string(proto.MessageName(request)), func(t *testing.T) {
			_, err := protovalidatemiddleware.UnaryServerInterceptor(validator)(
				t.Context(), request, &grpc.UnaryServerInfo{},
				func(context.Context, any) (any, error) {
					t.Fatal("handler called with an invalid UUID")
					return nil, nil
				},
			)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("validation code = %v, want %v", status.Code(err), codes.InvalidArgument)
			}
		})
	}
}

func TestAgentRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	ref := &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}
	resource := &apiv1.StructuredObject{}
	for _, test := range []struct {
		name    string
		request proto.Message
		valid   bool
	}{
		{"list", &apiv1.ListAgentsRequest{Namespace: "team-a"}, true},
		{"list every namespace", &apiv1.ListAgentsRequest{}, true},
		{"list page", &apiv1.ListAgentsRequest{Page: &apiv1.PageRequest{Limit: 100, PageToken: "token"}}, true},
		{"list page over the limit", &apiv1.ListAgentsRequest{Page: &apiv1.PageRequest{Limit: 101}}, false},
		{"template list every namespace", &apiv1.ListAgentTemplatesRequest{}, true},
		{"template list", &apiv1.ListAgentTemplatesRequest{Namespace: "team-a"}, true},
		{"template list invalid namespace", &apiv1.ListAgentTemplatesRequest{Namespace: "team/a"}, false},
		{"list invalid namespace", &apiv1.ListAgentsRequest{Namespace: "team/a"}, false},
		{"get", &apiv1.GetAgentRequest{Ref: ref}, true},
		{"get missing ref", &apiv1.GetAgentRequest{}, false},
		{"get invalid ref", &apiv1.GetAgentRequest{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "INVALID"}}, false},
		{"create", &apiv1.CreateAgentRequest{Ref: ref, Resource: resource}, true},
		{"create missing ref", &apiv1.CreateAgentRequest{Resource: resource}, false},
		{"create missing resource", &apiv1.CreateAgentRequest{Ref: ref}, false},
		{"update", &apiv1.UpdateAgentRequest{Ref: ref, Resource: resource}, true},
		{"update missing ref", &apiv1.UpdateAgentRequest{Resource: resource}, false},
		{"update missing resource", &apiv1.UpdateAgentRequest{Ref: ref}, false},
		{"delete", &apiv1.DeleteAgentRequest{Ref: ref}, true},
		{"delete missing ref", &apiv1.DeleteAgentRequest{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			handled := false
			_, err := protovalidatemiddleware.UnaryServerInterceptor(validator)(
				t.Context(), test.request, &grpc.UnaryServerInfo{},
				func(context.Context, any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			if handled != test.valid {
				t.Fatalf("handler called = %t, want %t", handled, test.valid)
			}
			want := codes.InvalidArgument
			if test.valid {
				want = codes.OK
			}
			if status.Code(err) != want {
				t.Fatalf("validation code = %v, want %v", status.Code(err), want)
			}
		})
	}
}

func TestTaskUpdateRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	task := &a2apb.Task{Id: "task", ContextId: "conversation"}
	artifact := func(taskID, contextID, artifactID string) *a2apb.StreamResponse {
		return &a2apb.StreamResponse{Payload: &a2apb.StreamResponse_ArtifactUpdate{ArtifactUpdate: &a2apb.TaskArtifactUpdateEvent{
			TaskId: taskID, ContextId: contextID, Artifact: &a2apb.Artifact{ArtifactId: artifactID},
		}}}
	}
	working := &a2apb.StreamResponse{Payload: &a2apb.StreamResponse_StatusUpdate{StatusUpdate: &a2apb.TaskStatusUpdateEvent{
		TaskId: "task", ContextId: "conversation", Status: &a2apb.TaskStatus{State: a2apb.TaskState_TASK_STATE_WORKING},
	}}}
	for _, test := range []struct {
		name  string
		task  *a2apb.Task
		event *a2apb.StreamResponse
		valid bool
	}{
		{"Given an update with only an artifact update, when it is validated, assert that it is accepted", nil, artifact("task", "conversation", "answer"), true},
		{"Given an update with a task and an artifact update, when it is validated, assert that it is accepted", task, artifact("task", "conversation", "answer"), true},
		{"Given an update with only a task, when it is validated, assert that it is accepted", task, nil, true},
		{"Given an update with neither a task nor an event, when it is validated, assert that it is rejected", nil, nil, false},
		{"Given an update with only a status update, when it is validated, assert that it is rejected", nil, working, false},
		{"Given an update with only an artifact update that names no task, when it is validated, assert that it is rejected", nil, artifact("", "conversation", "answer"), false},
		{"Given an update with only an artifact update that names no context, when it is validated, assert that it is rejected", nil, artifact("task", "", "answer"), false},
		{"Given an update with only an artifact update that names no artifact, when it is validated, assert that it is rejected", nil, artifact("task", "conversation", ""), false},
		{"Given an update with a task that has no ID, when it is validated, assert that it is rejected", &a2apb.Task{ContextId: "conversation"}, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := &runtimev1.TaskStoreServiceUpdateTaskRequest{
				SessionId: "11111111-1111-4111-8111-111111111111", ExpectedVersion: 1, Task: test.task, Event: test.event,
			}

			err := validator.Validate(request)

			if (err == nil) != test.valid {
				t.Fatalf("Validate() error = %v, valid = %t", err, test.valid)
			}
		})
	}
}

func TestFeedbackRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	session := "11111111-1111-4111-8111-111111111111"
	for _, test := range []struct {
		name    string
		request proto.Message
		valid   bool
	}{
		{"session rating", &apiv1.CreateFeedbackRequest{SessionId: session, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE}, true},
		{"task rating with comment", &apiv1.CreateFeedbackRequest{SessionId: session, TaskId: "task", Rating: apiv1.FeedbackRating_FEEDBACK_RATING_NEGATIVE, Comment: strings.Repeat("é", 2000)}, true},
		{"unspecified rating", &apiv1.CreateFeedbackRequest{SessionId: session}, false},
		{"unknown rating", &apiv1.CreateFeedbackRequest{SessionId: session, Rating: apiv1.FeedbackRating(9)}, false},
		{"comment too long", &apiv1.CreateFeedbackRequest{SessionId: session, Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE, Comment: strings.Repeat("x", 2001)}, false},
		{"task id too long", &apiv1.CreateFeedbackRequest{SessionId: session, TaskId: strings.Repeat("t", 257), Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE}, false},
		{"invalid create session id", &apiv1.CreateFeedbackRequest{SessionId: "invalid", Rating: apiv1.FeedbackRating_FEEDBACK_RATING_POSITIVE}, false},
		{"invalid list session id", &apiv1.ListFeedbackRequest{SessionId: "invalid"}, false},
		{"list page above maximum", &apiv1.ListFeedbackRequest{SessionId: session, Page: &apiv1.PageRequest{Limit: 101}}, false},
		{"invalid delete id", &apiv1.DeleteFeedbackRequest{FeedbackId: "invalid"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validator.Validate(test.request)
			if (err == nil) != test.valid {
				t.Fatalf("Validate() error = %v, valid = %t", err, test.valid)
			}
		})
	}
}
