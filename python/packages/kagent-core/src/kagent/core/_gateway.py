"""The egress gateway's model API, as a sandbox reaches it.

The controller writes these addresses into an agent's model configuration, and
the agent runtimes compare against them, so the two must agree. Each constant
mirrors the Go constant named above it in go/core/pkg/env/runtime.go.
"""

# Mirrors GatewayModelOrigin: where a sandbox reaches catalog models. Clients that
# append their own versioned path, such as the Anthropic SDK, take this address.
GATEWAY_MODEL_ORIGIN = "http://llm.internal"
# Mirrors GatewayModelBaseURL: the gateway's OpenAI-compatible base URL. A model
# configuration with this base URL names a catalog model.
GATEWAY_MODEL_BASE_URL = "http://llm.internal/v1"

# Request formats the gateway lists in a model's preferred_endpoints.
# Mirrors GatewayEndpointChatCompletions.
GATEWAY_ENDPOINT_CHAT_COMPLETIONS = "/chat/completions"
# Mirrors GatewayEndpointResponses.
GATEWAY_ENDPOINT_RESPONSES = "/responses"
# Mirrors GatewayEndpointMessages.
GATEWAY_ENDPOINT_MESSAGES = "/messages"
