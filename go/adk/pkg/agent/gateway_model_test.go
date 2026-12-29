package agent

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	adkmodel "google.golang.org/adk/v2/model"

	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// The controller's placeholder for a credential the egress gateway injects.
const gatewayPlaceholderKey = "kagent-credential-injected"

func TestCatalogModelClient(t *testing.T) {
	t.Run("Given a catalog model the gateway takes only in the Messages format, when the runtime builds its model client, assert that it is an Anthropic client at the gateway origin with the placeholder key", func(t *testing.T) {
		newGatewayFixture(t).
			GivenGatewayAnswers(gatewayAnswer(http.StatusOK, `{"id":"anthropic/claude-sonnet-4-6","object":"model","owned_by":"anthropic","preferred_endpoints":["/messages"]}`)).
			WhenModelClientIsBuilt(openAIModelAt("http://llm.internal/v1", "anthropic/claude-sonnet-4-6")).
			AssertThatClientSpeaksMessagesToGateway("anthropic/claude-sonnet-4-6").
			AssertThatGatewayWasAskedOnce("http://llm.internal/v1/models/anthropic%2Fclaude-sonnet-4-6")
	})

	scenarios := []struct {
		given  string
		answer gatewayAnswerFunc
	}{
		{
			given:  "a catalog model the gateway takes only as chat completions",
			answer: gatewayAnswer(http.StatusOK, `{"id":"gpt-5.5","owned_by":"openai","preferred_endpoints":["/chat/completions"]}`),
		},
		{
			given:  "a catalog model the gateway takes as chat completions and in the Messages format",
			answer: gatewayAnswer(http.StatusOK, `{"id":"gpt-5.5","owned_by":"anthropic","preferred_endpoints":["/messages","/chat/completions"]}`),
		},
		{
			given:  "a catalog model the gateway takes as responses and in the Messages format",
			answer: gatewayAnswer(http.StatusOK, `{"id":"gpt-5.5","owned_by":"openai","preferred_endpoints":["/responses","/messages"]}`),
		},
		{
			given:  "a catalog model with an empty list of preferred endpoints",
			answer: gatewayAnswer(http.StatusOK, `{"id":"gpt-5.5","owned_by":"openai","preferred_endpoints":[]}`),
		},
		{
			given:  "a catalog model with no preferred endpoints field",
			answer: gatewayAnswer(http.StatusOK, `{"id":"gpt-5.5","owned_by":"openai"}`),
		},
		{
			given:  "a gateway that does not have the model",
			answer: gatewayAnswer(http.StatusNotFound, `{"error":{"message":"The model does not exist"},"preferred_endpoints":["/messages"]}`),
		},
		{
			given:  "a gateway that answers with something other than a model",
			answer: gatewayAnswer(http.StatusOK, `<html>not a model</html>`),
		},
	}
	for _, scenario := range scenarios {
		t.Run("Given "+scenario.given+", when the runtime builds its model client, assert that it keeps the chat completions client and asked the gateway once", func(t *testing.T) {
			newGatewayFixture(t).
				GivenGatewayAnswers(scenario.answer).
				WhenModelClientIsBuilt(openAIModelAt("http://llm.internal/v1", "gpt-5.5")).
				AssertThatClientSpeaksChatCompletionsTo("http://llm.internal/v1", "gpt-5.5").
				AssertThatGatewayWasAskedOnce("http://llm.internal/v1/models/gpt-5.5")
		})
	}

	unavailable := []struct {
		given  string
		answer gatewayAnswerFunc
	}{
		{
			given:  "a gateway that fails with a server error",
			answer: gatewayAnswer(http.StatusInternalServerError, `{"preferred_endpoints":["/messages"]}`),
		},
		{
			given: "a gateway that cannot be reached",
			answer: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("dial tcp: lookup llm.internal: no such host")
			},
		},
		{
			given: "a gateway that does not answer before the runtime stops waiting",
			answer: func(request *http.Request) (*http.Response, error) {
				<-request.Context().Done()
				return nil, request.Context().Err()
			},
		},
	}
	for _, scenario := range unavailable {
		t.Run("Given "+scenario.given+", when the runtime builds its model client, assert that it keeps the chat completions client after asking the gateway three times", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				newGatewayFixture(t).
					GivenGatewayAnswers(scenario.answer).
					WhenModelClientIsBuilt(openAIModelAt("http://llm.internal/v1", "gpt-5.5")).
					AssertThatClientSpeaksChatCompletionsTo("http://llm.internal/v1", "gpt-5.5").
					AssertThatGatewayWasAsked(3, "http://llm.internal/v1/models/gpt-5.5")
			})
		})
		t.Run("Given "+scenario.given+" at first and then takes the model only in the Messages format, when the runtime builds its model client, assert that it is an Anthropic client", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				newGatewayFixture(t).
					GivenGatewayAnswers(scenario.answer, gatewayAnswer(http.StatusOK, `{"id":"claude-sonnet-4-6","preferred_endpoints":["/messages"]}`)).
					WhenModelClientIsBuilt(openAIModelAt("http://llm.internal/v1", "claude-sonnet-4-6")).
					AssertThatClientSpeaksMessagesToGateway("claude-sonnet-4-6").
					AssertThatGatewayWasAsked(2, "http://llm.internal/v1/models/claude-sonnet-4-6")
			})
		})
	}

	t.Run("Given an OpenAI model at another base URL and a gateway that would take it only in the Messages format, when the runtime builds its model client, assert that it keeps the chat completions client without asking the gateway", func(t *testing.T) {
		newGatewayFixture(t).
			GivenGatewayAnswers(gatewayAnswer(http.StatusOK, `{"id":"claude-sonnet-4-6","preferred_endpoints":["/messages"]}`)).
			WhenModelClientIsBuilt(openAIModelAt("http://llm.example.com/v1", "claude-sonnet-4-6")).
			AssertThatClientSpeaksChatCompletionsTo("http://llm.example.com/v1", "claude-sonnet-4-6").
			AssertThatGatewayWasNotAsked()
	})

	t.Run("Given a catalog model that takes only the Messages format and a sandbox with no OpenAI key, when the runtime builds its model client, assert that it keeps the chat completions client without asking the gateway", func(t *testing.T) {
		newGatewayFixture(t).
			GivenNoOpenAIKey().
			GivenGatewayAnswers(gatewayAnswer(http.StatusOK, `{"id":"claude-sonnet-4-6","preferred_endpoints":["/messages"]}`)).
			WhenModelClientIsBuilt(openAIModelAt("http://llm.internal/v1", "claude-sonnet-4-6")).
			AssertThatClientSpeaksChatCompletionsTo("http://llm.internal/v1", "claude-sonnet-4-6").
			AssertThatGatewayWasNotAsked()
	})
}

