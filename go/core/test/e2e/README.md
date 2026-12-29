# End-to-end tests

`TestBuiltinHarnessDefaultImages` prepares all three built-in runtimes with an
omitted image in a referenced Harness. CI packages the
Buildx digest metadata into the installed chart. To run this test locally, supply
the three `config.harnessImages` defaults matching the explicit Harness
fixtures. The test checks runtime readiness, effective-image status, and that
the controller leaves the user spec unchanged.

The standalone sandbox suite needs a Substrate WorkerPool with available capacity.
Set `config.sandboxes.guestImage` to the
guest image built for the test. The controller passes the pinned image reference
unchanged to Substrate.
It creates and cleans up its own SandboxTemplates. Run from `go/`:

```sh
KAGENT_E2E_API_URL=http://<controller-address>:8083 \
KAGENT_E2E_SANDBOX_NAMESPACE=kagent \
KAGENT_E2E_SANDBOX_WORKER_POOL=kagent-default \
KAGENT_E2E_RUNTIME_IMAGE=<digest-pinned-go-adk-image> \
  go test ./core/test/e2e -run '^TestSandbox' -v -count=1 -timeout 15m
```

`TestGatewayCatalogInteraction` adds a model and an MCP server to the egress
gateway's catalog through the CLI, runs an Agent that names both in each harness,
and removes them. `TestGatewayCatalogPolicies` limits an MCP server to one namespace
and calls it through a virtual model. `TestGatewayCatalogRevisions` checks that an edit of an
entry that changed since it was read is refused. `TestGatewayCatalogModelID` checks that a model
stored under another id is still found by its name. All need an install with the catalog enabled,
which is what `kagent install` does.

`TestWorkerPoolInAnotherNamespace` copies the `kagent` Harness's WorkerPool into
a new namespace with one worker and runs an Agent on it. It needs Substrate
to watch WorkerPools in all namespaces and capacity for that extra worker.

The controller restart test needs a stable service endpoint (NodePort or ingress);
`kubectl port-forward` exits when the selected pod is replaced. The suite tests
public gRPC/MCP calls, owner isolation, binary files, process execution/output,
suspend/resume, expiration, template revision retention, and controller restart.
The agent test uses the CLI-installed `kagent-api` RemoteMCPServer, a deterministic
local model, and a real Go ADK Session to create a sandbox through MCP as its
invoking user. Install with `kagent install` in the test namespace; the test
requires that registration and leaves it intact.
Set `config.runtimeDefaults.tokenPropagation.enabled: true` in the test install
so the agent forwards its caller identity to the MCP server.
Once a cluster API URL is set, missing `KAGENT_E2E_RUNTIME_IMAGE` fails the tests
before provisioning. The same digest-pinned Go ADK image supplies both the agent
runtime and sandbox tools.

`TestExclusiveSessionSendRecoversCrashedRuntime` requires `config.sessions.automaticRecovery: true`
in the test install. CI enables it to exercise recovery through ordinary sends.
The setting also recovers crashes in the background, every
`config.sessions.automaticRecoveryInterval`. CI sets that to `3600s`, so the tests
that recover a crash through their own revert or send are not recovered first;
for local runs, install with the same value. `TestExclusiveSessionCrashSettlesTurnWithoutClient`
covers background recovery and sets its own `5s` interval for its duration.

CI sets `config.sessions.incrementalArtifactSaves: true` in the gVisor jobs and
leaves it off in the microVM jobs, so every test that streams runs with artifact
chunks saved both with and without their task. No test requires either value.

`TestExclusiveSessionTurnDrainsOnWorkerShutdown` deletes a worker with its normal grace
period during a turn whose model call never returns. The runtime must drain:
the turn fails with the drain message once `config.runtimeDefaults.drainTimeout`
passes, and the Actor is suspended rather than crashed. CI sets
`drainTimeout: 5s`; for local runs, install with the same value, or the test
waits for the 1200s default and times out.

`TestExclusiveControlPlaneTLSOptIn` covers the opt-in to HTTPS: the suite
installs with runtimes on the plaintext control-plane URL. It creates a Session
per harness on that URL, then points `runtimeDefaults.controlPlaneUrl` at the
controller's TLS listener. Each Session must report the resulting revision as
available, complete a turn on the revision it was built with, and after an
upgrade complete a turn on the HTTPS revision. The harness cases share the
rollout, and the original config is restored afterward.

