package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/kagent-dev/mockllm"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openai/openai-go/v3"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kagenta2a "github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const (
	reviewerHeader = "X-Kagent-E2E-Agent"
	sampleSchema   = `{"type":"object","properties":{"sample":{"type":"string"}},"required":["sample"],"additionalProperties":false}`
	riskSchema     = `{"type":"object","properties":{"risk":{"type":"string","enum":["low","high"]}},"required":["risk"],"additionalProperties":false}`
	invalidRisk    = "PRIVATE_INVALID_RISK"
	reviewAnswer   = "Both reviews finished."
)

func TestAsToolChildOutputSchema(t *testing.T) {
	t.Parallel()
	target := interactionTarget(t)
	for _, tc := range []struct {
		name string
		risk string
	}{
		{"Given two child schemas, when both reviewers answer, assert that each call returns its own result", "low"},
		{"Given two child schemas, when one reviewer violates its enum, assert that only that call fails safely", invalidRisk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sample := uuid.NewString()
			var reads atomic.Int32
			server := newMCPDiscoveryServer()
			mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "read_sample"}, func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
				reads.Add(1)
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: sample}}}, nil, nil
			})
			recorder := startModelRecorder(t, reviewSchemaModel(t, sample, tc.risk), nil)
			root := createSchemaReviewers(t, e2efixture.ReachableModelURL(t, recorder.URL), startStatelessMCPServer(t, server))
			fixture := newInteractionFixtureForHarnessTemplate(t, target, "kagent", root)

			_, _, task := fixture.send(t, "Request both reviews.")

			require.Equalf(t, a2atype.TaskStateCompleted, task.Status.State, "%s", e2efixture.TaskText(task))
			stored := getTask(t, fixture, task.ID)
			require.Equal(t, a2atype.TaskStateCompleted, stored.Status.State)
			require.Equal(t, reviewAnswer, strings.TrimSpace(e2efixture.TaskText(stored)))
			require.EqualValues(t, 1, reads.Load())
			parent := assertReviewerRequests(t, recorder, sample)
			assertReviewerResults(t, parent, stored, sample, tc.risk == invalidRisk)
		})
	}
}

func createSchemaReviewers(t *testing.T, modelURL, mcpURL string) string {
	t.Helper()
	kube := e2efixture.KubeClient(t)
	server := &v1alpha3.RemoteMCPServer{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "sample-mcp-", Namespace: "kagent"},
		Spec:       v1alpha3.RemoteMCPServerSpec{Description: "Read a fresh sample", Protocol: v1alpha3.RemoteMCPServerProtocolStreamableHttp, URL: mcpURL},
	}
	require.NoError(t, kube.Create(t.Context(), server))
	deleteOnCleanup(t, kube, server)
	schemas := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "review-schema-", Namespace: "kagent"},
		Data:       map[string]string{"risk.json": riskSchema},
	}
	require.NoError(t, kube.Create(t.Context(), schemas))
	deleteOnCleanup(t, kube, schemas)

	template := func(name, prompt string) *v1alpha3.AgentTemplate {
		model := e2efixture.CreateModel(t, kube, e2efixture.RuntimeKagent, modelURL, map[string]string{reviewerHeader: name})
		return &v1alpha3.AgentTemplate{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "review-" + name + "-", Namespace: "kagent"},
			Spec:       v1alpha3.AgentTemplateSpec{ModelConfig: &v1alpha3.ModelConfigReference{Name: model.Name}, SystemPrompt: prompt},
		}
	}
	reader := template("reader", "Return the observed sample.")
	reader.Spec.OutputSchema = &apiextensionsv1.JSON{Raw: []byte(sampleSchema)}
	reader.Spec.OutputSchemaStrict = true
	reader.Spec.Tools = []v1alpha3.ToolBinding{{MCP: &v1alpha3.MCPToolBinding{
		Server: v1alpha3.MCPServerReference{Name: server.Name}, Tools: []string{"read_sample"},
	}}}
	classifier := template("classifier", "Classify the risk.")
	classifier.Spec.OutputSchemaFrom = &v1alpha3.ConfigMapKeyReference{Name: schemas.Name, Key: "risk.json"}
	parent := template("parent", "Ask the reader and classifier for independent reviews.")
	bind := func(name string, child *v1alpha3.AgentTemplate) v1alpha3.ToolBinding {
		createSharedTemplate(t, kube, child)
		return v1alpha3.ToolBinding{SubAgent: &v1alpha3.SubAgentToolBinding{
			Name: name, Description: child.Spec.SystemPrompt, Mode: v1alpha3.SubAgentModeAsTool,
			TemplateRef: &corev1.LocalObjectReference{Name: child.Name},
		}}
	}
	parent.Spec.Tools = []v1alpha3.ToolBinding{bind("reader", reader), bind("classifier", classifier)}
	e2efixture.CreateAgent(t, kube, parent, "kagent")
	return parent.Name
}

