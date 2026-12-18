package database

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

// summaryFixture is a ready session whose first turn waits for input, settled
// through a client with summaries on.
func summaryFixture(t *testing.T) (*Client, *apiv1.Session) {
	t.Helper()
	client := NewClient(setupTestDB(t), "public", WithSessionSummaries())
	sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
	session, _ := waitingTaskFixture(t, client)
	return client, session
}

// completeTurn adds and settles one more completed turn with a user and agent message.
func completeTurn(t *testing.T, client *Client, session *apiv1.Session) {
	t.Helper()
	task := newSessionTask(uuid.NewString(), uuid.NewString())
	task.ContextID = session.ContextId
	_, err := client.CreateRuntimeTask(t.Context(), session.Id, taskMutationHash(string(task.ID)), task, "")
	require.NoError(t, err)
	task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Done."))}
	require.NoError(t, saveRuntimeTask(t, client, session.Id, task, task,
		&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/" + string(task.ID), Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
}

func claimSummary(t *testing.T, client *Client) *SessionSummaryJob {
	t.Helper()
	job, err := client.ClaimDueSessionSummary(t.Context(), time.Minute)
	require.NoError(t, err)
	return job
}

func expireSummaryLease(t *testing.T, client *Client, job *SessionSummaryJob) {
	t.Helper()
	require.NoError(t, execSQL(t.Context(), client.db, `
		UPDATE session_summary_work SET lease_until = clock_timestamp() - interval '1 second'
		WHERE session_id = $1 AND kind = $2
	`, job.SessionID, string(job.Kind)))
}

func TestSessionTitleQueuedWhenFirstTurnSettles(t *testing.T) {
	t.Run("Given summaries on, when an unnamed session's first turn settles, assert that one title job is claimable", func(t *testing.T) {
		client, session := summaryFixture(t)
		job := claimSummary(t, client)
		require.NotNil(t, job)
		require.Equal(t, session.Id, job.SessionID)
		require.Equal(t, SessionSummaryTitle, job.Kind)
		require.Nil(t, claimSummary(t, client))
	})

	t.Run("Given summaries off, when the first turn settles, assert that nothing is queued", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		sessionFixture(t, client, t.Context(), "team-a", "revision", "assistant", "kagent")
		waitingTaskFixture(t, client)
		require.Nil(t, claimSummary(t, client))
		pending, err := client.HasPendingSessionSummary(t.Context())
		require.NoError(t, err)
		require.False(t, pending)
	})

	t.Run("Given summaries on and a named session, when its first turn settles, assert that no title is queued", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public", WithSessionSummaries())
		ctx := t.Context()
		sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
		session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", "Chosen by a person"), uuid.NewString())
		require.NoError(t, err)
		session, err = markSessionReady(ctx, client, session.Id, "agent.example")
		require.NoError(t, err)
		completeTurn(t, client, session)
		require.Nil(t, claimSummary(t, client))
	})
}

func TestFinishSessionTitleOnlyNamesAnUnnamedSession(t *testing.T) {
	t.Run("Given a claimed title, when it finishes, assert that the name is stored and the job cleared", func(t *testing.T) {
		client, session := summaryFixture(t)
		job := claimSummary(t, client)
		require.NoError(t, client.FinishSessionSummary(t.Context(), *job, "Pick a database"))
		read, err := client.GetSession(t.Context(), session.Id, "alice")
		require.NoError(t, err)
		require.Equal(t, "Pick a database", read.GetName())
		pending, err := client.HasPendingSessionSummary(t.Context())
		require.NoError(t, err)
		require.False(t, pending)
	})

	t.Run("Given a session renamed while its title ran, when the title finishes, assert that the person's name stays", func(t *testing.T) {
		client, session := summaryFixture(t)
		job := claimSummary(t, client)
		_, err := client.UpdateSessionName(t.Context(), session.Id, "alice", "Renamed by a person")
		require.NoError(t, err)
		require.NoError(t, client.FinishSessionSummary(t.Context(), *job, "Pick a database"))
		read, err := client.GetSession(t.Context(), session.Id, "alice")
		require.NoError(t, err)
		require.Equal(t, "Renamed by a person", read.GetName())
	})
}

