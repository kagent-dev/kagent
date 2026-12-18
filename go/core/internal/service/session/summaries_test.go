package session

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apia2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
)

// summaryTestStore hands out queued jobs and records every outcome.
type summaryTestStore struct {
	mu        sync.Mutex
	jobs      []database.SessionSummaryJob
	messages  []*a2a.Message
	finishErr error
	retire    bool
	scans     int
	finished  map[string]string
	retried   []database.SessionSummaryJob
	released  []database.SessionSummaryJob
}

var _ summaryStore = (*summaryTestStore)(nil)

func (s *summaryTestStore) ClaimDueSessionSummary(context.Context, time.Duration) (*database.SessionSummaryJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scans++
	if len(s.jobs) == 0 {
		return nil, nil
	}
	job := s.jobs[0]
	s.jobs = s.jobs[1:]
	return &job, nil
}

func (s *summaryTestStore) ListSessionMessages(context.Context, string, int) ([]*a2a.Message, error) {
	return s.messages, nil
}

func (s *summaryTestStore) FinishSessionSummary(_ context.Context, job database.SessionSummaryJob, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finishErr != nil {
		return s.finishErr
	}
	if s.finished == nil {
		s.finished = map[string]string{}
	}
	s.finished[string(job.Kind)] = text
	return nil
}

func (s *summaryTestStore) RetrySessionSummary(_ context.Context, job database.SessionSummaryJob) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retried = append(s.retried, job)
	return s.retire, nil
}

func (s *summaryTestStore) ReleaseSessionSummary(_ context.Context, job database.SessionSummaryJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, job)
	return nil
}

func (s *summaryTestStore) HasPendingSessionSummary(context.Context) (bool, error) { return false, nil }

func (s *summaryTestStore) scanCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scans
}

// fakeSummaryModel replies with reply, or blocks until its context ends when block is set.
type fakeSummaryModel struct {
	reply   string
	err     error
	block   bool
	prompts []string
}

func (m *fakeSummaryModel) Generate(ctx context.Context, prompt string) (string, error) {
	m.prompts = append(m.prompts, prompt)
	if m.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return m.reply, m.err
}

func summaryJob(kind database.SessionSummaryKind) database.SessionSummaryJob {
	return database.SessionSummaryJob{SessionID: "11111111-1111-4111-8111-111111111111", Kind: kind, ClaimToken: uuid.New()}
}

func summaryMessages() []*a2a.Message {
	thought := a2a.NewTextPart("let me think")
	thought.Metadata = map[string]any{apia2a.ThoughtMetadataKey: true}
	return []*a2a.Message{
		a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("my login page is broken")),
		a2a.NewMessage(a2a.MessageRoleAgent, thought, a2a.NewTextPart("Clear the cookie.")),
	}
}

