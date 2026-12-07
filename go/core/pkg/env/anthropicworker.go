package env

const ComponentAnthropicSandboxWorker Component = "anthropic-sandbox-worker"

var (
	AnthropicSandboxDatabaseRole = RegisterStringVar("ANTHROPIC_SANDBOX_DATABASE_ROLE", "",
		"PostgreSQL role assumed by the adapter after login", ComponentAnthropicSandboxWorker)
	AnthropicSandboxDatabaseURL = RegisterStringVar("ANTHROPIC_SANDBOX_DATABASE_URL", "",
		"PostgreSQL connection string for the standalone sandbox adapter.", ComponentAnthropicSandboxWorker)
	AnthropicSandboxDatabaseSchema = RegisterStringVar("ANTHROPIC_SANDBOX_DATABASE_SCHEMA", "",
		"Kagent's main PostgreSQL schema for the sandbox adapter's migration track.", ComponentAnthropicSandboxWorker)
	AnthropicSandboxEncryptionKey = RegisterStringVar("ANTHROPIC_SANDBOX_ENCRYPTION_KEY", "",
		"Base64-encoded key protecting persisted assignment credentials.", ComponentAnthropicSandboxWorker)
	AnthropicSandboxKagentURL = RegisterStringVar("ANTHROPIC_SANDBOX_KAGENT_URL", "",
		"In-cluster Kagent controller gRPC API URL.", ComponentAnthropicSandboxWorker)
	AnthropicSandboxKagentTokenFile = RegisterStringVar("ANTHROPIC_SANDBOX_KAGENT_TOKEN_FILE", "",
		"Projected ServiceAccount token file for the Kagent controller.", ComponentAnthropicSandboxWorker)
	AnthropicSandboxNamespace = RegisterStringVar("ANTHROPIC_SANDBOX_NAMESPACE", "",
		"Default namespace for mapped SandboxTemplates.", ComponentAnthropicSandboxWorker)
)
