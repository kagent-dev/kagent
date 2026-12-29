package translator

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
)

func testTokenExchange() *v1alpha3.TokenExchange {
	return &v1alpha3.TokenExchange{
		TokenURL:             "https://sts.example.com/v1/token",
		SubjectActorJWT:      v1alpha3.ActorJWT{Audiences: []string{"pool"}},
		Audiences:            []string{"service"},
		Resources:            []string{"https://api.example.com"},
		Scopes:               []string{"read"},
		RequestedTokenType:   new("urn:ietf:params:oauth:token-type:access_token"),
		AdditionalParameters: []v1alpha3.TokenExchangeParameter{{Name: "client_id", Value: "agent"}},
	}
}

var wantTokenExchange = &egress.TokenExchange{
	TokenURL:             "https://sts.example.com/v1/token",
	Subject:              egress.ActorJWT{Audiences: []string{"pool"}, ExpirationSeconds: 900},
	Audiences:            []string{"service"},
	Resources:            []string{"https://api.example.com"},
	Scopes:               []string{"read"},
	RequestedTokenType:   "urn:ietf:params:oauth:token-type:access_token",
	AdditionalParameters: []egress.TokenExchangeParameter{{Name: "client_id", Value: "agent"}},
}

func TestCompileTokenExchangeCredentials(t *testing.T) {
	t.Run("Given a model and an MCP server with tokenExchange, when credentials compile, assert that each header is bound to the exchange and the SDK gets a placeholder", func(t *testing.T) {
		input := credentialInput(v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropic, TokenExchange: testTokenExchange()})
		input.Root.MCPTools = []ResolvedMCPTool{{Server: &v1alpha3.RemoteMCPServer{Spec: v1alpha3.RemoteMCPServerSpec{URL: "https://mcp.example.com/tools", TokenExchange: testTokenExchange()}}}}
		placeholder, err := GatewayCredentialEnvironment(input.Root.ResolvedModelConfig)
		require.NoError(t, err)

		environment, bindings, passthrough, err := CompileCredentials(input, nil, []corev1.EnvVar{placeholder}, nil)

		require.NoError(t, err)
		require.Empty(t, passthrough)
		require.Equal(t, []corev1.EnvVar{{Name: "ANTHROPIC_API_KEY", Value: CredentialPlaceholder}}, environment)
		require.Equal(t, []egress.Credential{
			{Origin: "https://api.anthropic.com:443", Header: "x-api-key", TokenExchange: wantTokenExchange},
			{Origin: "https://mcp.example.com:443", Header: "authorization", Prefix: "Bearer ", TokenExchange: wantTokenExchange},
		}, bindings)
	})

	t.Run("Given a Gemini model with tokenExchange, when credentials compile, assert that the exchanged token is sent as a bearer token", func(t *testing.T) {
		input := credentialInput(v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGemini, TokenExchange: testTokenExchange()})

		_, bindings, _, err := CompileCredentials(input, nil, nil, nil)

		require.NoError(t, err)
		require.Len(t, bindings, 1)
		require.Equal(t, "authorization", bindings[0].Header)
		require.Equal(t, "Bearer ", bindings[0].Prefix)
		require.Equal(t, map[string]string{"authorization": "Bearer " + CredentialPlaceholder}, ModelCredentialHeaders(input.Root.ResolvedModelConfig))
	})

	t.Run("Given an EgressPolicy rule with tokenExchange, when the policy compiles, assert that the rule's header is bound to the exchange without reading a Secret", func(t *testing.T) {
		policy := &v1alpha3.EgressPolicy{Spec: v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{
			Origin: "https://api.example.com", Authentication: &v1alpha3.EgressRule{Header: "X-Token", Prefix: new("Token "), TokenExchange: testTokenExchange()},
		}}}}

		access, err := compileEgressPolicy("team", policy, func(string) (*corev1.Secret, error) {
			t.Fatal("token exchange must not resolve a Secret")
			return nil, nil
		})

		require.NoError(t, err)
		require.Equal(t, []egress.Credential{{Origin: "https://api.example.com:443", Header: "x-token", Prefix: "Token ", TokenExchange: wantTokenExchange}}, access.Credentials)
	})

	t.Run("Given an EgressPolicy rule with tokenExchange and actorJwt, when the policy compiles, assert that the rule is rejected", func(t *testing.T) {
		policy := &v1alpha3.EgressPolicy{Spec: v1alpha3.EgressPolicySpec{Destinations: []v1alpha3.EgressDestination{{
			Origin: "https://api.example.com", Authentication: &v1alpha3.EgressRule{Header: "X-Token", TokenExchange: testTokenExchange(), ActorJWT: &v1alpha3.ActorJWT{Audiences: []string{"a"}}},
		}}}}

		_, err := compileEgressPolicy("team", policy, func(string) (*corev1.Secret, error) { return nil, nil })

		require.ErrorContains(t, err, "exactly one secretKeyRef, actorJwt, credentialProvider or tokenExchange")
	})

	for _, scenario := range []struct {
		name    string
		modify  func(*HarnessInput)
		wantErr string
	}{
		{"a Bedrock model", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec = v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderBedrock, Bedrock: &v1alpha3.BedrockConfig{Region: "us-east-1"}, TokenExchange: testTokenExchange()}
		}, "Bedrock requires AWS credentials and does not support tokenExchange"},
		{"an Ollama model", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec = v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderOllama, Model: "test:cloud", Ollama: &v1alpha3.OllamaConfig{}, TokenExchange: testTokenExchange()}
		}, "does not support tokenExchange"},
		{"a Vertex AI model", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec = v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderGeminiVertexAI, GeminiVertexAI: &v1alpha3.GeminiVertexAIConfig{BaseVertexAIConfig: v1alpha3.BaseVertexAIConfig{ProjectID: "project", Location: "us-east5"}}, TokenExchange: testTokenExchange()}
		}, "GeminiVertexAI does not support tokenExchange"},
		{"a model that also sets actorJwt", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec.ActorJWT = &v1alpha3.ActorJWT{Audiences: []string{"a"}}
		}, "mutually exclusive"},
		{"a model that also sets apiKeySecret", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec.APIKeySecret = "key"
		}, "mutually exclusive"},
		{"a model whose defaultHeaders set the credential header", func(input *HarnessInput) {
			input.Root.ResolvedModelConfig.Config.Spec.DefaultHeaders = map[string]string{"X-Api-Key": "conflict"}
		}, "defaultHeaders cannot override the tokenExchange credential header"},
		{"an MCP server whose headersFrom set Authorization", func(input *HarnessInput) {
			input.Root.MCPTools[0].Server.Spec.HeadersFrom = []v1alpha3.ValueRef{{Name: "AUTHORIZATION", Value: "conflict"}}
		}, "headersFrom cannot set Authorization when tokenExchange is enabled"},
		{"an MCP server that also sets tokenPassthrough", func(input *HarnessInput) {
			input.Root.MCPTools[0].Server.Spec.TokenPassthrough = new(true)
		}, "mutually exclusive"},
		{"an MCP server that also sets actorJwt", func(input *HarnessInput) {
			input.Root.MCPTools[0].Server.Spec.ActorJWT = &v1alpha3.ActorJWT{Audiences: []string{"a"}}
		}, "mutually exclusive"},
	} {
		t.Run("Given tokenExchange on "+scenario.name+", when credentials compile, assert that compilation is rejected", func(t *testing.T) {
			input := credentialInput(v1alpha3.ModelConfigSpec{Provider: v1alpha3.ModelProviderAnthropic, TokenExchange: testTokenExchange()})
			input.Root.MCPTools = []ResolvedMCPTool{{Server: &v1alpha3.RemoteMCPServer{Spec: v1alpha3.RemoteMCPServerSpec{URL: "https://mcp.example.com/tools", TokenExchange: testTokenExchange()}}}}
			scenario.modify(input)

			environment, bindings, passthrough, err := CompileCredentials(input, nil, nil, nil)

			require.ErrorContains(t, err, scenario.wantErr)
			require.Empty(t, environment)
			require.Empty(t, bindings)
			require.Empty(t, passthrough)
		})
	}
}
