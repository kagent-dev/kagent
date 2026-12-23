package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestMalformedDatabaseIDsReturnErrors(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	for _, test := range []struct {
		name string
		call func() error
	}{
		{"get session", func() error { _, err := client.GetSession(ctx, "invalid", "alice"); return err }},
		{"rename session", func() error { _, err := client.UpdateSessionName(ctx, "invalid", "alice", "name"); return err }},
		{"delete session", func() error { return deleteSession(ctx, client, "invalid") }},
		{"get checkpoint", func() error { _, err := client.GetSessionCheckpoint(ctx, "invalid", "alice"); return err }},
		{"reserve checkpoint", func() error {
			_, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{SessionId: "invalid", HeadTaskId: "task-1"}, "alice", "request")
			return err
		}},
		{"fork", func() error {
			_, _, err := client.ForkSession(ctx, "invalid", "alice", "request", uuid.NewString())
			return err
		}},
		{"create share", func() error {
			_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: "invalid"}, "token", []byte("token"), "alice", "")
			return err
		}},
		{"create task", func() error {
			_, err := client.CreateRuntimeTask(ctx, "invalid", taskMutationHash("hash"), newSessionTask("task", "message"), "")
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) { require.Error(t, test.call()) })
	}
}

func TestToSessionUsesIndexedLifecycleColumns(t *testing.T) {
	data, err := proto.Marshal(&apiv1.Session{
		Id: "11111111-1111-4111-8111-111111111111", Name: "Renamed later",
		State:     apiv1.RuntimeState_RUNTIME_STATE_READY,
		Operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE,
	})
	if err != nil {
		t.Fatal(err)
	}

	session, err := toSession(sessionRow{
		runtimeInstanceRow: runtimeInstanceRow{ID: uuid.MustParse("11111111-1111-4111-8111-111111111111"), State: apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED.String(), Operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME.String()}, Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.GetState() != apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED ||
		session.GetOperation() != apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME {
		t.Fatalf("lifecycle = %s/%s, want SUSPENDED/RESUME", session.GetState(), session.GetOperation())
	}
	// Display metadata stays in the protobuf.
	if session.GetName() != "Renamed later" {
		t.Fatalf("name = %q, want the protobuf value", session.GetName())
	}
}

// TestToSessionLeavesAnEmptyNameEmpty preserves unnamed sessions without
// substituting their ID or a placeholder.
func TestToSessionLeavesAnEmptyNameEmpty(t *testing.T) {
	data, err := proto.Marshal(&apiv1.Session{
		Id:    "session-1",
		State: apiv1.RuntimeState_RUNTIME_STATE_READY,
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := toSession(sessionRow{runtimeInstanceRow: runtimeInstanceRow{ID: uuid.MustParse("11111111-1111-4111-8111-111111111111"), State: apiv1.RuntimeState_RUNTIME_STATE_READY.String(), Operation: apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE.String()}, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	if session.GetName() != "" {
		t.Fatalf("name = %q, want empty", session.GetName())
	}
}

func TestSessionTasksAreDurableAndExclusive(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	insertReadySessionFixture(t, db, "11111111-1111-4111-8111-111111111111", "request-1", []byte{})
	client := NewClient(db, "public")
	now := time.Now()
	first := &a2a.Task{
		ID: "task-1", ContextID: "11111111-1111-4111-8111-111111111111",
		Status:  a2a.TaskStatus{State: a2a.TaskStateSubmitted, Timestamp: &now},
		History: []*a2a.Message{{ID: "message-1", Role: a2a.MessageRoleUser}},
	}
	version, err := client.CreateRuntimeTask(ctx, "11111111-1111-4111-8111-111111111111", taskMutationHash("request-1"), first, "")
	require.NoError(t, err)
	require.Positive(t, version)
	if events := countRows(t, db, "SELECT COUNT(*) FROM session_task_event"); events != 2 {
		t.Fatalf("event count after retries = %d, want 2", events)
	}
	var eventTaskID string
	if err := db.QueryRow(ctx, "SELECT task_id FROM session_task_event").Scan(&eventTaskID); err != nil || eventTaskID != string(first.ID) {
		t.Fatalf("initial event task ID = %q, want %q: %v", eventTaskID, first.ID, err)
	}
	got, err := client.GetSessionTask(ctx, "11111111-1111-4111-8111-111111111111", "task-1", nil)
	if err != nil || got.ID != first.ID || got.Status.State != first.Status.State || len(got.History) != 1 {
		t.Fatalf("GetSessionTask() = %#v, %v", got, err)
	}
	var projectionData []byte
	if err := db.QueryRow(ctx, `SELECT data FROM session_task WHERE history_id = '11111111-1111-4111-8111-111111111111' AND id = 'task-1'`).Scan(&projectionData); err != nil {
		t.Fatal(err)
	}
	projection, err := unmarshalSessionTask(projectionData)
	if err != nil || len(projection.History) != 0 {
		t.Fatalf("stored task projection history = %#v, error %v", projection.History, err)
	}
	second := &a2a.Task{ID: "task-2", ContextID: "11111111-1111-4111-8111-111111111111", Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}}
	if err := saveRuntimeTask(t, client, "11111111-1111-4111-8111-111111111111", second, second, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("second active task error = %v", err)
	}
	first.History = append(first.History, a2a.NewMessageForTask(a2a.MessageRoleAgent, first, a2a.NewTextPart("done")))
	first.Status.State = a2a.TaskStateCompleted
	snapshot := &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-1", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}
	if err := saveRuntimeTask(t, client, "11111111-1111-4111-8111-111111111111", first, first, snapshot); err != nil {
		t.Fatal(err)
	}
	var snapshotAtespace, snapshotURI string
	var historySequence, latestSequence int64
	if err := db.QueryRow(ctx, `
		SELECT snapshot_atespace, snapshot_uri, history_sequence
		FROM session_task WHERE history_id = '11111111-1111-4111-8111-111111111111' AND id = 'task-1'
	`).Scan(&snapshotAtespace, &snapshotURI, &historySequence); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT MAX(sequence) FROM session_task_event`).Scan(&latestSequence); err != nil {
		t.Fatal(err)
	}
	if snapshotAtespace != snapshot.Atespace || snapshotURI != snapshot.URI || historySequence != latestSequence {
		t.Fatalf("stored boundary = %s/%s sequence %d", snapshotAtespace, snapshotURI, historySequence)
	}
	got, err = client.GetSessionTask(ctx, "11111111-1111-4111-8111-111111111111", "task-1", nil)
	if err != nil || len(got.History) != 2 || got.History[1].Role != a2a.MessageRoleAgent {
		t.Fatalf("reconstructed task history = %#v, error %v", got, err)
	}
	if err := saveRuntimeTask(t, client, "11111111-1111-4111-8111-111111111111", second, second, nil); err != nil {
		t.Fatal(err)
	}
	if events := countRows(t, db, "SELECT COUNT(*) FROM session_task_event"); events != 5 {
		t.Fatalf("event count = %d, want 5", events)
	}

	tasks, total, err := client.ListSessionTasks(ctx, "11111111-1111-4111-8111-111111111111", "", a2a.TaskStateUnspecified, nil, 1, nil)
	if err != nil || total != 2 || len(tasks) != 1 || tasks[0].ID != first.ID {
		t.Fatalf("first page = %#v, total %d, error %v", tasks, total, err)
	}
	tasks, total, err = client.ListSessionTasks(ctx, "11111111-1111-4111-8111-111111111111", string(first.ID), a2a.TaskStateSubmitted, nil, 2, nil)
	if err != nil || total != 1 || len(tasks) != 1 || tasks[0].ID != second.ID {
		t.Fatalf("filtered page = %#v, total %d, error %v", tasks, total, err)
	}
}

func TestSessionReplyArchivesStatusMessageAtomically(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(ctx, client, session.Id, "agent.example")
	require.NoError(t, err)
	sessionID := session.Id
	asked := &a2a.Message{ID: "message-1", Role: a2a.MessageRoleUser, TaskID: "task-1", ContextID: session.ContextId}
	question := &a2a.Message{ID: "question-1", Role: a2a.MessageRoleAgent, TaskID: "task-1", ContextID: session.ContextId}
	parked := &a2a.Task{
		ID: "task-1", ContextID: session.ContextId, History: []*a2a.Message{asked},
		Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: question},
	}
	version, err := client.CreateRuntimeTask(ctx, sessionID, taskMutationHash("request-1"), parked, "")
	require.NoError(t, err)
	_, err = client.SettleSessionTask(ctx, sessionID, string(parked.ID), version)
	require.NoError(t, err)
	boundary, err := client.ClaimSessionQuiescence(ctx)
	require.NoError(t, err)
	require.Error(t, client.FinishSessionQuiescence(ctx, boundary, nil))
	require.NoError(t, client.FinishSessionQuiescence(ctx, boundary, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/waiting", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))

	answer := &a2a.Message{ID: "answer-1", Role: a2a.MessageRoleUser, TaskID: "task-1", ContextID: session.ContextId}
	resumed := *parked
	resumed.History = []*a2a.Message{asked, question, answer}
	resumed.Status = a2a.TaskStatus{State: a2a.TaskStateSubmitted}
	if _, err := client.UpdateSessionTask(ctx, sessionID, version, taskMutationHash("reply"), &resumed, answer, ""); err != nil {
		t.Fatal(err)
	}

	got, err := client.GetSessionTask(ctx, sessionID, "task-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(got.History))
	for _, message := range got.History {
		ids = append(ids, message.ID)
	}
	if strings.Join(ids, ",") != "message-1,question-1,answer-1" {
		t.Fatalf("history = %v, want the question between the message it answers and its own answer", ids)
	}
}

func TestSessionCheckpointRetainsRootFSFidelity(t *testing.T) {
	client, ctx := NewClient(setupTestDB(t), "public"), t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", "Source"), uuid.NewString())
	require.NoError(t, err)
	_, err = markSessionReady(ctx, client, session.Id, "source.example")
	require.NoError(t, err)
	task := newSessionTask("rootfs-task", "message")
	task.ContextID = session.ContextId
	task.Status.State = a2a.TaskStateCompleted
	want := &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/rootfs", Fidelity: "SNAPSHOT_FIDELITY_ROOTFS"}
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, want))
	checkpoint, snapshot, err := client.ReserveSessionCheckpoint(ctx,
		&apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(task.ID)}, "alice", uuid.NewString())
	require.NoError(t, err)
	require.Equal(t, want, snapshot)
	_, err = client.FinalizeSessionCheckpoint(ctx, checkpoint.Id, "tag-uid", "s3://tags/rootfs", "")
	require.NoError(t, err)
	retained, err := client.GetSessionCheckpointForkSource(ctx, checkpoint.Id, "alice")
	require.NoError(t, err)
	require.Equal(t, want.Fidelity, retained.Snapshot.Fidelity)
}

func TestSessionCheckpointRetainsRecordedBoundary(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	sessionID := "11111111-1111-4111-8111-111111111111"
	session := &apiv1.Session{
		Id: sessionID, Creator: "alice",
		State: apiv1.RuntimeState_RUNTIME_STATE_READY,
	}
	sessionData, err := proto.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	insertReadySessionFixture(t, db, sessionID, "session-request", sessionData)
	client := NewClient(db, "public")
	task := newSessionTask("task-1", "message-1")
	if _, err := client.CreateRuntimeTask(ctx, sessionID, taskMutationHash("message-request"), task, ""); err != nil {
		t.Fatal(err)
	}
	task.Status.State = a2a.TaskStateCompleted
	if err := saveRuntimeTask(t, client, sessionID, task, task,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-1", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}); err != nil {
		t.Fatal(err)
	}

	checkpoint, snapshot, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "22222222-2222-4222-8222-222222222222", SessionId: sessionID, HeadTaskId: "task-1"}, "alice", "checkpoint-request")
	if err != nil {
		t.Fatalf("ReserveSessionCheckpoint() = %+v, error %v", checkpoint, err)
	}
	if _, err := client.GetSessionCheckpoint(ctx, checkpoint.GetId(), "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("creating checkpoint is publicly visible: %v", err)
	}
	if _, _, err := client.ForkSession(ctx, checkpoint.GetId(), "alice", "premature-fork", uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fork from creating checkpoint = %v, want not found", err)
	}
	require.Equal(t, "11111111-1111-4111-8111-111111111111-task-1", checkpoint.GetName())
	if _, err := client.UpdateCheckpointName(ctx, checkpoint.GetId(), "alice", "too early"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename of a creating checkpoint = %v, want not found", err)
	}
	if checkpoint.HeadTaskId != "task-1" || snapshot == nil ||
		*snapshot != (SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-1", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}) || checkpoint.HistorySequence == 0 {
		t.Fatalf("checkpoint boundary = %+v", checkpoint)
	}
	if _, err := client.CreateRuntimeTask(ctx, sessionID, taskMutationHash("blocked-request"), newSessionTask("task-2", "message-2"), ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateRuntimeTask() during checkpoint = %v, want %v", err, ErrConflict)
	} else {
		require.ErrorContains(t, err, "checkpoint being created")
	}
	_, err = client.BeginSessionOperation(ctx, sessionID, apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, false)
	require.ErrorIs(t, err, ErrConflict)
	replayed, replayedSnapshot, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "33333333-3333-4333-8333-333333333333", SessionId: sessionID, HeadTaskId: "task-1"}, "alice", "checkpoint-request")
	if err != nil || replayed.Id != checkpoint.Id || replayedSnapshot == nil || *replayedSnapshot != *snapshot {
		t.Fatalf("replayed checkpoint = %+v, error %v", replayed, err)
	}
	ready, err := client.FinalizeSessionCheckpoint(ctx, checkpoint.GetId(), "tag-uid", "s3://tags/checkpoint", "")
	if err != nil || ready.State != apiv1.CheckpointState_CHECKPOINT_STATE_READY {
		t.Fatalf("ready checkpoint = %+v, error %v", ready, err)
	}
	if _, _, err := client.ForkSession(ctx, checkpoint.GetId(), "mallory", "unauthorized-fork", uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fork by another user = %v, want not found", err)
	}
	renamed, err := client.UpdateCheckpointName(ctx, checkpoint.GetId(), "alice", "Before the detour")
	require.NoError(t, err)
	require.Equal(t, "Before the detour", renamed.GetName())
	if _, err := client.UpdateCheckpointName(ctx, checkpoint.GetId(), "mallory", "stolen"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename by another user = %v, want not found", err)
	}
	stored, err := client.GetSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
	require.NoError(t, err)
	require.Equal(t, "Before the detour", stored.GetName())
	restored, err := client.UpdateCheckpointName(ctx, checkpoint.GetId(), "alice", "")
	require.NoError(t, err)
	require.Equal(t, "11111111-1111-4111-8111-111111111111-task-1", restored.GetName())
	var tagUID string
	retained := &SessionTaskSnapshot{}
	err = db.QueryRow(ctx, `SELECT tag_uid, snapshot_atespace, snapshot_uri, snapshot_fidelity FROM session_checkpoint WHERE id = $1`,
		checkpoint.GetId()).Scan(&tagUID, &retained.Atespace, &retained.URI, &retained.Fidelity)
	if err != nil || tagUID != "tag-uid" || retained.URI != "s3://tags/checkpoint" || retained.Fidelity != snapshot.Fidelity {
		t.Fatalf("checkpoint tag = %q, error %v", tagUID, err)
	}
	if replayed, err := client.FinalizeSessionCheckpoint(ctx, checkpoint.GetId(), "tag-uid", "s3://tags/checkpoint", ""); err != nil || replayed.State != apiv1.CheckpointState_CHECKPOINT_STATE_READY {
		t.Fatalf("replayed ready checkpoint = %+v, error %v", replayed, err)
	}
	failed, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "44444444-4444-4444-8444-444444444444", SessionId: sessionID, HeadTaskId: "task-1"}, "alice", "failed-checkpoint-request")
	if err != nil {
		t.Fatal(err)
	}
	failed, err = client.FinalizeSessionCheckpoint(ctx, failed.GetId(), "", "", "tag creation failed")
	if err != nil || failed.State != apiv1.CheckpointState_CHECKPOINT_STATE_FAILED || failed.GetFailure().GetMessage() != "tag creation failed" {
		t.Fatalf("failed checkpoint = %+v, error %v", failed, err)
	}
	if _, err := client.UpdateCheckpointName(ctx, failed.GetId(), "alice", "doomed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename of a failed checkpoint = %v, want not found", err)
	}
	if err := deleteSession(ctx, client, sessionID); err != nil {
		t.Fatal(err)
	}
	replayed, replayedSnapshot, err = client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "55555555-5555-4555-8555-555555555555", SessionId: sessionID, HeadTaskId: "task-1"}, "alice", "checkpoint-request")
	if err != nil || replayed.Id != checkpoint.Id || replayedSnapshot == nil || *replayedSnapshot != *retained {
		t.Fatalf("checkpoint replay after source deletion = %+v, error %v", replayed, err)
	}
	listed, err := client.ListSessionCheckpoints(ctx, sessionID, "alice", "", 10)
	if err != nil || len(listed) != 1 || listed[0].Id != checkpoint.Id {
		t.Fatalf("listed checkpoints = %+v, error %v", listed, err)
	}
	if ref, tag, err := client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "mallory"); !errors.Is(err, ErrNotFound) || ref != nil || tag != "" {
		t.Fatalf("unauthorized deletion = %+v, %q, %v", ref, tag, err)
	}
	deletingSnapshot, deletingTagUID, err := client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
	if err != nil || deletingSnapshot == nil || *deletingSnapshot != *retained || deletingTagUID != "tag-uid" {
		t.Fatalf("deleting snapshot = %+v, tag = %q, error %v", deletingSnapshot, deletingTagUID, err)
	}
	if _, err := client.GetSessionCheckpoint(ctx, checkpoint.GetId(), "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting checkpoint is publicly visible: %v", err)
	}
	if _, err := client.UpdateCheckpointName(ctx, checkpoint.GetId(), "alice", "too late"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename of a deleting checkpoint = %v, want not found", err)
	}
	deletingSnapshot, deletingTagUID, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
	if err != nil || deletingSnapshot == nil || *deletingSnapshot != *retained || deletingTagUID != "tag-uid" {
		t.Fatalf("deleting snapshot = %+v, tag = %q, error %v", deletingSnapshot, deletingTagUID, err)
	}
	if err := client.DeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestReserveSessionCheckpointRejectsCorruptSource(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	client := NewClient(db, "public")
	sessionID := "99999999-9999-4999-8999-999999999999"
	insertReadySessionFixture(t, db, sessionID, "session-request", []byte{0xff})
	_, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: sessionID}, "alice", "checkpoint-request")
	require.ErrorContains(t, err, "decode Session")
}

func TestForkSessionCopiesBoundedHistory(t *testing.T) {
	db := setupTestDB(t)
	client := NewClient(db, "public")
	ctx := context.Background()
	sourceID := "66666666-6666-4666-8666-666666666666"
	forkID := "77777777-7777-4777-8777-777777777777"
	fork2ID := "88888888-8888-4888-8888-888888888888"
	revision := RuntimeRevision{
		Revision: "revision-1", Namespace: "team-a",
		AgentName: "assistant", AgentUID: "template-uid",

		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{Name: "assistant"}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team-a", ActorTemplateName: "assistant-kagent-revision",
		ActorTemplateUID: "actor-template-uid",
	}
	pair := AgentDefinition{
		Namespace: "team-a", AgentName: "assistant", AgentUID: "template-uid",
		DesiredRevision: revision.Revision,
	}
	if err := client.UpsertAgentDefinition(ctx, pair); err != nil {
		t.Fatal(err)
	}
	if err := recordErr(client.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})); err != nil {
		t.Fatal(err)
	}

	source, _, err := client.CreateSession(ctx, &apiv1.Session{
		Id: sourceID, Creator: "alice", Name: "Namespace explanation",

		Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}},
	}, "source-request")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := markSessionReady(ctx, client, source.GetId(), "source.example"); err != nil {
		t.Fatal(err)
	}
	first := newSessionTask("task-1", "message-1")
	first.ContextID = source.GetContextId()
	first.History[0].ContextID = source.GetContextId()
	first.History[0].TaskID = first.ID
	first.History[0].ReferenceTasks = []a2a.TaskID{first.ID}
	first.Status.Message = &a2a.Message{ID: "message-1", Role: a2a.MessageRoleAgent, TaskID: first.ID, ContextID: source.GetContextId()}
	if _, err := client.CreateRuntimeTask(ctx, source.GetId(), taskMutationHash("message-request-1"), first, ""); err != nil {
		t.Fatal(err)
	}
	first.Status.State = a2a.TaskStateInputRequired
	if err := saveRuntimeTask(t, client, source.GetId(), first, first,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-1", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}); err != nil {
		t.Fatal(err)
	}
	_, _, err = client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: uuid.NewString(), SessionId: source.GetId(), HeadTaskId: "task-1"}, "alice", "hitl-checkpoint-request")
	require.ErrorIs(t, err, ErrFailedPrecondition)

	first.Status.State = a2a.TaskStateCompleted
	if err := saveRuntimeTask(t, client, source.GetId(), first, first,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-1", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}); err != nil {
		t.Fatal(err)
	}
	checkpoint, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "99999999-9999-4999-8999-999999999999", SessionId: source.GetId(), HeadTaskId: "task-1"}, "alice", "checkpoint-request-1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetSessionCheckpointForkSource(ctx, checkpoint.GetId(), "alice")
	require.ErrorIs(t, err, ErrNotFound, "creating checkpoints cannot supply fork provenance")
	if _, err := client.FinalizeSessionCheckpoint(ctx, checkpoint.GetId(), "tag-uid-1", "s3://tags/checkpoint", ""); err != nil {
		t.Fatal(err)
	}
	_, err = client.UpdateSessionName(ctx, source.GetId(), "alice", "Renamed after checkpoint")
	require.NoError(t, err)
	_, err = client.UpdateCheckpointName(ctx, checkpoint.GetId(), "alice", "Before the detour")
	require.NoError(t, err)

	// Completed tasks are immutable; later tasks must not change this checkpoint.
	first.Status.Message = a2a.NewMessageForTask(a2a.MessageRoleAgent, first, a2a.NewTextPart("source advanced"))
	require.ErrorIs(t, saveRuntimeTask(t, client, source.Id, first, first, nil), ErrFailedPrecondition)

	second := newSessionTask("task-2", "message-2")
	second.ContextID = source.GetContextId()
	if _, err := client.CreateRuntimeTask(ctx, source.GetId(), taskMutationHash("message-request-2"), second, ""); err != nil {
		t.Fatal(err)
	}
	second.Status.State = a2a.TaskStateCompleted
	if err := saveRuntimeTask(t, client, source.GetId(), second, second,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/snapshot-2", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}); err != nil {
		t.Fatal(err)
	}
	if err := deleteSession(ctx, client, source.GetId()); err != nil {
		t.Fatal(err)
	}

	_, err = client.GetSession(ctx, source.GetId(), "alice")
	require.ErrorIs(t, err, ErrNotFound, "ordinary Session reads still hide deleted sources")
	forkSource, err := client.GetSessionCheckpointForkSource(ctx, checkpoint.GetId(), "alice")
	require.NoError(t, err)
	require.Equal(t, revision.Namespace, forkSource.Agent.Namespace)
	require.Equal(t, revision.AgentName, forkSource.Agent.Name)
	require.Equal(t, source.GetId(), forkSource.Checkpoint.GetSessionId())
	require.Equal(t, "Before the detour", forkSource.Checkpoint.GetName())
	require.Equal(t, &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://tags/checkpoint", Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}, forkSource.Snapshot)
	require.Equal(t, "tag-uid-1", forkSource.TagUID)
	_, err = client.GetSessionCheckpointForkSource(ctx, checkpoint.GetId(), "bob")
	require.ErrorIs(t, err, ErrNotFound, "retained provenance remains owner-scoped")
	_, err = client.GetSessionCheckpointForkSource(ctx, uuid.NewString(), "alice")
	require.ErrorIs(t, err, ErrNotFound)

	fork, created, err := client.ForkSession(ctx, checkpoint.GetId(), "alice", "fork-request-1", forkID)
	require.Equal(t, "Before the detour", fork.GetName())
	if err != nil || !created {
		t.Fatalf("ForkSession() = %+v, created %v, error %v", fork, created, err)
	}
	if fork.GetId() != forkID || fork.GetPreparedRevision() != revision.Revision || fork.GetA2AAuthority() != "" ||
		fork.GetState() != apiv1.RuntimeState_RUNTIME_STATE_CREATING ||
		fork.GetAgent().GetRef().GetName() != "assistant" {
		t.Fatalf("fork = %+v", fork)
	}
	sessions, err := client.ListSessions(ctx, SessionQuery{
		UserID: "alice", Limit: 10,
	})
	if err != nil || len(sessions) != 1 || sessions[0].GetId() != fork.GetId() {
		t.Fatalf("listed forks = %+v, error %v", sessions, err)
	}
	tasks, total, err := client.ListSessionTasks(ctx, fork.GetId(), "", a2a.TaskStateUnspecified, nil, 10, nil)
	if err != nil || total != 1 || len(tasks) != 1 {
		t.Fatalf("fork tasks = %+v, total %d, error %v", tasks, total, err)
	}
	copied := tasks[0]
	require.Equal(t, a2a.TaskStateCompleted, copied.Status.State)
	if copied.ID == first.ID || copied.ContextID != fork.GetId() || len(copied.History) != 1 ||
		copied.History[0].ID != first.History[0].ID || copied.History[0].ContextID != fork.GetId() ||
		copied.History[0].TaskID != copied.ID || copied.History[0].ReferenceTasks[0] != copied.ID ||
		copied.Status.Message.ID != copied.History[0].ID || copied.Status.Message.TaskID != copied.ID {
		t.Fatalf("reidentified task = %+v", copied)
	}
	var snapshotUID string
	require.NoError(t, db.QueryRow(ctx, `
  SELECT snapshot_uri FROM session_task
  WHERE history_id = (SELECT history_id FROM session WHERE id = $1) AND id = $2
 `, fork.GetId(), copied.ID).Scan(&snapshotUID))
	require.Equal(t, "s3://tags/checkpoint", snapshotUID)
	replayed, created, err := client.ForkSession(ctx, checkpoint.GetId(), "alice", "fork-request-1", "ignored")
	if err != nil || created || replayed.GetId() != fork.GetId() {
		t.Fatalf("replayed fork = %+v, created %v, error %v", replayed, created, err)
	}
	if _, _, err := client.ForkSession(ctx, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "alice", "fork-request-1", "ignored"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting fork request error = %v", err)
	}
	if pinned, err := client.SessionCheckpointPinned(ctx, checkpoint.GetId()); err != nil || !pinned {
		t.Fatalf("referenced checkpoint pinned = %v, error %v", pinned, err)
	}

	if _, err := markSessionReady(ctx, client, fork.GetId(), "fork.example"); err != nil {
		t.Fatal(err)
	}
	checkpoint2, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{Id: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", SessionId: fork.GetId(), HeadTaskId: string(copied.ID)}, "alice", "checkpoint-request-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.FinalizeSessionCheckpoint(ctx, checkpoint2.GetId(), "tag-uid-2", "s3://tags/checkpoint", ""); err != nil {
		t.Fatal(err)
	}
	if err := deleteSession(ctx, client, fork.GetId()); err != nil {
		t.Fatal(err)
	}
	fork2, created, err := client.ForkSession(ctx, checkpoint2.GetId(), "alice", "fork-request-2", fork2ID)
	require.Equal(t, fork.GetId()+"-"+string(copied.ID), fork2.GetName())
	if err != nil || !created || fork2.GetId() != fork2ID {
		t.Fatalf("fork of fork = %+v, created %v, error %v", fork2, created, err)
	}
	// Deleting a fork releases its checkpoint pin but preserves its original
	// request identity, even after that checkpoint itself has been removed.
	_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice")
	require.NoError(t, err)
	require.NoError(t, client.DeleteSessionCheckpoint(ctx, checkpoint.GetId(), "alice"))
	_, _, err = client.ForkSession(ctx, checkpoint.GetId(), "alice", "fork-request-1", uuid.NewString())
	require.ErrorIs(t, err, ErrFailedPrecondition)
	_, _, err = client.ForkSession(ctx, checkpoint2.GetId(), "alice", "fork-request-1", uuid.NewString())
	require.ErrorIs(t, err, ErrIdempotencyConflict)
}

func TestSessionCreateAndTransitions(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := context.Background()
	revision := RuntimeRevision{
		Revision: "revision-1", Namespace: "team-a",
		AgentName: "assistant", AgentUID: "template-uid",

		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{Name: "assistant"}, EgressDestinations: []string{},
		ActorTemplateAtespace: "team-a", ActorTemplateName: "assistant-kagent-revision",
		ActorTemplateUID: "actor-template-uid", ActorTemplateSpecDigest: "spec-digest",
	}
	pair := AgentDefinition{
		Namespace: "team-a", AgentName: "assistant", AgentUID: "template-uid",
		DesiredRevision: revision.Revision,
	}
	if err := client.UpsertAgentDefinition(ctx, pair); err != nil {
		t.Fatal(err)
	}
	if err := recordErr(client.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})); err != nil {
		t.Fatal(err)
	}

	storedRevision, err := client.GetRuntimeRevision(ctx, revision.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if storedRevision.AgentCard.GetName() != "assistant" {
		t.Fatalf("GetRuntimeRevision() Agent Card = %s: %v", storedRevision.AgentCard, err)
	}
	if storedRevision.ActorTemplateSpecDigest != "spec-digest" {
		t.Fatalf("GetRuntimeRevision() ActorTemplateSpecDigest = %q", storedRevision.ActorTemplateSpecDigest)
	}

	request := &apiv1.Session{
		Id: "11111111-1111-4111-8111-111111111111", Creator: "alice",

		Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "assistant"}},
	}
	created, wasCreated, err := client.CreateSession(ctx, request, "request-1")
	if err != nil || !wasCreated {
		t.Fatalf("first CreateSession() = created %v, error %v", wasCreated, err)
	}
	request.Id = "22222222-2222-4222-8222-222222222222"
	replayed, wasCreated, err := client.CreateSession(ctx, request, "request-1")
	if err != nil || wasCreated {
		t.Fatalf("replayed CreateSession() = created %v, error %v", wasCreated, err)
	}
	if replayed.GetId() != created.GetId() || replayed.GetPreparedRevision() != revision.Revision {
		t.Fatalf("replayed session = %+v, want id %q revision %q", replayed, created.GetId(), revision.Revision)
	}
	sessions, err := client.ListSessions(ctx, SessionQuery{
		UserID: "alice", Limit: 10,
	})
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions() = %v, error %v", sessions, err)
	}
	ready, err := markSessionReady(ctx, client, created.GetId(), "actor.example")
	if err != nil {
		t.Fatal(err)
	}
	suspend, err := client.BeginSessionOperation(ctx, ready.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_SUSPEND, false)
	require.NoError(t, err)
	_, err = client.BeginSessionOperation(ctx, ready.Id, apiv1.RuntimeOperation_RUNTIME_OPERATION_RESUME, false)
	require.ErrorIs(t, err, ErrConflict)
	executor := uuid.New()
	claimed, err := client.ClaimSessionOperation(ctx, ready.Id, suspend.ID, executor)
	require.NoError(t, err)
	require.True(t, claimed)
	suspended, err := client.FinishSessionOperation(ctx, ready.Id, suspend.ID, executor, "", "", "")
	require.NoError(t, err)
	require.Equal(t, apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED, suspended.State)

	request.Agent.Ref.Name = "different"
	if _, _, err := client.CreateSession(ctx, request, "request-1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting request error = %v", err)
	}
}

func newSessionTask(id, messageID string) *a2a.Task {
	now := time.Now()
	return &a2a.Task{
		ID: a2a.TaskID(id), ContextID: "11111111-1111-4111-8111-111111111111",
		Status:  a2a.TaskStatus{State: a2a.TaskStateWorking, Timestamp: &now},
		History: []*a2a.Message{{ID: messageID, Role: a2a.MessageRoleUser}},
	}
}

func insertReadySessionFixture(t *testing.T, db dbExecutor, id, requestID string, data []byte) {
	t.Helper()
	_, err := db.Exec(t.Context(), `
		WITH history AS (
			INSERT INTO a2a_context (id, context_id) VALUES ($1, $1)
			RETURNING id, context_id
		), runtime AS (
			INSERT INTO runtime_instance (id, kind, user_id, request_id, state, operation)
			VALUES ($1, 'agent', 'alice', $2, 'RUNTIME_STATE_READY', 'RUNTIME_OPERATION_NONE')
			RETURNING id
		)
		INSERT INTO session (id, context_id, history_id, data)
		SELECT runtime.id, history.context_id, history.id, $3 FROM runtime CROSS JOIN history
	`, id, requestID, data)
	require.NoError(t, err)
}

// sessionFixture installs a runnable agent — a template/harness pair with a
// successful revision — so sessions can be created against it.
func sessionFixture(t *testing.T, client *Client, ctx context.Context, namespace, revisionID, template, harness string) {
	t.Helper()
	revision := RuntimeRevision{
		Revision: revisionID, Namespace: namespace,
		AgentName: template, AgentUID: template + "-uid", HarnessType: harness,

		SourceSnapshot: []byte("{}"), AgentCard: &a2apb.AgentCard{}, EgressDestinations: []string{},
		ActorTemplateAtespace: namespace, ActorTemplateName: revisionID + "-actor-template",
		ActorTemplateUID: revisionID + "-actor-uid",
	}
	pair := AgentDefinition{
		Namespace: namespace, AgentName: template, AgentUID: template + "-uid",
		DesiredRevision: revisionID,
	}
	if err := client.UpsertAgentDefinition(ctx, pair); err != nil {
		t.Fatal(err)
	}
	if err := recordErr(client.RecordRuntimeRevision(ctx, revision, RecordRevisionOptions{Ready: true})); err != nil {
		t.Fatal(err)
	}
}

func newSessionRequest(id, template, harness, name string) *apiv1.Session {
	return &apiv1.Session{
		Id: id, Creator: "alice", Name: name,

		Agent: &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: template}},
	}
}

func TestSessionsUseOwnerAndIDAcrossTargetNamespaces(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	for _, namespace := range []string{"team-a", "team-b"} {
		sessionFixture(t, c, ctx, namespace, namespace+"-revision", "assistant", "kagent")
	}
	first := newSessionRequest(uuid.NewString(), "assistant", "kagent", "")
	created, _, err := c.CreateSession(ctx, first, "request")
	require.NoError(t, err)
	second := proto.CloneOf(first)
	second.Id = uuid.NewString()
	second.Agent.Ref.Namespace = "team-b"
	_, _, err = c.CreateSession(ctx, second, "request")
	require.ErrorIs(t, err, ErrIdempotencyConflict, "request IDs belong to the caller, across targets")
	other, _, err := c.CreateSession(ctx, second, "other-request")
	require.NoError(t, err)
	rows, err := c.ListSessions(ctx, SessionQuery{UserID: "alice", Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	filtered, err := c.ListSessions(ctx, SessionQuery{UserID: "alice", Limit: 10, Agent: second.Agent.Ref})
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	require.Equal(t, other.Id, filtered[0].Id)
	loaded, err := c.GetSession(ctx, created.Id, "alice")
	require.NoError(t, err)
	require.Equal(t, "team-a", loaded.Agent.Ref.Namespace)
	_, err = c.GetSession(ctx, created.Id, "bob")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestSessionNameRoundTripsAndRenames(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := context.Background()
	sessionFixture(t, client, ctx, "team-a", "revision-1", "assistant", "kagent")
	namedID := "11111111-1111-4111-8111-111111111111"
	unnamedID := "22222222-2222-4222-8222-222222222222"

	for _, test := range []struct {
		name     string
		id       string
		given    string
		wantName string
	}{
		{name: "a name round-trips", id: namedID, given: "Debugging the ingress", wantName: "Debugging the ingress"},
		// A session created without a name must read back empty, which is how
		// every row written before the column existed reads.
		{name: "an omitted name stays empty", id: unnamedID, given: "", wantName: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			created, wasCreated, err := client.CreateSession(ctx, newSessionRequest(test.id, "assistant", "kagent", test.given), test.id)
			if err != nil || !wasCreated {
				t.Fatalf("CreateSession() = created %v, error %v", wasCreated, err)
			}
			if created.GetName() != test.wantName {
				t.Fatalf("created name = %q, want %q", created.GetName(), test.wantName)
			}
			read, err := client.GetSession(ctx, test.id, "alice")
			if err != nil || read.GetName() != test.wantName {
				t.Fatalf("re-read name = %q (%v), want %q", read.GetName(), err, test.wantName)
			}
		})
	}

	renamed, err := client.UpdateSessionName(ctx, unnamedID, "alice", "Named afterwards")
	if err != nil || renamed.GetName() != "Named afterwards" {
		t.Fatalf("UpdateSessionName() = %+v, error %v", renamed, err)
	}
	// The renamed protobuf must survive a re-read, not just be echoed back.
	read, err := client.GetSession(ctx, unnamedID, "alice")
	if err != nil || read.GetName() != "Named afterwards" {
		t.Fatalf("re-read after rename = %+v, error %v", read, err)
	}
	// Renaming back to empty must be possible, or a name can never be undone.
	cleared, err := client.UpdateSessionName(ctx, unnamedID, "alice", "")
	if err != nil || cleared.GetName() != "" {
		t.Fatalf("UpdateSessionName(\"\") = %+v, error %v", cleared, err)
	}
	// A rename is scoped to the owner, so it cannot reach another reader's row.
	if _, err := client.UpdateSessionName(ctx, namedID, "bob", "Stolen"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSessionName() as another user error = %v, want %v", err, ErrNotFound)
	}
	if _, err := client.UpdateSessionName(ctx, "33333333-3333-4333-8333-333333333333", "alice", "Nothing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSessionName() of a missing session error = %v, want %v", err, ErrNotFound)
	}
}

func TestListSessionsFiltersByAgent(t *testing.T) {
	c := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	for _, name := range []string{"reviewer", "researcher"} {
		sessionFixture(t, c, ctx, "team-a", name+"-revision", name, "")
		_, _, err := c.CreateSession(ctx, newSessionRequest(uuid.NewString(), name, "", ""), name)
		require.NoError(t, err)
	}
	for _, name := range []string{"reviewer", "researcher", "missing"} {
		got, err := c.ListSessions(ctx, SessionQuery{UserID: "alice", Limit: 10, Agent: &apiv1.ResourceReference{Namespace: "team-a", Name: name}})
		require.NoError(t, err)
		if name == "missing" {
			require.Empty(t, got)
		} else {
			require.Len(t, got, 1)
			require.Equal(t, name+"-revision", got[0].PreparedRevision)
		}
	}
}

func TestForkTaskOrderAndAuthorityIsolation(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	source, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", "Source"), uuid.NewString())
	require.NoError(t, err)
	_, err = markSessionReady(ctx, client, source.GetId(), "source.example")
	require.NoError(t, err)
	require.Equal(t, source.GetId(), source.GetContextId())
	sourceRow, err := readSession(ctx, client.db, source.GetId())
	require.NoError(t, err)
	require.NotEqual(t, source.GetId(), sourceRow.HistoryID.String())
	require.NotEqual(t, source.GetContextId(), sourceRow.HistoryID.String())

	// Reverse lexical order and identical timestamps must not determine chronology.
	stamp := time.Now()
	for _, id := range []string{"z-first", "a-second"} {
		task := newSessionTask(id, "message-"+id)
		task.ContextID = source.GetContextId()
		task.Status.Timestamp = &stamp
		_, err := client.CreateRuntimeTask(ctx, source.GetId(), taskMutationHash(id), task, "")
		require.NoError(t, err)
		task.Status.State = a2a.TaskStateCompleted
		require.NoError(t, saveRuntimeTask(t, client, source.GetId(), task, task,
			&SessionTaskSnapshot{Atespace: "team-a", URI: "snapshot-" + id, Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
	}
	checkpoint, _, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{
		Id: uuid.NewString(), SessionId: source.GetId(), HeadTaskId: "a-second",
	}, "alice", uuid.NewString())
	require.NoError(t, err)
	waiting, err := client.GetSessionTask(ctx, source.GetId(), "z-first", nil)
	require.NoError(t, err)
	require.ErrorIs(t, saveRuntimeTask(t, client, source.GetId(), waiting, waiting, nil), ErrFailedPrecondition)
	_, err = client.FinalizeSessionCheckpoint(ctx, checkpoint.GetId(), "tag", "tag-snapshot", "")
	require.NoError(t, err)
	_, _, err = client.ForkSession(ctx, checkpoint.GetId(), "bob", uuid.NewString(), uuid.NewString())
	require.ErrorIs(t, err, ErrNotFound)
	fork, _, err := client.ForkSession(ctx, checkpoint.GetId(), "alice", uuid.NewString(), uuid.NewString())
	require.NoError(t, err)
	_, err = markSessionReady(ctx, client, fork.GetId(), "fork.example")
	require.NoError(t, err)
	require.Equal(t, fork.GetId(), fork.GetContextId())
	require.NotEqual(t, source.GetContextId(), fork.GetContextId())
	forkRow, err := readSession(ctx, client.db, fork.GetId())
	require.NoError(t, err)
	require.NotEqual(t, sourceRow.HistoryID, forkRow.HistoryID)

	var forkHead string
	for _, session := range []*apiv1.Session{source, fork} {
		page, total, err := client.ListSessionTasks(ctx, session.GetId(), "", a2a.TaskStateUnspecified, nil, 1, nil)
		require.NoError(t, err)
		require.Equal(t, 2, total)
		require.Len(t, page, 1)
		require.Equal(t, "message-z-first", page[0].History[0].ID)
		page, _, err = client.ListSessionTasks(ctx, session.GetId(), string(page[0].ID), a2a.TaskStateUnspecified, nil, 1, nil)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, "message-a-second", page[0].History[0].ID)
		if session.Id == fork.Id {
			forkHead = string(page[0].ID)
		}
	}
	// A fork can itself be checkpointed without losing task chronology.
	nested, snapshot, err := client.ReserveSessionCheckpoint(ctx, &apiv1.Checkpoint{
		Id: uuid.NewString(), SessionId: fork.GetId(), HeadTaskId: forkHead,
	}, "alice", uuid.NewString())
	require.NoError(t, err)
	require.Equal(t, "tag-snapshot", snapshot.URI)
	_, err = client.FinalizeSessionCheckpoint(ctx, nested.GetId(), "nested-tag", "nested-snapshot", "")
	require.NoError(t, err)
	fork2, _, err := client.ForkSession(ctx, nested.GetId(), "alice", uuid.NewString(), uuid.NewString())
	require.NoError(t, err)
	tasks, _, err := client.ListSessionTasks(ctx, fork2.GetId(), "", a2a.TaskStateUnspecified, nil, 10, nil)
	require.NoError(t, err)
	require.Len(t, tasks, 2)
	require.Equal(t, "message-z-first", tasks[0].History[0].ID)
	require.Equal(t, a2a.TaskStateCompleted, tasks[0].Status.State)
	require.Equal(t, "message-a-second", tasks[1].History[0].ID)
	require.NotEqual(t, forkHead, string(tasks[1].ID))
	wrong := *waiting
	wrong.ContextID = fork.GetId()
	require.Error(t, saveRuntimeTask(t, client, fork.GetId(), &wrong, &wrong, nil))
}

// markSessionReady completes creation through the lifecycle operations.
func markSessionReady(ctx context.Context, client *Client, id, authority string) (*apiv1.Session, error) {
	return finishSessionOperation(ctx, client, id, apiv1.RuntimeOperation_RUNTIME_OPERATION_CREATE, authority)
}

func TestSessionShareCreationRequiresOwner(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "create")
	require.NoError(t, err)
	share := &apiv1.SessionShare{
		Id: uuid.NewString(), SessionId: session.Id,
	}
	_, err = client.CreateSessionShare(ctx, share, "token", []byte("token"), "alice", "")
	require.ErrorIs(t, err, ErrShareEmpty, "a conversation nobody has spoken in has nothing to share")
	startConversation(t, client, session)
	_, err = client.CreateSessionShare(ctx, share, "token", []byte("token"), "bob", "")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSessionShareByTokenHash(ctx, []byte("token"))
	require.ErrorIs(t, err, ErrNotFound)

	created, err := client.CreateSessionShare(ctx, share, "token", []byte("token"), "alice", "")
	require.NoError(t, err)
	require.Equal(t, share.Id, created.Id)
	require.NotNil(t, created.CreatedAt)
	require.Nil(t, share.CreatedAt)

	require.NoError(t, deleteSession(ctx, client, session.Id))
	share.Id = uuid.NewString()
	_, err = client.CreateSessionShare(ctx, share, "missing-token", []byte("missing-token"), "alice", "")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestSessionShareExpiry(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), "create")
	require.NoError(t, err)
	startConversation(t, client, session)
	newShare := func(expiresAt time.Time) *apiv1.SessionShare {
		return &apiv1.SessionShare{
			Id: uuid.NewString(), SessionId: session.Id,
			ExpiresAt: timestamppb.New(expiresAt),
		}
	}

	live, err := client.CreateSessionShare(ctx, newShare(time.Now().Add(time.Hour)), "live", []byte("live"), "alice", "")
	require.NoError(t, err)
	resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("live"))
	require.NoError(t, err)
	require.Equal(t, "alice", resolved.OwnerUserID)
	require.True(t, proto.Equal(live, resolved.Share), "the expiry survives the round trip")

	// A Session has one share, so the live one makes way for one that expires.
	require.NoError(t, client.DeleteSessionShare(ctx, live.GetId(), "alice"))
	short := newShare(time.Now().Add(time.Hour))
	_, err = client.CreateSessionShare(ctx, short, "expired", []byte("expired"), "alice", "")
	require.NoError(t, err)
	require.NoError(t, execSQL(ctx, client.db, `UPDATE session_share SET expires_at = now() - interval '1 second' WHERE id = $1`, short.Id))

	_, err = client.GetSessionShareByTokenHash(ctx, []byte("expired"))
	require.ErrorIs(t, err, ErrNotFound, "an expired share's token grants nothing")
	listed, err := client.ListSessionShares(ctx, session.Id, "alice")
	require.NoError(t, err)
	require.Empty(t, listed, "an expired share is as good as none")

	// So sharing again replaces it, under a new link, rather than being refused.
	_, err = client.CreateSessionShare(ctx, newShare(time.Now().Add(time.Hour)), "again", []byte("again"), "alice", "")
	require.NoError(t, err)
	listed, err = client.ListSessionShares(ctx, session.Id, "alice")
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, "again", listed[0].GetToken())
	shares, err := queryOne(ctx, client.db, `SELECT count(*) FROM session_share WHERE session_id = $1`, pgx.RowTo[int], session.Id)
	require.NoError(t, err)
	require.Equal(t, 1, shares, "the expired share is removed, not left beside the new one")
}

func TestDeletedSessionPreservesRequestIdentityAndHidesAccess(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	request := newSessionRequest(uuid.NewString(), "assistant", "kagent", "original")
	session, _, err := client.CreateSession(ctx, request, "stable-request")
	require.NoError(t, err)
	session, err = markSessionReady(ctx, client, session.Id, "runtime.example")
	require.NoError(t, err)
	task := newSessionTask("task", "message")
	task.ContextID = session.ContextId
	_, err = client.CreateRuntimeTask(ctx, session.Id, taskMutationHash("hash"), task, "")
	require.NoError(t, err)
	task.Status.State = a2a.TaskStateInputRequired
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task, nil))
	share := &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}
	_, err = client.CreateSessionShare(ctx, share, "token", []byte("token"), "alice", "")
	require.NoError(t, err)
	require.NoError(t, deleteSession(ctx, client, session.Id))
	require.NoError(t, deleteSession(ctx, client, session.Id))
	_, err = client.GetSessionByID(ctx, session.Id)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSession(ctx, session.Id, "alice")
	require.ErrorIs(t, err, ErrNotFound)
	sessions, err := client.ListSessions(ctx, SessionQuery{AllUsers: true, Limit: 10})
	require.NoError(t, err)
	require.Empty(t, sessions)
	_, err = client.UpdateSessionName(ctx, session.Id, "alice", "resurrect")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSessionShareByTokenHash(ctx, []byte("token"))
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.CreateSessionShare(ctx, share, "new token", []byte("new token"), "alice", "")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.GetSessionTask(ctx, session.Id, string(task.ID), nil)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = client.CreateRuntimeTask(ctx, session.Id, taskMutationHash("hash"), task, "")
	require.ErrorIs(t, err, ErrNotFound, "even task retries must respect deletion")
	_, err = client.UpdateSessionTask(ctx, session.Id, 1, taskMutationHash("reply"), task, task, "")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, saveRuntimeTask(t, client, session.Id, task, task, nil), ErrNotFound)
	request.Id = uuid.NewString()
	_, created, err := client.CreateSession(ctx, request, "stable-request")
	require.ErrorIs(t, err, ErrFailedPrecondition)
	require.False(t, created)
	request.Agent.Ref.Name = "different"
	_, _, err = client.CreateSession(ctx, request, "stable-request")
	require.ErrorIs(t, err, ErrIdempotencyConflict)
	// Tombstones release the revision FK and no longer block runtime cleanup.
	require.NoError(t, client.RetireAgentIdentities(ctx, "team-a", "assistant"))
	revisions, err := client.ListUnreferencedRuntimeRevisions(ctx)
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	_, err = client.BeginRuntimeRevisionDeletion(ctx, "revision")
	require.NoError(t, err)
	require.NoError(t, client.DeleteRuntimeRevision(ctx, "revision", revisions[0].ActorTemplateUID))
}

func TestShareCreationRacesSessionDeletion(t *testing.T) {
	client := NewClient(setupTestDB(t), "public")
	ctx := t.Context()
	sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
	for range 8 {
		session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		startConversation(t, client, session)
		token := []byte(uuid.NewString())
		share := &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}
		start := make(chan struct{})
		shared, deleted := make(chan error, 1), make(chan error, 1)
		go func() {
			<-start
			_, err := client.CreateSessionShare(ctx, share, string(token), token, "alice", "")
			shared <- err
		}()
		go func() {
			<-start
			deleted <- deleteSession(ctx, client, session.Id)
		}()
		close(start)
		shareErr, deleteErr := <-shared, <-deleted
		require.NoError(t, deleteErr)
		if shareErr != nil {
			require.ErrorIs(t, shareErr, ErrNotFound)
		}
		_, err = client.GetSessionShareByTokenHash(ctx, token)
		require.ErrorIs(t, err, ErrNotFound)
		// A revoked share must actually be removed, releasing its unique token hash.
		other, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		startConversation(t, client, other)
		share.SessionId = other.Id
		_, err = client.CreateSessionShare(ctx, share, string(token), token, "alice", "")
		require.NoError(t, err)
	}
}

// readyCheckpointFixture gives owner a ready session whose one completed turn is
// saved as a READY checkpoint of the given fidelity.
func readyCheckpointFixture(t *testing.T, client *Client, owner, fidelity string) (*apiv1.Session, *apiv1.Checkpoint) {
	t.Helper()
	return checkpointFixture(t, client, owner, fidelity, client.ReserveSessionCheckpoint)
}

// shareCheckpointFixture is readyCheckpointFixture with the checkpoint saved for
// a share, as the state its readers fork from.
func shareCheckpointFixture(t *testing.T, client *Client, owner, fidelity string) (*apiv1.Session, *apiv1.Checkpoint) {
	t.Helper()
	return checkpointFixture(t, client, owner, fidelity, client.ReserveShareCheckpoint)
}

// startConversation readies session and gives it one finished turn, which is
// what sharing it needs.
func startConversation(t *testing.T, client *Client, session *apiv1.Session) *apiv1.Session {
	t.Helper()
	ready, err := markSessionReady(t.Context(), client, session.Id, "agent.example")
	require.NoError(t, err)
	continueConversation(t, client, ready)
	return ready
}

func checkpointFixture(t *testing.T, client *Client, owner, fidelity string,
	reserve func(context.Context, *apiv1.Checkpoint, string, string) (*apiv1.Checkpoint, *SessionTaskSnapshot, error),
) (*apiv1.Session, *apiv1.Checkpoint) {
	t.Helper()
	session, checkpoint := reservedCheckpointFixture(t, client, owner, fidelity, reserve)
	checkpoint, err := client.FinalizeSessionCheckpoint(t.Context(), checkpoint.Id, "tag-uid", "s3://tags/checkpoint", "")
	require.NoError(t, err)
	return session, checkpoint
}

// reservedCheckpointFixture leaves a checkpoint CREATING, as a save that has
// not ended does.
func reservedCheckpointFixture(t *testing.T, client *Client, owner, fidelity string,
	reserve func(context.Context, *apiv1.Checkpoint, string, string) (*apiv1.Checkpoint, *SessionTaskSnapshot, error),
) (*apiv1.Session, *apiv1.Checkpoint) {
	t.Helper()
	ctx := t.Context()
	request := newSessionRequest(uuid.NewString(), "assistant", "kagent", "")
	request.Creator = owner
	session, _, err := client.CreateSession(ctx, request, uuid.NewString())
	require.NoError(t, err)
	session, err = markSessionReady(ctx, client, session.Id, "agent.example")
	require.NoError(t, err)
	task := newSessionTask(uuid.NewString(), "message")
	task.ContextID = session.ContextId
	task.Status.State = a2a.TaskStateCompleted
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/turn", Fidelity: fidelity}))
	checkpoint, _, err := reserve(ctx,
		&apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(task.ID)}, owner, uuid.NewString())
	require.NoError(t, err)
	return session, checkpoint
}

func checkpointShareClient(t *testing.T) *Client {
	t.Helper()
	client := NewClient(setupTestDB(t), "public")
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	return client
}

func TestDeleteCheckpointAForkStartsFrom(t *testing.T) {
	t.Run("Given a deleted checkpoint a fork still starts from, when its owner repeats the request that created it, assert that the request is refused as deleted", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)
		requestID, err := queryOne(ctx, client.db, `SELECT request_id FROM session_checkpoint WHERE id = $1`, pgx.RowTo[string], checkpoint.Id)
		require.NoError(t, err)
		repeat := func() (*apiv1.Checkpoint, error) {
			repeated, _, err := client.ReserveSessionCheckpoint(ctx,
				&apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: checkpoint.HeadTaskId}, "alice", requestID)
			return repeated, err
		}
		// While it is live the repeat answers with it, so the refusal below is the deletion's.
		repeated, err := repeat()
		require.NoError(t, err)
		require.Equal(t, checkpoint.Id, repeated.Id)
		_, _, err = client.ForkSession(ctx, checkpoint.Id, "alice", "fork-request", uuid.NewString())
		require.NoError(t, err)
		_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.Id, "alice")
		require.NoError(t, err)

		_, err = repeat()

		require.ErrorIs(t, err, ErrCheckpointDeleted)
		require.ErrorIs(t, err, ErrFailedPrecondition)
	})

	t.Run("Given a checkpoint a fork starts from, when its owner deletes it, assert that it is hidden and kept until the fork is deleted", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		_, checkpoint := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)
		fork, _, err := client.ForkSession(ctx, checkpoint.Id, "alice", "fork-request", uuid.NewString())
		require.NoError(t, err)

		_, _, err = client.BeginDeleteSessionCheckpoint(ctx, checkpoint.Id, "alice")
		require.NoError(t, err)

		_, err = client.GetSessionCheckpoint(ctx, checkpoint.Id, "alice")
		require.ErrorIs(t, err, ErrNotFound, "a deleted checkpoint is hidden at once")
		_, _, err = client.ForkSession(ctx, checkpoint.Id, "alice", "second-fork", uuid.NewString())
		require.ErrorIs(t, err, ErrNotFound, "a deleted checkpoint takes no new fork")
		pinned, err := client.SessionCheckpointPinned(ctx, checkpoint.Id)
		require.NoError(t, err)
		require.True(t, pinned)
		removable, err := client.ListDeletingSessionCheckpoints(ctx, "", 10)
		require.NoError(t, err)
		require.Empty(t, removable, "cleanup must not see a checkpoint a fork starts from")
		require.NoError(t, client.DeleteSessionCheckpoint(ctx, checkpoint.Id, "alice"))
		snapshot, err := client.GetSessionForkSnapshot(ctx, fork.Id)
		require.NoError(t, err, "the fork still reads the snapshot it starts from")
		require.Equal(t, "s3://tags/checkpoint", snapshot.URI)
		retried, created, err := client.ForkSession(ctx, checkpoint.Id, "alice", "fork-request", uuid.NewString())
		require.NoError(t, err, "a retry of the existing fork survives the deletion")
		require.False(t, created)
		require.Equal(t, fork.Id, retried.Id)

		require.NoError(t, deleteSession(ctx, client, fork.Id))

		removable, err = client.ListDeletingSessionCheckpoints(ctx, "", 10)
		require.NoError(t, err)
		require.Len(t, removable, 1)
		require.Equal(t, DeletingSessionCheckpoint{
			ID: checkpoint.Id, UserID: "alice", TagUID: "tag-uid",
			Snapshot: &SessionTaskSnapshot{Atespace: "team-a", URI: "s3://tags/checkpoint", Fidelity: testVolumesFidelity},
		}, removable[0])
		require.NoError(t, client.DeleteSessionCheckpoint(ctx, checkpoint.Id, "alice"))
		removable, err = client.ListDeletingSessionCheckpoints(ctx, "", 10)
		require.NoError(t, err)
		require.Empty(t, removable)
	})

	t.Run("Given a checkpoint no fork starts from, when its owner deletes it, assert that cleanup may remove it at once", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		_, checkpoint := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)
		_, kept := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)

		_, _, err := client.BeginDeleteSessionCheckpoint(ctx, checkpoint.Id, "alice")
		require.NoError(t, err)

		pinned, err := client.SessionCheckpointPinned(ctx, checkpoint.Id)
		require.NoError(t, err)
		require.False(t, pinned)
		removable, err := client.ListDeletingSessionCheckpoints(ctx, "", 10)
		require.NoError(t, err)
		require.Len(t, removable, 1, "a READY checkpoint is never listed for cleanup")
		require.Equal(t, checkpoint.Id, removable[0].ID)
		_, err = client.GetSessionCheckpoint(ctx, kept.Id, "alice")
		require.NoError(t, err)
	})
}

// continueConversation adds one more completed turn to session.
func continueConversation(t *testing.T, client *Client, session *apiv1.Session) *a2a.Task {
	t.Helper()
	task := newSessionTask(uuid.NewString(), uuid.NewString())
	task.ContextID = session.ContextId
	task.Status.State = a2a.TaskStateCompleted
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/later", Fidelity: testVolumesFidelity}))
	return task
}

// sharedTaskIDs lists the tasks a share's holder reads.
func sharedTaskIDs(t *testing.T, client *Client, tokenHash []byte) []string {
	t.Helper()
	resolved, err := client.GetSessionShareByTokenHash(t.Context(), tokenHash)
	require.NoError(t, err)
	tasks, _, err := client.ListSessionShareTasks(t.Context(), resolved.HistoryID, "", "", nil, 10, nil)
	require.NoError(t, err)
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, string(task.ID))
	}
	return ids
}

func TestSessionShareShowsTheConversationAsItWasShared(t *testing.T) {
	t.Run("Given a shared session, when the conversation continues, assert that the link shows only what was shared until its owner updates it", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")
		require.NoError(t, err)
		require.False(t, share.OutOfDate)
		require.False(t, share.AllowFork)

		later := continueConversation(t, client, session)

		before := sharedTaskIDs(t, client, []byte("token"))
		require.Len(t, before, 1, "a link never shows what was said after it was shared")
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err)
		// The copy is its own conversation: neither live task is reachable through it.
		for _, live := range []string{checkpoint.HeadTaskId, string(later.ID)} {
			_, err = client.GetSessionShareTask(ctx, resolved.HistoryID, live, nil)
			require.ErrorIs(t, err, ErrNotFound)
		}
		shared, err := client.GetSessionShareTask(ctx, resolved.HistoryID, before[0], nil)
		require.NoError(t, err)
		require.NotEqual(t, session.ContextId, shared.ContextID)
		require.NotEmpty(t, shared.History, "the copy carries the turn's messages")
		listed, err := client.ListSessionShares(ctx, session.Id, "alice")
		require.NoError(t, err)
		require.True(t, listed[0].OutOfDate)

		updated, err := client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{Refresh: true})

		require.NoError(t, err)
		require.False(t, updated.OutOfDate)
		require.Equal(t, "token", updated.Token, "updating keeps the link")
		require.Len(t, sharedTaskIDs(t, client, []byte("token")), 2)
		copies, err := queryOne(ctx, client.db, `SELECT count(*) FROM a2a_context WHERE id = $1`, pgx.RowTo[int], resolved.HistoryID)
		require.NoError(t, err)
		require.Zero(t, copies, "the replaced copy is removed")
	})

	t.Run("Given a shared session, when its owner shares it again, assert that the second share is refused", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, _ := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")
		require.NoError(t, err)

		_, err = client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "second", []byte("second"), "alice", "")

		require.ErrorIs(t, err, ErrShareExists)
		_, err = client.GetSessionShareByTokenHash(ctx, []byte("second"))
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("Given a session whose agent is replying, when its owner shares it, assert that the share is refused", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, _ := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		working := newSessionTask(uuid.NewString(), uuid.NewString())
		working.ContextID = session.ContextId
		working.Status.State = a2a.TaskStateWorking
		require.NoError(t, saveRuntimeTask(t, client, session.Id, working, working, nil))

		_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")

		require.ErrorIs(t, err, ErrShareBusy)
	})

	t.Run("Given a shared session, when its owner stops sharing, assert that the link and its copy are gone", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, _ := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")
		require.NoError(t, err)
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err)

		require.NoError(t, client.DeleteSessionShare(ctx, share.Id, "alice"))

		_, err = client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.ErrorIs(t, err, ErrNotFound)
		tasks, _, err := client.ListSessionShareTasks(ctx, resolved.HistoryID, "", "", nil, 10, nil)
		require.NoError(t, err)
		require.Empty(t, tasks)
		_, err = client.GetSessionTask(ctx, session.Id, sharedOwnTaskID(t, client, session), nil)
		require.NoError(t, err, "the owner's conversation is untouched")
	})
}

// sharedOwnTaskID returns the ID of a task in session's own conversation.
func sharedOwnTaskID(t *testing.T, client *Client, session *apiv1.Session) string {
	t.Helper()
	tasks, _, err := client.ListSessionTasks(t.Context(), session.Id, "", "", nil, 1, nil)
	require.NoError(t, err)
	require.NotEmpty(t, tasks)
	return string(tasks[0].ID)
}

func TestSessionShareForkCheckpoint(t *testing.T) {
	// hidden reports whether the owner's checkpoint list omits checkpointID.
	hidden := func(t *testing.T, client *Client, sessionID, checkpointID string) bool {
		t.Helper()
		listed, err := client.ListSessionCheckpoints(t.Context(), sessionID, "alice", "", 10)
		require.NoError(t, err)
		for _, checkpoint := range listed {
			if checkpoint.Id == checkpointID {
				return false
			}
		}
		return true
	}
	deleting := func(t *testing.T, client *Client) []string {
		t.Helper()
		removable, err := client.ListDeletingSessionCheckpoints(t.Context(), "", 10)
		require.NoError(t, err)
		ids := make([]string, 0, len(removable))
		for _, checkpoint := range removable {
			ids = append(ids, checkpoint.ID)
		}
		return ids
	}

	t.Run("Given state saved for a share, when its owner shares allowing a fork, assert that the link forks from it and the owner's snapshot list omits it", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)

		created, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", checkpoint.Id)

		require.NoError(t, err)
		require.True(t, created.AllowFork)
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err)
		require.Equal(t, "alice", resolved.OwnerUserID)
		require.Equal(t, checkpoint.Id, resolved.ForkCheckpointID)
		require.True(t, hidden(t, client, session.Id, checkpoint.Id), "state saved for a share is never one of the owner's snapshots")
		require.Len(t, sharedTaskIDs(t, client, []byte("token")), 1)
	})

	t.Run("Given a share that allows forking, when its owner stops sharing, assert that its saved state is left for cleanup", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", checkpoint.Id)
		require.NoError(t, err)
		require.Empty(t, deleting(t, client))

		require.NoError(t, client.DeleteSessionShare(ctx, share.Id, "alice"))

		require.Equal(t, []string{checkpoint.Id}, deleting(t, client))
	})

	t.Run("Given a share that allows forking, when its owner forbids it, assert that the link turns read-only and its saved state is left for cleanup", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", checkpoint.Id)
		require.NoError(t, err)

		updated, err := client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{ForkCheckpointID: new("")})

		require.NoError(t, err)
		require.False(t, updated.AllowFork)
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err, "the link still opens the conversation")
		require.Empty(t, resolved.ForkCheckpointID)
		require.Equal(t, []string{checkpoint.Id}, deleting(t, client))
	})

	t.Run("Given a read-only share that is up to date, when its owner allows forking from state saved at that point, assert that the link forks from it", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")
		require.NoError(t, err)

		updated, err := client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{ForkCheckpointID: &checkpoint.Id})

		require.NoError(t, err)
		require.True(t, updated.AllowFork)
		require.True(t, hidden(t, client, session.Id, checkpoint.Id))
	})

	t.Run("Given a read-only share the conversation has moved past, when its owner allows forking from later state without updating, assert that the change is refused and nothing is hidden", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, _ := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", "")
		require.NoError(t, err)
		later := continueConversation(t, client, session)
		newer, _, err := client.ReserveShareCheckpoint(ctx,
			&apiv1.Checkpoint{Id: uuid.NewString(), SessionId: session.Id, HeadTaskId: string(later.ID)}, "alice", uuid.NewString())
		require.NoError(t, err)
		newer, err = client.FinalizeSessionCheckpoint(ctx, newer.Id, "tag-uid-2", "s3://tags/later", "")
		require.NoError(t, err)

		_, err = client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{ForkCheckpointID: &newer.Id})

		require.ErrorIs(t, err, ErrShareOutOfDate)
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err)
		require.Empty(t, resolved.ForkCheckpointID, "a refused change leaves the link read-only")

		updated, err := client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{Refresh: true, ForkCheckpointID: &newer.Id})
		require.NoError(t, err, "updating and allowing in one change is accepted")
		require.True(t, updated.AllowFork)
		require.False(t, updated.OutOfDate)
		require.Len(t, sharedTaskIDs(t, client, []byte("token")), 2)
	})

	for _, scenario := range []struct {
		name       string
		checkpoint func(*testing.T, *Client, *apiv1.Session) string
	}{
		{"another owner's checkpoint", func(t *testing.T, client *Client, _ *apiv1.Session) string {
			_, checkpoint := shareCheckpointFixture(t, client, "bob", testVolumesFidelity)
			return checkpoint.Id
		}},
		{"a checkpoint of another of their sessions", func(t *testing.T, client *Client, _ *apiv1.Session) string {
			_, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
			return checkpoint.Id
		}},
		{"a checkpoint that is not a volume snapshot", func(t *testing.T, client *Client, _ *apiv1.Session) string {
			_, checkpoint := shareCheckpointFixture(t, client, "alice", "SNAPSHOT_FIDELITY_ROOTFS")
			return checkpoint.Id
		}},
		{"a deleted checkpoint of the session", func(t *testing.T, client *Client, _ *apiv1.Session) string {
			_, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
			_, _, err := client.BeginDeleteSessionCheckpoint(t.Context(), checkpoint.Id, "alice")
			require.NoError(t, err)
			return checkpoint.Id
		}},
		{"a snapshot of their own that was not saved for a share", func(t *testing.T, client *Client, _ *apiv1.Session) string {
			_, checkpoint := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)
			return checkpoint.Id
		}},
		{"a checkpoint that does not exist", func(*testing.T, *Client, *apiv1.Session) string { return uuid.NewString() }},
	} {
		t.Run("Given a session, when its owner shares it to fork from "+scenario.name+", assert that no share is created", func(t *testing.T) {
			client, ctx := checkpointShareClient(t), t.Context()
			session, _ := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)

			_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id},
				"token", []byte("token"), "alice", scenario.checkpoint(t, client, session))

			require.ErrorIs(t, err, ErrFailedPrecondition)
			_, err = client.GetSessionShareByTokenHash(ctx, []byte("token"))
			require.ErrorIs(t, err, ErrNotFound)
		})
	}

	t.Run("Given a ready volume checkpoint, when someone who does not own its session shares that session with it, assert that the session is reported not found", func(t *testing.T) {
		client, ctx := checkpointShareClient(t), t.Context()
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)

		_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id},
			"token", []byte("token"), "mallory", checkpoint.Id)

		// Not the checkpoint error: that would tell mallory the session exists.
		require.ErrorIs(t, err, ErrNotFound)
		require.NotErrorIs(t, err, ErrFailedPrecondition)
		_, err = client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestForkSessionFromShare(t *testing.T) {
	type fixture struct {
		client     *Client
		session    *apiv1.Session
		checkpoint *apiv1.Checkpoint
		share      *apiv1.SessionShare
	}
	given := func(t *testing.T) fixture {
		t.Helper()
		client := checkpointShareClient(t)
		session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
		share, err := client.CreateSessionShare(t.Context(), &apiv1.SessionShare{
			Id: uuid.NewString(), SessionId: session.Id, ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
		}, "token", []byte("token"), "alice", checkpoint.Id)
		require.NoError(t, err)
		return fixture{client, session, checkpoint, share}
	}

	t.Run("Given a share that allows forking, when a reader forks through it, assert that the reader owns a fork of the owner's checkpoint", func(t *testing.T) {
		f, ctx := given(t), t.Context()

		fork, created, err := f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, f.share.Id, "bob", "bob-request", uuid.NewString())

		require.NoError(t, err)
		require.True(t, created)
		require.Equal(t, "bob", fork.Creator)
		_, err = f.client.GetSession(ctx, fork.Id, "alice")
		require.ErrorIs(t, err, ErrNotFound, "the checkpoint's owner does not own the reader's fork")
		snapshot, err := f.client.GetSessionForkSnapshot(ctx, fork.Id)
		require.NoError(t, err, "the fork starts from a checkpoint its creator does not own")
		require.Equal(t, "s3://tags/checkpoint", snapshot.URI)
		reserved, checkpointID, err := f.client.GetSessionForkRequest(ctx, "bob", "bob-request")
		require.NoError(t, err)
		require.Equal(t, fork.Id, reserved.Id)
		require.Equal(t, f.checkpoint.Id, checkpointID)
		_, _, err = f.client.GetSessionForkRequest(ctx, "alice", "bob-request")
		require.ErrorIs(t, err, ErrNotFound, "a request belongs to the caller who made it")
		_, _, err = f.client.ForkSession(ctx, f.checkpoint.Id, "bob", "tokenless-request", uuid.NewString())
		require.ErrorIs(t, err, ErrNotFound, "without the share a reader cannot fork the owner's checkpoint")
	})

	t.Run("Given a reader's fork made through a share, when the share is revoked, assert that the fork's request still resolves and no new fork is made", func(t *testing.T) {
		f, ctx := given(t), t.Context()
		fork, _, err := f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, f.share.Id, "bob", "bob-request", uuid.NewString())
		require.NoError(t, err)

		require.NoError(t, f.client.DeleteSessionShare(ctx, f.share.Id, "alice"))

		retried, created, err := f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, f.share.Id, "bob", "bob-request", uuid.NewString())
		require.NoError(t, err)
		require.False(t, created)
		require.Equal(t, fork.Id, retried.Id)
		_, _, err = f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, f.share.Id, "bob", "new-request", uuid.NewString())
		require.ErrorIs(t, err, ErrNotFound, "stopping a share discards the state it forked from")
		_, _, err = f.client.GetSessionForkRequest(ctx, "bob", "new-request")
		require.ErrorIs(t, err, ErrNotFound, "a refused fork reserves nothing")
	})

	t.Run("Given an expired share, when a reader forks through it, assert that the fork is refused", func(t *testing.T) {
		f, ctx := given(t), t.Context()
		require.NoError(t, execSQL(ctx, f.client.db, `UPDATE session_share SET expires_at = now() - interval '1 second' WHERE id = $1`, f.share.Id))

		_, _, err := f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, f.share.Id, "bob", "bob-request", uuid.NewString())

		require.ErrorIs(t, err, ErrShareRevoked)
	})

	t.Run("Given a share that forks from one checkpoint, when a reader forks another of the owner's checkpoints through it, assert that the fork is refused", func(t *testing.T) {
		f, ctx := given(t), t.Context()
		_, other := shareCheckpointFixture(t, f.client, "alice", testVolumesFidelity)

		_, _, err := f.client.ForkSessionFromShare(ctx, other.Id, f.share.Id, "bob", "bob-request", uuid.NewString())

		require.ErrorIs(t, err, ErrShareRevoked)
	})

	t.Run("Given a read-only share, when a reader forks through it, assert that the fork is refused", func(t *testing.T) {
		f, ctx := given(t), t.Context()
		readOnly, err := f.client.UpdateSessionShare(ctx, f.share.Id, "alice", SessionShareChange{ForkCheckpointID: new("")})
		require.NoError(t, err)

		_, _, err = f.client.ForkSessionFromShare(ctx, f.checkpoint.Id, readOnly.Id, "bob", "bob-request", uuid.NewString())

		require.ErrorIs(t, err, ErrNotFound, "forbidding forks discards the state they started from")
	})
}

func TestListAbandonedShareCheckpoints(t *testing.T) {
	client, ctx := checkpointShareClient(t), t.Context()
	// One whose save for a share never ended, one saved for a share, and one
	// the owner is still saving and can retry.
	_, interrupted := reservedCheckpointFixture(t, client, "alice", testVolumesFidelity, client.ReserveShareCheckpoint)
	shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
	reservedCheckpointFixture(t, client, "alice", testVolumesFidelity, client.ReserveSessionCheckpoint)

	t.Run("Given a checkpoint being saved for a share, when abandoned ones are listed within the grace period, assert that it is left to finish", func(t *testing.T) {
		abandoned, err := client.ListAbandonedShareCheckpoints(ctx, time.Hour, 10)
		require.NoError(t, err)
		require.Empty(t, abandoned)
	})

	t.Run("Given a share's checkpoint still being saved after the grace period, when abandoned ones are listed, assert that only it is returned", func(t *testing.T) {
		abandoned, err := client.ListAbandonedShareCheckpoints(ctx, 0, 10)
		require.NoError(t, err)
		require.Equal(t, []AbandonedShareCheckpoint{{ID: interrupted.Id, Atespace: "team-a"}}, abandoned)
	})

	t.Run("Given an abandoned checkpoint, when it is recorded as failed, assert that it is no longer listed and is discarded with the unshared", func(t *testing.T) {
		_, err := client.FinalizeSessionCheckpoint(ctx, interrupted.Id, "", "", "interrupted")
		require.NoError(t, err)

		abandoned, err := client.ListAbandonedShareCheckpoints(ctx, 0, 10)
		require.NoError(t, err)
		require.Empty(t, abandoned)
		discarded, err := client.DiscardUnsharedCheckpoints(ctx, 0, 10)
		require.NoError(t, err)
		require.Equal(t, 2, discarded, "the failed one and the one no share names")
	})
}

func TestSessionShareForkCheckpointFollowsTheShare(t *testing.T) {
	client, ctx := checkpointShareClient(t), t.Context()
	session, checkpoint := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
	share, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", checkpoint.Id)
	require.NoError(t, err)

	t.Run("Given a share that allows forking, when its fork checkpoint is read, assert that it is the one saved for the share", func(t *testing.T) {
		current, err := client.SessionShareForkCheckpoint(ctx, share.Id)
		require.NoError(t, err)
		require.Equal(t, checkpoint.Id, current)
	})

	t.Run("Given a share whose owner forbids forking, when its fork checkpoint is read, assert that there is none", func(t *testing.T) {
		none := ""
		_, err := client.UpdateSessionShare(ctx, share.Id, "alice", SessionShareChange{ForkCheckpointID: &none})
		require.NoError(t, err)

		current, err := client.SessionShareForkCheckpoint(ctx, share.Id)
		require.NoError(t, err)
		require.Empty(t, current)
	})

	t.Run("Given a share its owner stopped, when its fork checkpoint is read, assert that the share is not found", func(t *testing.T) {
		require.NoError(t, client.DeleteSessionShare(ctx, share.Id, "alice"))

		_, err := client.SessionShareForkCheckpoint(ctx, share.Id)
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestDiscardUnsharedCheckpoints(t *testing.T) {
	client, ctx := checkpointShareClient(t), t.Context()
	// One saved for a share that was never stored, one a share names, and one
	// the owner saved for themselves.
	_, stray := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
	session, shared := shareCheckpointFixture(t, client, "alice", testVolumesFidelity)
	_, err := client.CreateSessionShare(ctx, &apiv1.SessionShare{Id: uuid.NewString(), SessionId: session.Id}, "token", []byte("token"), "alice", shared.Id)
	require.NoError(t, err)
	_, own := readyCheckpointFixture(t, client, "alice", testVolumesFidelity)
	deleting := func() []string {
		removable, err := client.ListDeletingSessionCheckpoints(ctx, "", 10)
		require.NoError(t, err)
		ids := make([]string, 0, len(removable))
		for _, checkpoint := range removable {
			ids = append(ids, checkpoint.ID)
		}
		return ids
	}

	t.Run("Given a checkpoint just saved for a share, when unshared checkpoints are discarded, assert that it is kept while its share may still be stored", func(t *testing.T) {
		discarded, err := client.DiscardUnsharedCheckpoints(ctx, time.Hour, 10)
		require.NoError(t, err)
		require.Zero(t, discarded)
		require.Empty(t, deleting())
	})

	t.Run("Given a checkpoint no share came to name, when unshared checkpoints are discarded after the grace period, assert that only it is left for cleanup", func(t *testing.T) {
		discarded, err := client.DiscardUnsharedCheckpoints(ctx, 0, 10)
		require.NoError(t, err)
		require.Equal(t, 1, discarded)
		require.Equal(t, []string{stray.Id}, deleting())
		_, err = client.GetSessionCheckpoint(ctx, own.Id, "alice")
		require.NoError(t, err, "the owner's own snapshot is not a share's")
		resolved, err := client.GetSessionShareByTokenHash(ctx, []byte("token"))
		require.NoError(t, err)
		require.Equal(t, shared.Id, resolved.ForkCheckpointID)
	})
}