func TestSummaryWorkerProcess(t *testing.T) {
	t.Run("Given a title job, when the model replies, assert that the cleaned title is stored from a transcript without thoughts", func(t *testing.T) {
		store := &summaryTestStore{messages: summaryMessages()}
		model := &fakeSummaryModel{reply: "\"Fix the login bug.\"\nThis title covers..."}
		require.NoError(t, NewSummaryWorker(store, model, nil, noop.NewMeterProvider()).process(t.Context(), summaryJob(database.SessionSummaryTitle)))
		require.Equal(t, map[string]string{"title": "Fix the login bug"}, store.finished)
		require.Equal(t, []string{titlePrompt + "User: my login page is broken\nAgent: Clear the cookie."}, model.prompts)
	})

	t.Run("Given a recap job, when the model replies past the limit, assert that the stored recap is cut to 2000 characters", func(t *testing.T) {
		store := &summaryTestStore{messages: summaryMessages()}
		model := &fakeSummaryModel{reply: strings.Repeat("é", 2050)}
		require.NoError(t, NewSummaryWorker(store, model, nil, noop.NewMeterProvider()).process(t.Context(), summaryJob(database.SessionSummaryRecap)))
		require.Equal(t, map[string]string{"recap": strings.Repeat("é", 2000)}, store.finished)
		require.True(t, strings.HasPrefix(model.prompts[0], recapPrompt))
	})

	for _, test := range []struct {
		name  string
		model *fakeSummaryModel
	}{
		{"a model error", &fakeSummaryModel{err: errors.New("model unavailable")}},
		{"an empty reply", &fakeSummaryModel{reply: " \n "}},
	} {
		t.Run("Given "+test.name+", when the job runs, assert that it is retried and nothing is stored", func(t *testing.T) {
			store := &summaryTestStore{messages: summaryMessages()}
			job := summaryJob(database.SessionSummaryTitle)
			require.Error(t, NewSummaryWorker(store, test.model, nil, noop.NewMeterProvider()).process(t.Context(), job))
			require.Nil(t, store.finished)
			require.Equal(t, []database.SessionSummaryJob{job}, store.retried)
		})
	}

	t.Run("Given a failing final attempt, when the store retires the job, assert that one warning names the session, kind and attempts", func(t *testing.T) {
		ctx, _, _, logs := captureWorkTelemetry(t)
		store := &summaryTestStore{messages: summaryMessages(), retire: true}
		job := summaryJob(database.SessionSummaryTitle)
		job.Attempt = 10
		require.Error(t, NewSummaryWorker(store, &fakeSummaryModel{err: errors.New("model unavailable")}, nil, noop.NewMeterProvider()).process(ctx, job))
		require.Equal(t, 1, strings.Count(logs.String(), "session summary job retired"))
		require.Contains(t, logs.String(), `"level":"WARN"`)
		require.Contains(t, logs.String(), `"session_id":"`+job.SessionID+`","kind":"title","attempts":10`)
	})

	t.Run("Given a failing attempt with attempts left, when it is retried, assert that no retirement is logged", func(t *testing.T) {
		ctx, _, _, logs := captureWorkTelemetry(t)
		store := &summaryTestStore{messages: summaryMessages()}
		require.Error(t, NewSummaryWorker(store, &fakeSummaryModel{err: errors.New("model unavailable")}, nil, noop.NewMeterProvider()).process(ctx, summaryJob(database.SessionSummaryTitle)))
		require.NotContains(t, logs.String(), "retired")
	})

	t.Run("Given a session without text, when the job runs, assert that the model is not called and the job is retried", func(t *testing.T) {
		store := &summaryTestStore{}
		model := &fakeSummaryModel{reply: "Unused"}
		require.Error(t, NewSummaryWorker(store, model, nil, noop.NewMeterProvider()).process(t.Context(), summaryJob(database.SessionSummaryTitle)))
		require.Empty(t, model.prompts)
		require.Len(t, store.retried, 1)
	})

	t.Run("Given a superseded claim, when its result is stored, assert that it is neither an error nor retried", func(t *testing.T) {
		store := &summaryTestStore{messages: summaryMessages(), finishErr: database.ErrConflict}
		require.NoError(t, NewSummaryWorker(store, &fakeSummaryModel{reply: "Fix the login bug"}, nil, noop.NewMeterProvider()).process(t.Context(), summaryJob(database.SessionSummaryTitle)))
		require.Empty(t, store.retried)
	})

	t.Run("Given shutdown during the model call, when the job ends, assert that the claim is released, not retried", func(t *testing.T) {
		store := &summaryTestStore{messages: summaryMessages()}
		job := summaryJob(database.SessionSummaryRecap)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			model := &fakeSummaryModel{block: true}
			go func() { done <- NewSummaryWorker(store, model, nil, noop.NewMeterProvider()).process(ctx, job) }()
			synctest.Wait()
			cancel()
			require.ErrorIs(t, <-done, context.Canceled)
		})
		require.Equal(t, []database.SessionSummaryJob{job}, store.released)
		require.Empty(t, store.retried)
	})
}

func TestSummaryWorkerWakeAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &summaryTestStore{messages: summaryMessages()}
		wake := make(chan struct{}, 1)
		worker := NewSummaryWorker(store, &fakeSummaryModel{reply: "Fix the login bug"}, wake, noop.NewMeterProvider())
		require.False(t, worker.NeedLeaderElection())
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- worker.Start(ctx) }()
		synctest.Wait()
		require.Equal(t, 1, store.scanCount(), "scan at startup")

		store.mu.Lock()
		store.jobs = []database.SessionSummaryJob{summaryJob(database.SessionSummaryTitle)}
		store.mu.Unlock()
		wake <- struct{}{}
		synctest.Wait()
		require.Equal(t, 3, store.scanCount(), "a hint claims the job, then finds none left")
		require.Equal(t, map[string]string{"title": "Fix the login bug"}, store.finished)

		time.Sleep(summaryRecoveryInterval)
		synctest.Wait()
		require.Equal(t, 4, store.scanCount(), "recover work even without a hint")
		cancel()
		require.NoError(t, <-done)
	})
}

func TestSummaryWorkClaimsAreCountedByTrigger(t *testing.T) {
	ctx, provider, reader, logs := captureWorkTelemetry(t)
	store := &summaryTestStore{messages: summaryMessages(), jobs: []database.SessionSummaryJob{
		summaryJob(database.SessionSummaryTitle), summaryJob(database.SessionSummaryRecap),
	}}
	worker := NewSummaryWorker(store, &fakeSummaryModel{reply: "Fix the login bug"}, nil, provider)
	counter, err := newWorkClaimCounter(ctx, provider, "kagent.session.summary.claimed", "{attempt}", "Number of session title and recap attempts claimed.")
	require.NoError(t, err)
	require.NoError(t, worker.drain(ctx, counter, workRecovery))
	require.Equal(t, map[string]int64{"signal": 0, "recovery": 1, "startup": 0, "retry": 0, "backlog": 1},
		workClaimValues(t, reader, "kagent.session.summary.claimed"))
	require.Contains(t, logs.String(), `"operation":"session_summary"`)
}

