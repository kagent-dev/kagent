package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/kagent-dev/kagent/go/adk/pkg/models"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// A catalog model is served by the egress gateway, which holds the provider's key
// and converts between request formats, but not between every pair. The controller
// always describes one as an OpenAI model at env.GatewayModelBaseURL, and the
// runtime asks the gateway which formats the model takes when it builds the model
// client. The Python runtime applies the same rule in kagent.adk.models._gateway.

// gatewayModelLookupTimeout bounds each question the runtime asks the gateway when
// it builds a model client.
const gatewayModelLookupTimeout = 5 * time.Second

// This runtime builds its model client once and keeps it, so it asks a gateway that
// cannot answer a few times before it settles for chat completions. The Python runtime
// builds one for every request, and so asks again with the next.
const (
	gatewayModelLookupAttempts = 3
	gatewayModelLookupBackoff  = 250 * time.Millisecond
)

// errGatewayUnavailable marks a failure that asking again may resolve.
var errGatewayUnavailable = errors.New("gateway unavailable")

// gatewayModelResponseLimit bounds how much of the gateway's answer is read.
const gatewayModelResponseLimit = 1 << 20

// gatewayRequestFormat is a request format the runtime can speak to a catalog model.
type gatewayRequestFormat string

const (
	gatewayChatCompletions gatewayRequestFormat = "chat completions"
	gatewayMessages        gatewayRequestFormat = "messages"
)

// gatewayRequestFormatFor chooses the request format for a catalog model from the
// endpoints the gateway prefers for it. Chat completions reaches every provider, so
// it is the choice unless the gateway offers the Messages format and neither OpenAI
// format. An empty list means the gateway does not know the provider.
func gatewayRequestFormatFor(preferredEndpoints []string) gatewayRequestFormat {
	if slices.Contains(preferredEndpoints, env.GatewayEndpointMessages) &&
		!slices.Contains(preferredEndpoints, env.GatewayEndpointChatCompletions) &&
		!slices.Contains(preferredEndpoints, env.GatewayEndpointResponses) {
		return gatewayMessages
	}
	return gatewayChatCompletions
}

// gatewayPreferredEndpoints asks the gateway which endpoints it prefers for one
// model. The key is the placeholder the model client sends: the gateway replaces
// it, so the question needs no real credential.
func gatewayPreferredEndpoints(ctx context.Context, transport http.RoundTripper, model, apiKey string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gatewayModelLookupTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, env.GatewayModelBaseURL+"/models/"+url.PathEscape(model), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build catalog model request for %s: %w", model, err)
	}
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return nil, fmt.Errorf("failed to get catalog model %s: %w: %w", model, errGatewayUnavailable, err)
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusInternalServerError || response.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("failed to get catalog model %s: %w: %s", model, errGatewayUnavailable, response.Status)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to get catalog model %s: gateway answered %s", model, response.Status)
	}
	var described struct {
		PreferredEndpoints []string `json:"preferred_endpoints"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, gatewayModelResponseLimit)).Decode(&described); err != nil {
		return nil, fmt.Errorf("failed to decode catalog model %s: %w", model, err)
	}
	return described.PreferredEndpoints, nil
}

// lookUpGatewayPreferredEndpoints asks until the gateway answers, up to
// gatewayModelLookupAttempts times.
func lookUpGatewayPreferredEndpoints(ctx context.Context, transport http.RoundTripper, model, apiKey string) ([]string, error) {
	for attempt := 1; ; attempt++ {
		preferredEndpoints, err := gatewayPreferredEndpoints(ctx, transport, model, apiKey)
		if !errors.Is(err, errGatewayUnavailable) || attempt == gatewayModelLookupAttempts {
			return preferredEndpoints, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(gatewayModelLookupBackoff << (attempt - 1)):
		}
	}
}

// gatewayMessagesConfig returns the Anthropic client configuration for a gateway
// model that takes only the Messages format, and nil for every other model, which
// keeps its OpenAI client. It asks the gateway only about a catalog model. No answer
// keeps chat completions.
//
// The controller gives a sandbox one credential for a catalog model, the
// placeholder in OPENAI_API_KEY, so the Anthropic client sends that one too.
func gatewayMessagesConfig(ctx context.Context, m *configv1.ADKModelConfig, openai *configv1.ADKOpenAI, transport http.RoundTripper) *models.AnthropicConfig {
	if openai.BaseUrl != env.GatewayModelBaseURL {
		return nil
	}
	log := logging.FromContext(ctx).With("model", m.Model)
	apiKey := env.OpenAIAPIKey.Get()
	if apiKey == "" && !m.ApiKeyPassthrough {
		// The Anthropic client cannot be built without a key, so there is nothing to ask.
		log.InfoContext(ctx, "chose catalog model request format", "format", gatewayChatCompletions, "reason", env.OpenAIAPIKey.Name()+" is not set")
		return nil
	}
	preferredEndpoints, err := lookUpGatewayPreferredEndpoints(ctx, transport, m.Model, apiKey)
	format := gatewayRequestFormatFor(preferredEndpoints)
	switch {
	case err != nil:
		log.InfoContext(ctx, "chose catalog model request format", "format", format, "reason", "the gateway did not say which request formats the model takes", "error", err)
	case len(preferredEndpoints) == 0:
		log.InfoContext(ctx, "chose catalog model request format", "format", format, "reason", "the gateway lists no preferred endpoints for the model")
	default:
		log.InfoContext(ctx, "chose catalog model request format", "format", format, "reason", "the gateway's preferred endpoints for the model", "preferred_endpoints", preferredEndpoints)
	}
	if format != gatewayMessages {
		return nil
	}
	return &models.AnthropicConfig{
		TransportConfig: transportConfigFromBase(m, modelDuration(openai.Timeout)),
		Model:           m.Model,
		// The Anthropic client appends /v1/messages to its base URL.
		BaseUrl:     env.GatewayModelOrigin,
		APIKey:      apiKey,
		MaxTokens:   openai.MaxTokens,
		Temperature: openai.Temperature,
		TopP:        openai.TopP,
	}
}