func TestSessionSummaryClaimsAreFenced(t *testing.T) {
	t.Run("Given a claimed job, when another worker claims before the lease expires, assert that it gets nothing", func(t *testing.T) {
		client, _ := summaryFixture(t)
		require.NotNil(t, claimSummary(t, client))
		require.Nil(t, claimSummary(t, NewClient(sharedDB, "public")))
	})

	t.Run("Given an expired lease, when another worker claims, assert that it takes the job with a new token and a second attempt", func(t *testing.T) {
		client, _ := summaryFixture(t)
		first := claimSummary(t, client)
		expireSummaryLease(t, client, first)
		second := claimSummary(t, client)
		require.NotNil(t, second)
		require.NotEqual(t, first.ClaimToken, second.ClaimToken)
		var attempts int
		require.NoError(t, sharedDB.QueryRow(t.Context(), `SELECT attempt_count FROM session_summary_work WHERE session_id = $1`, second.SessionID).Scan(&attempts))
		require.Equal(t, 2, attempts)
	})

	t.Run("Given a superseded claim, when it finishes, assert that it is rejected and stores nothing", func(t *testing.T) {
		client, session := summaryFixture(t)
		stale := claimSummary(t, client)
		expireSummaryLease(t, client, stale)
		current := claimSummary(t, client)
		require.ErrorIs(t, client.FinishSessionSummary(t.Context(), *stale, "Stale title"), ErrConflict)
		read, err := client.GetSession(t.Context(), session.Id, "alice")
		require.NoError(t, err)
		require.Empty(t, read.GetName())
		retired, err := client.RetrySessionSummary(t.Context(), *stale)
		require.NoError(t, err)
		require.False(t, retired)
		require.NoError(t, client.FinishSessionSummary(t.Context(), *current, "Current title"))
		read, err = client.GetSession(t.Context(), session.Id, "alice")
		require.NoError(t, err)
		require.Equal(t, "Current title", read.GetName())
	})

	t.Run("Given a deleted session, when a worker claims, assert that its work is dropped", func(t *testing.T) {
		client, session := summaryFixture(t)
		require.NoError(t, deleteSession(t.Context(), client, session.Id))
		require.Nil(t, claimSummary(t, client))
		var rows int
		require.NoError(t, sharedDB.QueryRow(t.Context(), `SELECT COUNT(*) FROM session_summary_work`).Scan(&rows))
		require.Zero(t, rows)
	})
}

func TestSessionSummaryRetryBacksOffAndRetires(t *testing.T) {
	t.Run("Given a job that keeps failing, when it is retried, assert that it backs off and retires after 10 attempts", func(t *testing.T) {
		client, _ := summaryFixture(t)
		ctx := t.Context()
		wantDelays := []float64{5, 10, 20, 40, 80, 160, 300, 300, 300}
		for attempt := 1; attempt <= 10; attempt++ {
			job := claimSummary(t, client)
			require.NotNil(t, job, "attempt %d", attempt)
			require.Equal(t, attempt, job.Attempt)
			retired, err := client.RetrySessionSummary(ctx, *job)
			require.NoError(t, err)
			require.Equal(t, attempt == 10, retired, "attempt %d", attempt)
			if attempt == 10 {
				break
			}
			var delay float64
			require.NoError(t, sharedDB.QueryRow(ctx, `
				SELECT EXTRACT(EPOCH FROM (next_attempt_at - clock_timestamp()))::double precision
				FROM session_summary_work WHERE session_id = $1
			`, job.SessionID).Scan(&delay))
			require.InDelta(t, wantDelays[attempt-1], delay, 1)
			require.Nil(t, claimSummary(t, client), "a job waiting out its backoff is not due")
			require.NoError(t, execSQL(ctx, client.db, `
				UPDATE session_summary_work SET next_attempt_at = clock_timestamp() - interval '1 second'
			`))
		}
		pending, err := client.HasPendingSessionSummary(ctx)
		require.NoError(t, err)
		require.False(t, pending)
	})

	t.Run("Given an interrupted attempt, when it is released, assert that the attempt is refunded and due again", func(t *testing.T) {
		client, _ := summaryFixture(t)
		job := claimSummary(t, client)
		require.NoError(t, client.ReleaseSessionSummary(t.Context(), *job))
		require.NoError(t, client.ReleaseSessionSummary(t.Context(), *job), "a repeated release refunds nothing")
		var attempts int
		require.NoError(t, sharedDB.QueryRow(t.Context(), `SELECT attempt_count FROM session_summary_work WHERE session_id = $1`, job.SessionID).Scan(&attempts))
		require.Zero(t, attempts)
		require.NotNil(t, claimSummary(t, client))
	})
}