type gatewayAnswerFunc func(*http.Request) (*http.Response, error)

func (f gatewayAnswerFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func gatewayAnswer(status int, body string) gatewayAnswerFunc {
	return func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    request,
		}, nil
	}
}

func openAIModelAt(baseURL, model string) *configv1.ADKModelConfig {
	return &configv1.ADKModelConfig{
		Model:    model,
		Provider: &configv1.ADKModelConfig_Openai{Openai: &configv1.ADKOpenAI{BaseUrl: baseURL}},
	}
}

// gatewayFixture builds a model client in a sandbox as the controller sets it up for a
// catalog model: the placeholder in OPENAI_API_KEY and no Anthropic key. It stands in
// for the egress gateway and records what the runtime asks it.
type gatewayFixture struct {
	t        *testing.T
	answers  []gatewayAnswerFunc
	requests []*http.Request
	client   adkmodel.LLM
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", gatewayPlaceholderKey)
	t.Setenv("ANTHROPIC_API_KEY", "")
	return &gatewayFixture{t: t}
}

// GivenGatewayAnswers gives one answer to each question in turn, and the last to the rest.
func (f *gatewayFixture) GivenGatewayAnswers(answers ...gatewayAnswerFunc) *gatewayFixture {
	f.answers = answers
	return f
}

func (f *gatewayFixture) GivenNoOpenAIKey() *gatewayFixture {
	f.t.Setenv("OPENAI_API_KEY", "")
	return f
}

func (f *gatewayFixture) WhenModelClientIsBuilt(model *configv1.ADKModelConfig) *gatewayFixture {
	f.t.Helper()
	ctx := logging.IntoContext(f.t.Context(), slog.New(slog.DiscardHandler))
	client, err := createLLM(ctx, model, gatewayAnswerFunc(func(request *http.Request) (*http.Response, error) {
		f.requests = append(f.requests, request)
		return f.answers[min(len(f.requests), len(f.answers))-1](request)
	}))
	require.NoError(f.t, err)
	f.client = client
	return f
}

func (f *gatewayFixture) AssertThatClientSpeaksMessagesToGateway(model string) *gatewayFixture {
	f.t.Helper()
	client, ok := f.client.(*models.AnthropicModel)
	require.True(f.t, ok, "model client is %T, want *models.AnthropicModel", f.client)
	require.Equal(f.t, "http://llm.internal", client.Config.BaseUrl)
	require.Equal(f.t, model, client.Config.Model)
	require.Equal(f.t, gatewayPlaceholderKey, client.Config.APIKey)
	return f
}

func (f *gatewayFixture) AssertThatClientSpeaksChatCompletionsTo(baseURL, model string) *gatewayFixture {
	f.t.Helper()
	client, ok := f.client.(*models.OpenAIModel)
	require.True(f.t, ok, "model client is %T, want *models.OpenAIModel", f.client)
	require.Equal(f.t, baseURL, client.Config.BaseUrl)
	require.Equal(f.t, model, client.Config.Model)
	require.Empty(f.t, client.Config.APIFormat)
	return f
}

func (f *gatewayFixture) AssertThatGatewayWasAskedOnce(url string) {
	f.t.Helper()
	f.AssertThatGatewayWasAsked(1, url)
}

func (f *gatewayFixture) AssertThatGatewayWasAsked(times int, url string) {
	f.t.Helper()
	require.Len(f.t, f.requests, times)
	for _, request := range f.requests {
		require.Equal(f.t, http.MethodGet, request.Method)
		require.Equal(f.t, url, request.URL.String())
		require.Equal(f.t, "Bearer "+gatewayPlaceholderKey, request.Header.Get("Authorization"))
	}
}

func (f *gatewayFixture) AssertThatGatewayWasNotAsked() {
	f.t.Helper()
	require.Empty(f.t, f.requests)
}