func reviewSchemaModel(t *testing.T, sample, risk string) http.Handler {
	t.Helper()
	call := func(id, name, args string) openai.ChatCompletionMessageToolCallUnion {
		return openai.ChatCompletionMessageToolCallUnion{
			ID: id, Type: "function",
			Function: openai.ChatCompletionMessageFunctionToolCallFunction{Name: name, Arguments: args},
		}
	}
	rule := func(agent, prompt, result string, calls ...openai.ChatCompletionMessageToolCallUnion) mockllm.OpenAIMock {
		match := openai.UserMessage(prompt)
		match.OfUser.Role = "user"
		if prompt == "" {
			match = openai.ToolMessage(result, "")
			match.OfTool.Role = "tool"
		}
		finish, text := "tool_calls", ""
		if len(calls) == 0 {
			finish, text = "stop", reviewAnswer
		}
		return mockllm.OpenAIMock{
			Match: mockllm.OpenAIRequestMatch{
				MatchType: mockllm.MatchTypeContains, Message: match,
				Headers: []mockllm.HeaderMatch{{Name: reviewerHeader, Value: agent}},
			},
			Response: openai.ChatCompletion{
				ID: "chatcmpl-" + uuid.NewString(), Object: "chat.completion", Model: "gpt-4.1-mini",
				Choices: []openai.ChatCompletionChoice{{
					FinishReason: finish,
					Message:      openai.ChatCompletionMessage{Role: "assistant", Content: text, ToolCalls: calls},
				}},
			},
		}
	}
	provider := mockllm.NewOpenAIProvider([]mockllm.OpenAIMock{
		rule("parent", "Request both reviews.", "",
			call("call-a", "reader", `{"request":"Read evidence."}`),
			call("call-b", "classifier", `{"request":"Assess risk."}`)),
		rule("reader", "Read evidence.", "", call("read", "read_sample", "{}")),
		// The model can finish this turn only after the real MCP reply arrives.
		rule("reader", "", sample, call("finish-a", "set_model_response", fmt.Sprintf(`{"sample":%q}`, sample))),
		rule("classifier", "Assess risk.", "", call("finish-b", "set_model_response", fmt.Sprintf(`{"risk":%q}`, risk))),
		rule("parent", "", ""),
	})

	// Hold the reader until the classifier has answered, regardless of which
	// request arrives first. ADK may merge the replies in original call order.
	started, finished := make(chan struct{}), make(chan struct{})
	start := sync.OnceFunc(func() { close(started) })
	finish := sync.OnceFunc(func() { close(finished) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wait <-chan struct{}
		switch r.Header.Get(reviewerHeader) {
		case "reader":
			start()
			wait = finished
		case "classifier":
			wait = started
			defer finish()
		}
		if wait != nil {
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Second):
				t.Error("reviewer model requests did not overlap")
				http.Error(w, "no overlap", http.StatusBadRequest)
				return
			}
		}
		provider.Handle(w, r)
	})
}