func TestCleanTitle(t *testing.T) {
	for _, test := range []struct{ name, raw, want string }{
		{"surrounding quotes", `"Fix the login bug"`, "Fix the login bug"},
		{"trailing punctuation", "Fix the login bug.", "Fix the login bug"},
		{"padding and blank lines", "\n  Fix  the login bug  \n", "Fix the login bug"},
		{"only the first line", "Fix the login bug\nThis title covers...", "Fix the login bug"},
		{"a control character", "Fix the\tlogin\u0007bug", "Fix the login bug"},
		{"more than eight words", "one two three four five six seven eight nine ten", "one two three four five six seven eight"},
		{"empty output", " \n ", ""},
	} {
		t.Run("Given model output with "+test.name+", when it is cleaned, assert a plain title", func(t *testing.T) {
			require.Equal(t, test.want, cleanTitle(test.raw))
		})
	}
}

func TestBuildTranscriptKeepsTheLatestText(t *testing.T) {
	messages := []*a2a.Message{
		a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(strings.Repeat("old ", 100))),
		a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("the latest answer")),
	}
	require.Equal(t, " old\nAgent: the latest answer", buildTranscript(messages, 29))
}

func TestSummaryPromptHoldsEveryReplyShape(t *testing.T) {
	t.Run("Given replies as an agent message, a status message and chunked artifacts, when a recap runs, assert that the model sees each user and agent text once", func(t *testing.T) {
		thought := a2a.NewTextPart("weighing the options")
		thought.Metadata = map[string]any{apia2a.ThoughtMetadataKey: true}
		turn := func(task string, messages ...*a2a.Message) []*a2a.Message {
			for _, message := range messages {
				message.TaskID = a2a.TaskID(task)
			}
			return messages
		}
		var messages []*a2a.Message
		messages = append(messages, turn("t1",
			a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("What is a pod?")),
			a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("The smallest deployable unit.")))...)
		messages = append(messages, turn("t2",
			a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("What is a node?")),
			a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("A worker machine.")),
			// The same reply again as the task's final artifact.
			a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("A worker machine.")))...)
		messages = append(messages, turn("t3",
			a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("What is etcd?")),
			a2a.NewMessage(a2a.MessageRoleAgent, thought, a2a.NewTextPart("A key-value "), a2a.NewTextPart("store."),
				a2a.NewDataPart(map[string]any{"name": "lookup"})))...)
		store := &summaryTestStore{messages: messages}
		model := &fakeSummaryModel{reply: "You asked about pods, nodes and etcd."}
		require.NoError(t, NewSummaryWorker(store, model, nil, noop.NewMeterProvider()).process(t.Context(), summaryJob(database.SessionSummaryRecap)))
		require.Equal(t, []string{recapPrompt + "User: What is a pod?\nAgent: The smallest deployable unit.\n" +
			"User: What is a node?\nAgent: A worker machine.\nUser: What is etcd?\nAgent: A key-value store."}, model.prompts)
	})
}