func TestRequestSessionRecap(t *testing.T) {
	ctx := t.Context()
	// Clears the title job so only recap work remains.
	titled := func(t *testing.T) (*Client, *apiv1.Session) {
		client, session := summaryFixture(t)
		require.NoError(t, client.FinishSessionSummary(ctx, *claimSummary(t, client), "Pick a database"))
		return client, session
	}

	t.Run("Given a session with one turn, when a recap is requested, assert that nothing is queued", func(t *testing.T) {
		client, session := titled(t)
		pending, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.False(t, pending)
		require.Nil(t, claimSummary(t, client))
	})

	t.Run("Given a second turn and no recap, when a recap is requested twice, assert that one job is pending", func(t *testing.T) {
		client, session := titled(t)
		completeTurn(t, client, session)
		for range 2 {
			pending, err := client.RequestSessionRecap(ctx, session.Id)
			require.NoError(t, err)
			require.True(t, pending)
		}
		job := claimSummary(t, client)
		require.Equal(t, SessionSummaryRecap, job.Kind)
		require.Nil(t, claimSummary(t, client))
	})

	t.Run("Given a finished recap, when a recap is requested, assert that it is current until a newer message arrives", func(t *testing.T) {
		client, session := titled(t)
		completeTurn(t, client, session)
		_, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		job := claimSummary(t, client)
		require.NoError(t, client.FinishSessionSummary(ctx, *job, "You picked Postgres."))
		read, err := client.GetSession(ctx, session.Id, "alice")
		require.NoError(t, err)
		require.Equal(t, "You picked Postgres.", read.GetRecap().GetText())
		require.Equal(t, job.ClaimedAt.UnixMicro(), read.GetRecap().GetGeneratedAt().AsTime().UnixMicro())

		pending, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.False(t, pending)
		completeTurn(t, client, session)
		pending, err = client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.True(t, pending)
		// A stale recap stays readable while its replacement is queued.
		read, err = client.GetSession(ctx, session.Id, "alice")
		require.NoError(t, err)
		require.Equal(t, "You picked Postgres.", read.GetRecap().GetText())
		require.False(t, read.GetRecapPending())
	})

	// startTurn opens a working turn; chunk streams one artifact into it.
	startTurn := func(t *testing.T, client *Client, session *apiv1.Session) *a2a.Task {
		task := newSessionTask(uuid.NewString(), uuid.NewString())
		task.ContextID = session.ContextId
		_, err := client.CreateRuntimeTask(ctx, session.Id, taskMutationHash(string(task.ID)), task, "")
		require.NoError(t, err)
		return task
	}
	chunk := func(t *testing.T, client *Client, session *apiv1.Session, task *a2a.Task) {
		artifact := &a2a.Artifact{ID: a2a.ArtifactID(uuid.NewString()), Parts: a2a.ContentParts{a2a.NewTextPart("Still thinking.")}}
		task.Artifacts = append(task.Artifacts, artifact)
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task,
			&a2a.TaskArtifactUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Artifact: artifact}, nil))
	}
	requireNoRecapWork := func(t *testing.T, client *Client, session *apiv1.Session) {
		pending, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.False(t, pending, "an unsettled turn must not queue a recap")
		require.Nil(t, claimSummary(t, client))
	}

	t.Run("Given one settled turn and a second turn streaming, when a recap is requested, assert that nothing is queued", func(t *testing.T) {
		client, session := titled(t)
		task := startTurn(t, client, session)
		chunk(t, client, session, task)
		requireNoRecapWork(t, client, session)
	})

	t.Run("Given a current recap and a turn streaming, when a recap is requested between chunks, assert that nothing is queued until the turn settles", func(t *testing.T) {
		client, session := titled(t)
		completeTurn(t, client, session)
		_, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.NoError(t, client.FinishSessionSummary(ctx, *claimSummary(t, client), "You picked Postgres."))

		task := startTurn(t, client, session)
		chunk(t, client, session, task)
		requireNoRecapWork(t, client, session)
		chunk(t, client, session, task)
		requireNoRecapWork(t, client, session)

		task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Done."))}
		require.NoError(t, saveRuntimeTask(t, client, session.Id, task,
			&a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Status: task.Status},
			&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/" + string(task.ID), Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
		pending, err := client.RequestSessionRecap(ctx, session.Id)
		require.NoError(t, err)
		require.True(t, pending)
		require.Equal(t, SessionSummaryRecap, claimSummary(t, client).Kind)
		require.Nil(t, claimSummary(t, client))
	})

	t.Run("Given a missing session, when a recap is requested, assert that it is not found", func(t *testing.T) {
		client, _ := titled(t)
		_, err := client.RequestSessionRecap(ctx, uuid.NewString())
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestListSessionMessagesReadsEveryReplyShape(t *testing.T) {
	t.Run("Given replies stored as an agent message, a final status message and chunked artifacts, when messages are listed, assert each user and agent text in order", func(t *testing.T) {
		client := NewClient(setupTestDB(t), "public")
		ctx := t.Context()
		sessionFixture(t, client, ctx, "team-a", "revision", "assistant", "kagent")
		session, _, err := client.CreateSession(ctx, newSessionRequest(uuid.NewString(), "assistant", "kagent", ""), uuid.NewString())
		require.NoError(t, err)
		session, err = markSessionReady(ctx, client, session.Id, "agent.example")
		require.NoError(t, err)
		start := func(question string) *a2a.Task {
			task := newSessionTask(uuid.NewString(), uuid.NewString())
			task.ContextID = session.ContextId
			task.History[0].Parts = a2a.ContentParts{a2a.NewTextPart(question)}
			_, err := client.CreateRuntimeTask(ctx, session.Id, taskMutationHash(string(task.ID)), task, "")
			require.NoError(t, err)
			return task
		}
		save := func(task *a2a.Task, event a2a.Event) {
			require.NoError(t, saveRuntimeTask(t, client, session.Id, task, event, nil))
		}
		complete := func(task *a2a.Task, reply *a2a.Message) {
			now := time.Now()
			task.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: reply, Timestamp: &now}
			require.NoError(t, saveRuntimeTask(t, client, session.Id, task,
				&a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Status: task.Status},
				&SessionTaskSnapshot{Atespace: "team-a", URI: "s3://snapshots/" + string(task.ID), Fidelity: "SNAPSHOT_FIDELITY_VOLUMES"}))
		}

		// An agent Message event, archived in the history.
		pod := start("What is a pod?")
		reply := &a2a.Message{ID: uuid.NewString(), Role: a2a.MessageRoleAgent, TaskID: pod.ID, ContextID: pod.ContextID,
			Parts: a2a.ContentParts{a2a.NewTextPart("The smallest deployable unit.")}}
		pod.History = append(pod.History, reply)
		save(pod, reply)
		complete(pod, nil)

		// A final status message.
		node := start("What is a node?")
		complete(node, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("A worker machine.")))

		// A streamed artifact: a thought and a first chunk, then an appended last chunk.
		etcd := start("What is etcd?")
		thought := a2a.NewTextPart("weighing the options")
		thought.Metadata = map[string]any{apia2a.ThoughtMetadataKey: true}
		first := &a2a.Artifact{ID: "reply", Parts: a2a.ContentParts{thought, a2a.NewTextPart("A key-value ")}}
		etcd.Artifacts = []*a2a.Artifact{{ID: "reply", Parts: slices.Clone(first.Parts)}}
		save(etcd, &a2a.TaskArtifactUpdateEvent{TaskID: etcd.ID, ContextID: etcd.ContextID, Artifact: first})
		last := &a2a.Artifact{ID: "reply", Parts: a2a.ContentParts{a2a.NewTextPart("store.")}}
		etcd.Artifacts[0].Parts = append(etcd.Artifacts[0].Parts, last.Parts...)
		save(etcd, &a2a.TaskArtifactUpdateEvent{TaskID: etcd.ID, ContextID: etcd.ContextID, Artifact: last, Append: true, LastChunk: true})
		complete(etcd, nil)

		messages, err := client.ListSessionMessages(ctx, session.Id, 200)
		require.NoError(t, err)
		var lines []string
		for _, message := range messages {
			var text strings.Builder
			for _, part := range message.Parts {
				if !apia2a.IsThought(part) {
					text.WriteString(part.Text())
				}
			}
			lines = append(lines, string(message.Role)+": "+text.String())
		}
		require.Equal(t, []string{
			"ROLE_USER: What is a pod?", "ROLE_AGENT: The smallest deployable unit.",
			"ROLE_USER: What is a node?", "ROLE_AGENT: A worker machine.",
			"ROLE_USER: What is etcd?", "ROLE_AGENT: A key-value store.",
		}, lines)
		require.True(t, apia2a.IsThought(messages[5].Parts[0]), "the thought stays marked so the transcript leaves it out")

		latest, err := client.ListSessionMessages(ctx, session.Id, 2)
		require.NoError(t, err)
		require.Equal(t, messages[4:], latest)
	})
}

func TestRecapStale(t *testing.T) {
	recapAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	before, after := recapAt.Add(-time.Minute), recapAt.Add(time.Minute)
	recap := &apiv1.SessionRecap{Text: "You picked Postgres.", GeneratedAt: timestamppb.New(recapAt)}
	for _, test := range []struct {
		name    string
		recap   *apiv1.SessionRecap
		settled int64
		newest  *time.Time
		want    bool
	}{
		{"one settled turn and no recap", nil, 1, &after, false},
		{"no settled turn and no recap", nil, 0, nil, false},
		{"two settled turns and no recap", nil, 2, &after, true},
		{"two settled turns and no settled time", nil, 2, nil, false},
		{"a recap newer than every settled turn", recap, 3, &before, false},
		{"a turn settled after the recap", recap, 3, &after, true},
		{"a turn settled at the recap time", recap, 3, &recapAt, false},
		{"one settled turn and a recap", recap, 1, &after, false},
	} {
		t.Run("Given "+test.name+", when staleness is decided, assert the expected answer", func(t *testing.T) {
			require.Equal(t, test.want, recapStale(test.recap, test.settled, test.newest))
		})
	}
}