func assertReviewerRequests(t *testing.T, recorder *modelRecorder, sample string) discoveryModelRequest {
	t.Helper()
	var parent discoveryModelRequest
	for _, tc := range []struct {
		name, schema string
		turns        int
	}{
		{"reader", sampleSchema, 2}, {"classifier", riskSchema, 1}, {"parent", "", 2},
	} {
		requests := recorder.Requests(reviewerHeader, tc.name)
		require.Len(t, requests, tc.turns, "%s model turns", tc.name)
		for i, request := range requests {
			var body struct {
				ResponseFormat json.RawMessage `json:"response_format"`
				Tools          []struct {
					Function struct {
						Name       string
						Parameters json.RawMessage
						Strict     bool
					}
				}
			}
			require.NoError(t, json.Unmarshal(request.Body, &body))
			require.Empty(t, body.ResponseFormat)
			require.NotContains(t, string(request.Body), invalidRisk)
			if i == 0 {
				require.NotContains(t, string(request.Body), sample)
			}
			names := make(map[string]bool)
			for _, tool := range body.Tools {
				fn := tool.Function
				require.NotContains(t, names, fn.Name)
				names[fn.Name] = true
				if fn.Name == "set_model_response" {
					require.JSONEq(t, tc.schema, string(fn.Parameters))
					require.Equal(t, tc.name == "reader", fn.Strict)
				}
			}
			require.Equal(t, tc.name != "parent", names["set_model_response"])
			require.Equal(t, tc.name == "reader", names["read_sample"])
			if tc.name == "parent" {
				require.Contains(t, names, "reader")
				require.Contains(t, names, "classifier")
				if i == 1 {
					require.NoError(t, json.Unmarshal(request.Body, &parent))
				}
			}
		}
	}
	return parent
}

func assertReviewerResults(t *testing.T, parent discoveryModelRequest, task *a2atype.Task, sample string, invalid bool) {
	t.Helper()
	results := make(map[string]string)
	for _, msg := range parent.Messages {
		if msg.Role == "tool" {
			require.NotContains(t, results, msg.ToolCallID)
			results[msg.ToolCallID] = msg.Content
		}
	}
	// OpenAI sees the unwrapped JSON on success. The stored A2A activity
	// retains the string envelope and the binding, keyed by the same ID.
	first := fmt.Sprintf(`{"sample":%q}`, sample)
	second := `{"risk":"low"}`
	wantSecond := map[string]any{"result": second}
	if invalid {
		second = `{"isError":true,"error":"Child output validation failed."}`
		wantSecond = map[string]any{"isError": true, "error": "Child output validation failed."}
	}
	require.Len(t, results, 2)
	require.JSONEq(t, first, results["call-a"])
	require.JSONEq(t, second, results["call-b"])
	var activities []kagenta2a.ToolActivity
	for _, artifact := range task.Artifacts {
		for _, part := range artifact.Parts {
			if a, ok := kagenta2a.ParseToolActivity(part); ok {
				activities = append(activities, a)
			}
		}
	}
	require.ElementsMatch(t, []kagenta2a.ToolActivity{
		{Kind: kagenta2a.ToolCallKind, Name: "reader", ID: "call-a", Args: map[string]any{"request": "Read evidence."}},
		{Kind: kagenta2a.ToolCallKind, Name: "classifier", ID: "call-b", Args: map[string]any{"request": "Assess risk."}},
		{Kind: kagenta2a.ToolResultKind, Name: "reader", ID: "call-a", Response: map[string]any{"result": first}},
		{Kind: kagenta2a.ToolResultKind, Name: "classifier", ID: "call-b", Response: wantSecond},
	}, activities)
	data, err := json.Marshal(task)
	require.NoError(t, err)
	require.NotContains(t, string(data), invalidRisk)
}