// openAIStub answers chat completions and responses with reply, or with an API
// error carrying reply when status is not 200, and records the last request.
func openAIStub(t *testing.T, status int, reply string) (*httptest.Server, *http.Request, *map[string]any) {
	t.Helper()
	var request http.Request
	body := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request = *r
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		text := string(must(json.Marshal(reply)))
		switch {
		case status != http.StatusOK:
			_, _ = w.Write([]byte(`{"error":{"message":` + text + `,"type":"invalid_request_error","param":null,"code":null}}`))
		case r.URL.Path == "/responses":
			_, _ = w.Write([]byte(`{"id":"r1","object":"response","status":"completed","model":"gpt-test","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"text":` + text + `}]}]}`))
		default:
			_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":` + text + `}}]}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, &request, &body
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestModelConfigSummaryModel(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	ref := types.NamespacedName{Namespace: "kagent", Name: "summaries"}
	modelConfig := func(baseURL string) *v1alpha3.ModelConfig {
		return &v1alpha3.ModelConfig{
			ObjectMeta: metav1.ObjectMeta{Namespace: "kagent", Name: "summaries"},
			Spec: v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOpenAI, Model: "gpt-test",
				APIKeySecret: "summary-key", APIKeySecretKey: "key", OpenAI: &v1alpha3.OpenAIConfig{BaseURL: baseURL}},
		}
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kagent", Name: "summary-key"}, Data: map[string][]byte{"key": []byte("sk-summary")}}

	for _, test := range []struct {
		name, format     string
		maxTokens        bool
		path, tokenField string
	}{
		{"the default API format", "", false, "/chat/completions", "max_completion_tokens"},
		{"chatCompletions", "chatCompletions", false, "/chat/completions", "max_completion_tokens"},
		{"chatCompletions with maxTokens", "chatCompletions", true, "/chat/completions", "max_tokens"},
		{"responses", "responses", false, "/responses", "max_output_tokens"},
	} {
		t.Run("Given an OpenAI ModelConfig using "+test.name+", when a prompt is sent, assert that the key, path and one token cap reach the provider", func(t *testing.T) {
			server, request, body := openAIStub(t, http.StatusOK, "Fix the login bug")
			config := modelConfig(server.URL)
			if test.format != "" {
				config.Spec.OpenAI.APIFormat = new(v1alpha3.OpenAIAPIFormat(test.format))
			}
			if test.maxTokens {
				config.Spec.OpenAI.MaxTokens = 100
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(config, secret).Build()
			reply, err := NewModelConfigSummaryModel(kube, ref).Generate(t.Context(), "Write a title.")
			require.NoError(t, err)
			require.Equal(t, "Fix the login bug", reply)
			require.Equal(t, test.path, request.URL.Path)
			require.Equal(t, "Bearer sk-summary", request.Header.Get("Authorization"))
			require.Equal(t, "gpt-test", (*body)["model"])
			require.Equal(t, float64(summaryMaxOutputTokens), (*body)[test.tokenField])
			for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
				if field != test.tokenField {
					require.NotContains(t, *body, field)
				}
			}
		})
	}

	t.Run("Given a provider that rejects the request, when a job runs, assert that the failure log carries the API's message", func(t *testing.T) {
		ctx, provider, _, logs := captureWorkTelemetry(t)
		server, _, _ := openAIStub(t, http.StatusBadRequest, "Unsupported parameter: 'max_tokens'.")
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(modelConfig(server.URL), secret).Build()
		store := &summaryTestStore{messages: summaryMessages(), jobs: []database.SessionSummaryJob{summaryJob(database.SessionSummaryTitle)}}
		counter, err := newWorkClaimCounter(ctx, provider, "kagent.session.summary.claimed", "{attempt}", "Number of session title and recap attempts claimed.")
		require.NoError(t, err)
		require.NoError(t, NewSummaryWorker(store, NewModelConfigSummaryModel(kube, ref), nil, provider).drain(ctx, counter, workSignal))
		require.Contains(t, logs.String(), `"msg":"session summary attempt failed"`)
		require.Contains(t, logs.String(), `400 Bad Request: Unsupported parameter: 'max_tokens'.`)
		require.Len(t, store.retried, 1)
	})

	t.Run("Given an unchanged ModelConfig, when two prompts are sent, assert that the client is built once", func(t *testing.T) {
		ctx, _, _, logs := captureWorkTelemetry(t)
		server, _, _ := openAIStub(t, http.StatusOK, "Fix the login bug")
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(modelConfig(server.URL), secret).Build()
		model := NewModelConfigSummaryModel(kube, ref)
		for range 2 {
			_, err := model.Generate(ctx, "Write a title.")
			require.NoError(t, err)
		}
		require.Equal(t, 1, strings.Count(logs.String(), "initialized OpenAI model"))
	})

	t.Run("Given a missing ModelConfig, when a prompt is sent, assert that it fails", func(t *testing.T) {
		kube := fake.NewClientBuilder().WithScheme(scheme).Build()
		_, err := NewModelConfigSummaryModel(kube, ref).Generate(t.Context(), "Write a title.")
		require.ErrorContains(t, err, "read ModelConfig kagent/summaries")
	})

	t.Run("Given a token passthrough ModelConfig, when a prompt is sent, assert that it is refused", func(t *testing.T) {
		config := modelConfig("http://unused")
		config.Spec.APIKeySecret, config.Spec.TokenPassthrough = "", new(true)
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(config).Build()
		_, err := NewModelConfigSummaryModel(kube, ref).Generate(t.Context(), "Write a title.")
		require.ErrorContains(t, err, "token passthrough")
	})

	t.Run("Given an unsupported provider, when a prompt is sent, assert that it is refused", func(t *testing.T) {
		config := modelConfig("")
		config.Spec.Provider, config.Spec.APIKeySecret = v1alpha3.ModelProviderBedrock, ""
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(config).Build()
		_, err := NewModelConfigSummaryModel(kube, ref).Generate(t.Context(), "Write a title.")
		require.ErrorContains(t, err, "do not support the Bedrock provider")
	})
}
