package env

// TODO: REMOVE these test-only switches when Substrate denial handling permits
// native retries without minutes of backoff: https://github.com/agent-substrate/substrate/issues/2663
const (
	TestCodexDisableRetries  = "KAGENT_TEST_CODEX_DISABLE_RETRIES"
	TestClaudeDisableRetries = "KAGENT_TEST_CLAUDE_DISABLE_RETRIES"
)

func init() {
	for _, name := range []string{TestCodexDisableRetries, TestClaudeDisableRetries} {
		register(Var{
			Name: name, DefaultValue: "false", Type: TypeBool,
			Description: "Disable native model retries when exactly true. Internal E2E workaround for slow denied connections.",
			Components:  []Component{ComponentAgentRuntime, ComponentTesting}, Hidden: true,
		})
	}
}

// Testing environment variables used in E2E tests and mock services.
var (
	KagentLocalHost = RegisterStringVar(
		"KAGENT_E2E_LOCAL_HOST",
		"",
		"Host reachable from E2E runtimes for local mock servers. Defaults to 172.17.0.1 on Linux and host.docker.internal on macOS; required on other systems.",
		ComponentTesting,
	)

	UpdateGolden = RegisterBoolVar(
		"KAGENT_TEST_UPDATE_GOLDEN",
		false,
		"When true, update golden test files instead of comparing.",
		ComponentTesting,
	)

	STSPort = RegisterStringVar(
		"KAGENT_TEST_STS_PORT",
		"8091",
		"Port for the mock STS (Security Token Service) server.",
		ComponentTesting,
	)

	LLMPort = RegisterStringVar(
		"KAGENT_TEST_LLM_PORT",
		"8090",
		"Port for the mock LLM server.",
		ComponentTesting,
	)
)

var (
	TestPython           = RegisterStringVar("KAGENT_TEST_PYTHON", "", "Python executable enabling the Python TaskStore/PostgreSQL interoperability test. That subtest is not run when unset.", ComponentTesting)
	E2EAPIURL            = RegisterStringVar("KAGENT_E2E_API_URL", "", "Controller URL for Go E2E tests. Tests skip when it is unset.", ComponentTesting)
	E2ETunnelURL         = RegisterStringVar("KAGENT_E2E_TUNNEL_URL", "", "Sandbox tunnel URL for Go E2E tests; defaults to the API host on port 8084.", ComponentTesting)
	E2ECLI               = RegisterStringVar("KAGENT_E2E_CLI", "", "CLI executable of the build under test, for catalog lifecycle and upgrade E2E tests; make supplies it.", ComponentTesting)
	E2ERuntimeImage      = RegisterStringVar("KAGENT_E2E_RUNTIME_IMAGE", "", "Required digest-pinned Go ADK image for sandbox E2E tests and lifecycle manifests.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_BYO_IMAGE", "", "Digest-pinned BYO image substituted into E2E lifecycle manifests.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_CLAUDE_IMAGE", "", "Digest-pinned Claude harness image substituted into E2E lifecycle manifests.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_CODEX_IMAGE", "", "Digest-pinned Codex harness image substituted into E2E lifecycle manifests.", ComponentTesting)
	E2ESandboxNamespace  = RegisterStringVar("KAGENT_E2E_SANDBOX_NAMESPACE", "kagent", "Namespace for sandbox E2E resources.", ComponentTesting)
	E2ESandboxWorkerPool = RegisterStringVar("KAGENT_E2E_SANDBOX_WORKER_POOL", "kagent-default", "Worker pool used by sandbox E2E resources.", ComponentTesting)
	E2EOTLPListenAddress = RegisterStringVar("KAGENT_E2E_OTLP_LISTEN_ADDRESS", "", "Listen address for the E2E suite's OTLP trace receiver. Unset disables the shared receiver.", ComponentTesting)
	E2ELiveCheckEndpoint = RegisterStringVar("KAGENT_E2E_LIVE_CHECK_ENDPOINT", "", "gRPC address of a Weaver live-check OTLP listener. After the tests, the suite replays every trace and metric export its receiver got, except those of native child processes, to this address. Unset disables the replay.", ComponentTesting)
	E2ERequireTracing    = RegisterStringVar("KAGENT_E2E_REQUIRE_TRACING", "false", "Fail instead of skip when expected native harness tracing support is unavailable. Enabled by true, ignoring case and surrounding whitespace.", ComponentTesting)
	E2ERunUpgradeTests   = RegisterStringVar("KAGENT_E2E_RUN_UPGRADE_TESTS", "false", "Run upgrade integration tests when exactly true.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_UI_LOOP_PORT", "8001", "Vite development/preview port and UI browser-test port.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_UI_LOOP_EXTENSION_PORT", "", "Example-extension browser-test port. Defaults to KAGENT_E2E_UI_LOOP_PORT plus 50.", ComponentTesting)
	_                    = RegisterBoolVar("KAGENT_E2E_UI_LOOP_LIVE", false, "Run UI browser tests against a real cluster when exactly true.", ComponentTesting)
	_                    = RegisterStringVar("KAGENT_E2E_UI_LOOP_LIVE_PORT", "8301", "Live-cluster UI browser-test port.", ComponentTesting)
)

// Upgrade test inputs supplied by the root Make target.
var (
	E2ERepoRoot           = RegisterStringVar("KAGENT_E2E_REPO_ROOT", "", "Required repository root for upgrade tests, whose helm directory holds the charts of the build under test.", ComponentTesting)
	E2EUpgradeFromVersion = RegisterStringVar("KAGENT_E2E_UPGRADE_FROM_VERSION", "", "Required previous release version for upgrade tests; supplied by make from UPGRADE_FROM_VERSION.", ComponentTesting)
	E2EPreviousCLI        = RegisterStringVar("KAGENT_E2E_PREVIOUS_CLI", "", "Required CLI executable of the previous release for upgrade tests; make supplies it.", ComponentTesting)
	E2EPreviousRepoRoot   = RegisterStringVar("KAGENT_E2E_PREVIOUS_REPO_ROOT", "", "Checkout of a release branch whose local build is the previous release for upgrade tests. Unset upgrades from the published release.", ComponentTesting)
	E2EPreviousImageTag   = RegisterStringVar("KAGENT_E2E_PREVIOUS_IMAGE_TAG", "", "Image tag of the local previous build; required with KAGENT_E2E_PREVIOUS_REPO_ROOT.", ComponentTesting)
	E2EVersion            = RegisterStringVar("KAGENT_E2E_VERSION", "", "Required image tag of the build under test for upgrade tests; supplied by make from VERSION.", ComponentTesting)
	E2EDockerRegistry     = RegisterStringVar("KAGENT_E2E_DOCKER_REGISTRY", "localhost:5001", "Image registry of the build under test for upgrade tests; supplied by make from DOCKER_REGISTRY.", ComponentTesting)
	E2ESubstrateVersion   = RegisterStringVar("KAGENT_E2E_SUBSTRATE_VERSION", "", "Required Substrate chart version of the build under test for upgrade tests; supplied by make from SUBSTRATE_VERSION.", ComponentTesting)
)