`TestExclusiveSessionIdleExpiration` runs its harness cases in parallel so they share the
idle period and expiration sweep. Its parent is exclusive to isolate the
controller rollouts from the rest of the suite. It temporarily sets
`sessions.idleTtl: 30s` and `sessions.expirationInterval: 5s` in controller config on the
controller Deployment and restores its environment afterward, rolling the
controller both times and waiting for a
fresh API connection after each rollout. Use a disposable test cluster and a
stable API endpoint for this case. It verifies completed-turn
expiration, Actor removal, NotFound, and a fresh conversation from the same
caller/request ID. PostgreSQL-backed service tests cover active/waiting turns,
dispatch and quiescence races, retry recovery, and retained checkpoint history.
Preparation and runtime failures also fail the tests. CI builds the guest image
separately and passes its digest to Helm before installing. Substrate rewrites
the runner's `localhost:5001` registry address when workers pull the image.

`TestSessionDeletionAfterInterruptedResume` delays restored Go ADK startup by
15 seconds, 5 seconds past the router timeout, and sends a message through kagent. CI installs Substrate with
[manifests/substrate-values.yaml](manifests/substrate-values.yaml), pinning the
parking budget to 5 seconds and request timeout to 10 seconds. For local runs,
include this file in `install.substrate.valuesFiles` when installing the test
cluster. These overrides keep the test independent of the chart's defaults.
The test requires the router timeout to leave the actor `RESUMING`, then
deletes the Session at once. Resume recovery may hold the actor, so deletion
may report `UNAVAILABLE` until recovery yields; it must succeed within 10
seconds. Session and Actor absence are verified through kagent APIs.

`TestCanceledSendReleasesRuntimeCapacity` cancels a streaming send while the
Actor restores and a unary send just after it becomes ready. Without another
send, the same Actor must return to `SUSPENDED`: the controller finishes the
interrupted resume and the runtime reports its idle wakeup. Two more cases retry
immediately after a cancellation, once just after readiness and once during the
restore while resume recovery may hold the Actor, and each must produce exactly
one completed turn. A refused retry is sent again only after the Actor leaves
`RESUMING`, because a live send makes resume recovery yield and a restore slower
than the router's parking budget would never finish. The
BYO test agent's opt-in `--block-message-id` holds only the selected message
before task admission. CI sets `config.runtimeDefaults.idleTimeout: 5s`; for
local runs, install with the same value, or the suspension waits exceed the
test timeouts.

The suite exercises the public API against a clean Kind installation. It does
not reconcile Kubernetes resources itself: installation creates the Harness
fixtures, and each test owns the templates and API resources it creates.

Shared AgentTemplate and Session tests use `forEachHarness`, which runs
every case on kagent, Codex, Claude, and configured BYO (the Go ADK image through
the BYO compiler). Each harness gets a named subtest and independent resources,
mock servers, and cleanup. The same assertions run against all model protocols.
The opaque BYO fixture has its own test because it does not consume managed
agent configuration.

`TestRuntimeActorJWTAuthentication` exercises real Substrate Actor JWT injection
for every harness on the same controller endpoint used by user calls. It verifies
that missing, forged, and uninjected credentials are rejected for TaskStore and
actor-only Memory methods. Controller and runtime images must match. The gRPC
integration tests cover user and actor memory access on a shared listener, actor
API restrictions, and rejection of invalid Actor JWTs in both user auth modes.

Add portable tests using this pattern:

```go
func TestAgentTemplateBehavior(t *testing.T) {
    t.Parallel()
    forEachHarness(t, func(t *testing.T, harness testHarness) {
        t.Parallel()
        fixture := newInteractionFixture(t, harness, interactionTarget(t), startInteractionMock(t))
        // Exercise the public API and assert the behavior.
    })
}
```

There is no supported-harness allowlist for individual cases. When a behavior
cannot run on a harness, call `t.Skip` inside that harness's subtest and explain
the limitation. Use explicit harness names so a newly added harness runs by
default. Missing Harness fixtures, preparation failures, and runtime errors
must fail, not skip. Keep genuinely harness-specific features (native tool
events, SDK tracing, kagent compaction) in separate tests.

Current explicit gaps are structured output outside kagent and the Codex
shared-subagent model fixture. These gaps appear as skips in verbose/JSON test output, including in CI.

Run one behavior across all harnesses, or select one harness for debugging:

```bash
go test ./core/test/e2e -run '^TestSessionInteraction$' -v -count=1
go test ./core/test/e2e -run '^TestSessionInteraction$/^codex$' -v -count=1
```

Run these commands from `go/` with `KUBECONFIG` pointing to the test Kind cluster
and `KAGENT_E2E_API_URL` set. The existing CI E2E command runs the whole matrix
without an additional flag. Both runners allow 30 minutes and finish the matrix
after a failure so all harness results are visible. Independent harness subtests
run in parallel, sharing the suite's `-parallel` budget. Each case owns its mocks,
configuration, Sessions, and cleanup; installed Harnesses are read-only fixtures.
Push notification cases also share that budget, including their streaming and
unary variants. Tests that replace controllers or change deployment settings
are exclusive (see [Suite partition](#suite-partition)) so they cannot disrupt
independent scenarios. CI uses
one-second controller startup/readiness probes to avoid waiting for the default
probe intervals after each restart, with a 60-second startup failure budget.
The CI job uses an eight-vCPU runner with four concurrent scenarios by default
and a 2 GiB memory limit for atelet during parallel snapshot operations.
The inline/referenced configuration matrix also runs its configuration cases in
parallel. Steps that share a Session, such as the CLI output-format subtests,
remain sequential within each harness.

Send helpers retry only the gateway's explicit `KAGENT_SEND_NOT_ACCEPTED`
rejection, preserving the request identity. Streaming helpers also inspect the
first receive: gRPC can open a stream successfully and report rejection in its
trailers. Once any event arrives, errors fail the test without resending input.
Generic transport failures are never retried because they may hide accepted work.

Independent sandbox scenarios, opaque BYO invocation, and completed-chat trace
checks also run in parallel. Trace cases share the receiver but select spans by
their own trace IDs; the receiver is cleared once before starting those cases.

Controller restart cases are exclusive: they run one at a time on their own
cluster.
The scheduled-run restart test starts all selected harness executions before one
shared controller restart, then releases their model responses and checks recovery
in parallel. Each harness retains its own Session, task, and prompt-count assertions.

Each gRPC fixture calls `grpc.health.v1.Health/Check` on its own connection before
creating resources and requires a `SERVING` response. The read-only probe waits up
to one minute for transport readiness, including retries of failed dials after
controller rollouts. Subsequent calls keep their normal failure and retry behavior;
fixture setup does not retry mutations or suppress errors returned by the server.

CI runs four concurrent scenarios on four Substrate worker pods. Substrate
v0.4.0-alpha1 enables multiple actors per worker by default (`--max-actors=1000`),
so test concurrency is no longer limited to the worker count. A scenario may need
multiple actors for subagents or template preparation; four scenarios is not a
four-actor cap. Parallel harness subtests share the same `-parallel` budget as
other scenarios; they do not multiply it. Controller restart tests run in the
exclusive shard, away from parallel scenarios.

## Suite partition

Every top-level test is in exactly one of two shards, decided by its name:

| Shard | Tests | Selected with | CI check |
| --- | --- | --- | --- |
| concurrent | begin with `t.Parallel()` | `-skip '^TestExclusive'` | `test-e2e (<sandbox class>)` |
| exclusive | named `TestExclusive…`, in `exclusive_*_test.go`, never call `t.Parallel()` | `-run '^TestExclusive'` | `test-e2e-exclusive (<sandbox class>)` |

CI gives each shard its own Kind cluster, so the exclusive tests no longer hold
up the concurrent ones. Exclusive tests live in `exclusive_*_test.go` files,
which hold no concurrent tests; helpers they share with concurrent tests stay
in the feature's own file. Name a test `TestExclusive…` only when it needs the
cluster or the test process to itself, and say why in its comment: it restarts
or reconfigures the controller, deletes worker pods, rotates shared Secrets,
walks cluster-wide inventory, measures latency without retries, or changes
process globals such as the environment. Everything else owns its fixtures and
begins with `t.Parallel()`. Harness subtests of an exclusive test may still run
in parallel with each other.

`TestSuitePartition` parses the package and fails when a top-level test is
neither or both, or is in the wrong kind of file. It needs no cluster:

```bash
go test ./core/test/e2e -run '^TestSuitePartition$' -count=1
```

Without a selection flag, `go test` and `make -C go e2e` run both shards on one
cluster: exclusive tests first, one at a time, then the rest in parallel. Pass
a selection through `E2E_FLAGS`, for example
`make -C go e2e E2E_FLAGS='-skip=^TestExclusive'`.

CI runs separate gVisor and Cloud Hypervisor jobs in parallel on Blacksmith.
The Cloud Hypervisor job first checks that `/dev/kvm` can create a VM, then
mounts it into Kind and installs Substrate's pinned microVM assets and
`SandboxConfig`. A runner without nested KVM fails that job before image builds.
Each job uploads its own `e2e-logs-<sandbox class>-<shard>` artifact, such as
`e2e-logs-gvisor-concurrent` or `e2e-logs-microvm-exclusive`.

The same setup is available locally:
`KIND_SANDBOX_CLASS=microvm make create-kind-cluster` checks KVM and mounts it
into the Kind node. After installing Substrate, run
`SUBSTRATE_VERSION=0.0.0-alpha.20261222-818c7c082 bash scripts/kind/setup-microvm.sh`.
It fetches the matching Substrate release and runs
`ate-setup deploy sandboxconfig --sandbox-classes=microvm`. The installer assembles
and verifies the assets, uploads them to RustFS, and applies the SandboxConfig.
Its outputs are cached under `.cache/substrate/microvm-assets/`.

To compare four versus eight on the same revision and runner, manually dispatch
the CI workflow with `e2e_parallel` set to `4` or `8`. Compare the `Run e2e tests`
step duration and failures over repeated runs; doubling concurrency does not
guarantee a speedup on the four-vCPU runner. Locally, use
`make -C go e2e E2E_PARALLEL=8` (the local default remains two).

CI uploads a log artifact per runtime and shard with test output, the final controller's logs,
and worker/Substrate logs streamed during the suite. Use it to investigate an
earlier timeout: subsequent actor activity can displace the failure from the
200-line tails printed at the end of the job.

Substrate selects randomly among workers with room, rather than preferring the
fullest worker. Worker CPU/memory limits can be set through
`substrateWorkerPool.template.resources`, but agent ActorTemplates currently omit
resource limits, so these do not provide a per-agent packing budget. Standalone
sandbox actors do declare limits. Resource-based packing for agents first needs
measured actor sizes and limits in the runtime configuration; it is not needed to
use the existing multi-actor workers for this concurrency trial.

Render the lifecycle fixtures with the digest-pinned runtime image built for
the test, then run the lifecycle test:

On Kind, install Substrate with the atelet registry rewrite used by its Kind
overlay:

```yaml
atelet:
  extraArgs:
    - --localhost-registry-replacement=kind-registry:5000
```

```bash
KAGENT_E2E_RUNTIME_IMAGE=<registry>/kagent-dev/kagent/golang-adk@sha256:<digest> \
KAGENT_E2E_BYO_IMAGE=<registry>/kagent-dev/kagent/byo-a2a@sha256:<digest> \
KAGENT_E2E_CLAUDE_IMAGE=<registry>/kagent-dev/kagent/claude-harness@sha256:<digest> \
KAGENT_E2E_CODEX_IMAGE=<registry>/kagent-dev/kagent/codex-harness@sha256:<digest> \
  envsubst < go/core/test/e2e/manifests/lifecycle.yaml.tmpl | kubectl apply -f -
KAGENT_E2E_API_URL=http://<controller-address>:8083 make -C go e2e
```

`TestSessionInteraction` starts the deterministic mock LLM on the test
host and translates its listener to the host address reachable from the
cluster (`172.17.0.1` on Linux and `host.docker.internal` on macOS). Set
`KAGENT_E2E_LOCAL_HOST` when the cluster uses a different host address.

Substrate policies require DNS names and explicit protocols and ports.
The mocks use full Kubernetes Service names. Substrate alpha3 returns NXDOMAIN
for denied search-expanded names, so musl-based native clients can resolve the
allowed hostname without trailing dots or worker DNS overrides.

`TestSessionEgressDeniesUnconfiguredDestination` first proves the redirect
destination works when configured, then verifies that an unconfigured redirect
fails without reaching it. The denied call must reach FAILED within 30 seconds,
with exactly one model request and no access to the denied destination.
The lifecycle and tracing Harness fixtures set the hidden, test-only environment
variables `KAGENT_TEST_CODEX_DISABLE_RETRIES=true` and
`KAGENT_TEST_CLAUDE_DISABLE_RETRIES=true` for their respective adapters. These
disable Codex's OpenAI-compatible request/stream retries and set Claude's native
`CLAUDE_CODE_MAX_RETRIES=0`. Unset, empty, or false preserves native retry defaults;
Codex's unbounded connection retries remain disabled in production and tests.
The DNS fix allows service resolution, but the patched-worker experiment still
retried denied requests for 28 seconds in Codex and 177 seconds in Claude.
TODO: REMOVE these switches and revisit the one-request assertion and deadline
when denial handling permits native retries in tests (see
[substrate#2663](https://github.com/agent-substrate/substrate/issues/2663)).

For tracing, configure the controller's `telemetry` and `runtimeDefaults.telemetry`
OTLP endpoints as `http://e2e-otlp.kagent.svc.cluster.local:14317` and apply
`manifests/tracing.yaml.tmpl` with `KAGENT_E2E_LOCAL_HOST` set to the test host's
reachable IPv4 address. Its Service and EndpointSlice route to the receiver.
`TestMCPInteraction` starts `mockmcp` on the same reachable host, registers it
as a `RemoteMCPServer`, and verifies an actual `tools/call` request.

`TestSessionContextCompaction` clones the `kagent` Harness into one whose
`spec.kagent.compaction` fires a sliding window after two turns, with a
dedicated summarizer `ModelConfig` pointing at the same mock LLM behind a
recording proxy. It checks that the runtime calls the summarizer model once,
and that the third turn's model request carries the summary instead of the
compacted turns.

`TestOpaqueBYOAgentInteraction` uses the fixture built by `make build-byo-a2a`;
`TestMCPInteraction/byo-adk` runs the Go ADK image through the BYO adapter.

The `TestMCPSessionInteraction`, `TestMCPAskUserContinuation`, and
`TestMCPCancelTask` cases exercise the controller's public `/mcp` endpoint on
port 8083, including MCP Tasks polling, synchronous fallback, A2A task identity,
input continuation, and cancellation.

`mocks/` contains the deterministic LLM responses used by interaction tests.
The MCP tool-call responses, which the upgrade scenario also uses, are in
[`../e2efixture/mocks`](../e2efixture/mocks) with the shared fixtures.

`TestOCISkillsSurviveSuspension` publishes a tiny skill image to the local
registry named by `KAGENT_E2E_RUNTIME_IMAGE`. It exercises golden preparation,
standalone and selected plugin skills, executable file modes, and execution
after suspend/resume across the harness matrix. It checks discovery metadata,
then uses Go ADK's `load_skill`, Claude's `Skill`, or Codex's `shell_command` to
load each `SKILL.md` before execution. Assertions require fresh instructions and
script output to reach the model in both turns, and unselected skills must be
absent. The deterministic model verifies runtime wiring, not real-model skill
selection quality. The registry must accept pushes from the test runner and be
reachable by Substrate workers through their existing registry rewrite.
Private-registry credentials are not required.

`TestSessionEgressPolicyUpdatesLiveActors` loads the same OCI skill and runs
the same HTTP probe script through each harness's shell tool. During a single
active invocation, it adds a policy reference and revokes the destination,
checking actual script output and destination requests without replacing the
actor. It also checks that deleting a policy while suspended revokes access
after resume and in a checkpoint fork. Runtime configuration stays on the same
prepared revision. New sessions continue using that revision with current grants
even when a policy cannot resolve. `TestSandboxEgressPolicyUpdatesLiveActor` exercises live
grant, revocation, and resume through the standalone sandbox process API.
`TestSandboxEgressPolicyPassesTLSThrough` grants a `tlsPassthrough` entry to a
destination whose certificate only the probe trusts, so a request that arrives
was not decrypted by the gateway. From a sandbox it checks that the request is
denied, then served, that a policy intercepting the same host and port reports
`EgressGrantConflict` without breaking the passthrough, and that revocation
denies again.

`TestEgressPolicyTokenExchangeFailsClosed` checks that a token exchange rule
reaches the egress gateway and that a request is not forwarded when the
exchange fails. `TestEgressPolicyTokenExchange` covers a successful exchange:
it serves a token endpoint and checks the exchange request the endpoint receives
and that the destination gets the exchanged token. `TestModelTokenExchange` and
`TestMCPTokenExchange` check the same for `ModelConfig.spec.tokenExchange` and
`RemoteMCPServer.spec.tokenExchange` on every harness: the model or MCP server
receives the exchanged token, and the exchange presents the Actor's own JWT.

The egress gateway reads its token endpoint roots only at startup, so the suite
prepares one CA before any test runs. `TestMain` keeps the CA in the
`e2e-token-exchange-ca` Secret, publishes its certificate in the
`atenet-token-exchange-ca` ClusterTrustBundle that the Substrate chart mounts
into the gateway, and restarts the gateway once. Later runs against the same
cluster reuse the stored CA and do not restart it. Tests sign a certificate for
their own endpoint with `suiteTokenExchangeCA`. The setup runs only when
`KAGENT_E2E_API_URL` is set.

`TestSessionUpgrade` edits an AgentTemplate's system prompt after a Session's
first turn, waits for the Session to report the new revision as available, and
upgrades it. It checks that the Session keeps its Actor on the new revision's
template, and its mock model answers the next turn only when the request carries
both the new prompt and the answer from before the upgrade.

`TestEgressPolicyCredentialDelivery` runs the same skill on every harness against
an HTTP server that rejects requests unless both Authorization (with a Bearer
prefix) and X-API-Key (without a prefix) match the Secret. The script has only
inert placeholders. The test and its harness subtests run in parallel. Actor
identity, policy checks, and credential injection use the normal Substrate path.

`TestRuntimeActorJWTAuthentication` exercises TaskStore persistence through
Substrate's Actor JWT injection on every harness, then verifies that direct
calls with unsigned identity headers, public credentials, or an uninjected
placeholder are rejected. The checkpoint and suspension tests also exercise
authentication after the runtime's projected identity changes.

`TestSessionHTTPInteraction` discovers an Agent's Agent Card, invokes
the advertised JSON-RPC interface, streams a second turn, and checks task
persistence across HTTP and gRPC. `TestSessionHTTPResubscribeAndCancel`
subscribes to an active HTTP task and verifies cancellation on both SSE streams.
Both cases run across the harness matrix without a session routing header.

For local interaction debugging, start any retained response fixture from the
`go` directory:

```bash
go run ./core/hack/mockllm invoke_agent.json
```

Pending-input coverage waits for a suspended Actor and a verified durable VOLUMES
snapshot before approval, denial, cancellation, and native ask-user responses.
The approval matrix asserts one MCP execution on approval and none on denial or
cancellation; native question continuations preserve the task and context IDs.

`TestExclusiveSubstrateInventoryPagination` verifies Kagent continuation tokens against the
real ate-api by requesting one row per page. It creates and cleans up two Sessions
and checks both global and scoped Actor listings, then traverses worker pages.
The test requires at least two registered Substrate workers (CI provisions four);
missing worker capacity fails the test rather than skipping continuation coverage.
There are no retries around list calls, so a Substrate token-format change fails
on continuation. Run with `KAGENT_E2E_API_URL` and the normal kagent harness fixture
configured, using `go test ./core/test/e2e -run '^TestExclusiveSubstrateInventoryPagination$'`.

`TestSessionWorkspaceSource` prepares a pinned HTTPS repository through golden
egress for Go ADK, Codex, and Claude. It verifies first-turn files, a bounded
`depth`, native instruction discovery, independent Session copies, checkpoint
forks, and restoration after the source credential becomes invalid. One Go ADK case
exercises bad-credential recovery through the shared golden retry controller; the other harnesses avoid
repeating the same startup timeout. `TestSandboxWorkspaceSource` covers the
separate SandboxTemplate preparation path, full history with `depth: 0`, runtime
Git grant isolation, and persistent edits across suspend/resume. Both run in the normal backend matrix.
Current Substrate workers can consume the four-minute wakeup probe after an
early Git failure, so compare failure detection separately from retry backoff.
