# Configuration and Compilation

## Public configuration

`Harness` describes how to run a class of agents. It selects exactly one runtime
variant—kagent, Codex, Claude, or BYO—and contains workload image/command/args,
literal environment values, Linux capabilities, runtime CPU and memory limits,
WorkerPool configuration, and snapshot location.
Harness has no status subresource; compilation and runtime readiness are reported
on each Agent that selects it.

`AgentTemplate` describes what the agent does. It contains model configuration,
description and prompt, MCP tool bindings, skills, plugins, toolchains, and Shared
subagent bindings (`tools[].subAgent`). Model configuration may be omitted for BYO images;
Agent compilation rejects managed harness combinations without one.

`Agent` pairs one template and one Harness. The required `template` field selects
either `inline` for a complete embedded spec or `ref` for a local AgentTemplate.
The required `harnessRef` selects a Harness in the Agent's namespace; Harness
configuration cannot be embedded in an Agent. `harnessRef` and the type of a
Harness (`kagent`, `codex`, `claude`, or `byo`) are immutable, so every revision
of an Agent runs on the same kind of harness and an existing Session can be
[upgraded](runtime-and-lifecycle.md#upgrading-a-session-to-a-newer-revision) to
any of them. This boundary lets platform owners
manage runtime policy independently from Agent authors. Inline template specs are
complete values, not overrides. References, including those inside inline specs,
resolve in the Agent's namespace. The reusable resources have no binding to each other. Child templates are selected
with `tools[].subAgent.templateRef` and compile under the parent Agent's Harness.
Each subagent requires `templateRef` and shares the parent's runtime and Harness.
Dedicated `agentRef` bindings are deferred and are not part of the served API.

The resource boundary does not grant authorization by itself. Kubernetes RBAC
controls who may create or update Harnesses; admission policy is required when
Agent authors must also be restricted to an allowlist of Harness references.

All three are `api.kagent.dev/v1alpha3` Kubernetes resources. Infrastructure-derived
values such as runtime addresses and inferred egress do not belong in the public
API.

The `api.kagent.dev` group keeps these definitions separate from legacy
`kagent.dev` resources, including the old `Agent`. `ModelConfig`,
`ModelProviderConfig`, and `RemoteMCPServer` use the new group too. Examples
assume a fresh installation and use `kubectl get agent`. If both agent APIs are
installed, use a qualified resource name such as
`kubectl get agents.api.kagent.dev` to select this API.

### Model streaming

For model endpoints that do not support streaming, set `spec.stream: false` on
the root agent's `ModelConfig`:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata:
  name: non-streaming
  namespace: kagent
spec:
  provider: OpenAI
  model: example-model
  stream: false
  openAI:
    baseUrl: https://models.example.com/v1
```

The kagent harness uses this setting for LLM calls, including OpenAI Chat
Completions and Responses. Omitted or `true` keeps streaming enabled. The root
runner's streaming mode also applies to its shared subagents. Changes prepare a
new revision; create a new Session to use it. A2A task events remain streamable
when model streaming is disabled. This setting does not configure
the Codex or Claude harnesses.

### Codex reasoning effort

For an OpenAI ModelConfig on the Codex harness, set
`spec.openAI.reasoningEffort` with `spec.openAI.apiFormat: responses`. Codex
uses the selected model's default effort when the field is omitted. Supported
effort levels depend on the model. Shared Codex agents must use the same
provider configuration as the root, including this setting.

### Default Harnesses

`kagent install` creates the release WorkerPool and three Harnesses in the
release namespace: `kagent-default`, `codex-default`, and `claude-default`. Each
selects its runtime, references the release WorkerPool, uses the snapshot
location of Substrate's bundled object store, and omits `workload` so the release
image is selected. Agents in that namespace can reference them without
platform-specific values. They are ordinary Harnesses owned by the Helm release;
the controller does not create or special-case them.

The chart renders them only when `harnesses.enabled` is true. Its values
choose the snapshot location and disable individual runtimes. Because
`harnessRef` is namespace-local, Agents in other namespaces still need a Harness
in their own namespace.

The chart's default OpenAI ModelConfig sets `openAI.apiFormat: responses`. Codex
requires the Responses API, and the kagent runtime supports it, so one default
model serves both default Harnesses.

### Harness images and workload overrides

For built-in kagent, Claude, and Codex Harnesses, the whole `workload` block is
optional. Omit it to select the matching release image provided by the installed
chart. BYO requires an explicit image and command; all images must be digest-pinned.

Release image builds run independently. Each runtime build publishes its final
multi-platform index digest as a workflow artifact. `make helm-release` requires
`RUNTIME_IMAGE_METADATA_DIR` and validates the three runtime digests before
assembling `files/builtin-harness-images.json` in a temporary copy of the charts.
It packages the charts there and copies the completed archives into `dist`;
chart sources and any previous artifacts are preserved if packaging fails.
`make helm-publish` depends on this target. The chart supplies
the defaults through `harnessImages` in the mounted controller configuration file.
The controller validates configured images as digest-pinned references and checks
the catalog's nonempty release against its own version.
Neither controller builds nor compilation perform registry lookups.

For development, `make build` records published runtime digests in
`build/runtime-images`. Docker uses Buildx metadata; Podman records the digest
from its push. `make helm-dev` consumes those existing build outputs and writes an
ignored catalog into the source chart before packaging. Missing metadata reports
which images need building; chart preparation and dry runs never build or push images. Both
`make helm-install-provider` and `make kagent-cli-deploy` use this target, so the
charts they install contain the local image defaults. Image references follow
`GOLANG_ADK_IMG`, `CLAUDE_HARNESS_IMG`, and `CODEX_HARNESS_IMG`, including custom
registries and repositories.

Local installations can override individual defaults with
`config.harnessImages`; `global.imageRegistry` rewrites both packaged defaults
and explicit overrides.

The outer compiler sets the selected image on the compiled revision before hashing
it. Adapters receive the requested Harness spec; provenance records that spec
without injected defaults. A missing or invalid
selected image reports `Compatible=False`; unused defaults do not need to be
configured. `Agent.status.workloadImage` reports the image of the desired compiled
revision and clears when compilation fails. Existing Sessions retain their
prepared revisions. Changing a release default prepares a new revision for Agents
using that default; explicit image overrides are independent of catalog changes.
The Harness API's `workloadImage` represents the explicit override and is empty
when the release default is selected. The Harness list displays “Release default”
for this case; Agent status reports the actual selected image.

Default selection does not inspect or validate the CLI version inside an override.

The kagent compiler preserves explicit `spec.workload.command` and
`spec.workload.args` in the runtime revision and generated ActorTemplate,
regardless of the runtime image's implementation language. Omitted overrides
remain unset. BYO harnesses require `command`. Claude and Codex harnesses do
not honor either field, so Harness admission rejects them there rather than
silently starting the image entrypoint.

For example, this Harness excerpt selects debug logging for the Go ADK image
without changing the AgentTemplate:

```yaml
spec:
  kagent: {}
  workload:
    command: ["/app"]
    args: ["--log-level", "debug"]
```

Command and argument changes participate in revision identity. They affect newly
prepared revisions, not existing Sessions pinned to an older revision.

### Toolchains

An AgentTemplate's `spec.toolchains` lists digest-pinned OCI images whose
contents the controller mounts read-only next to the runtime image, for every
runtime variant. Each entry is one Substrate image volume mounted at
`/opt/kagent/tools/<name>`:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: AgentTemplate
spec:
  systemPrompt: Fix failing Go tests.
  toolchains:
    - name: go
      oci: registry.example.com/tools/go@sha256:...
    - name: gh
      oci: registry.example.com/tools/gh@sha256:...
```

An Agent gets the toolchains of its template, inline or referenced, and of
every Shared subagent template, which runs in the same runtime. The root's
entries come first, then each subagent's in binding order. An entry repeated
with the same image is mounted once; the same name with two different images
is a validation error, since one name has one mount.

The controller sets `KAGENT_TOOL_PATHS` to the colon-joined
`/opt/kagent/tools/<name>/bin` directories in that order. It never sets `PATH`,
because a template `PATH` would replace the image's. Each managed runtime
appends the listed directories to its own `PATH` at start, so the image's
binaries always win: the Claude and Codex harnesses extend the environment of
the CLI they spawn, the Go ADK extends its process environment before the
`bash` tool and stdio MCP servers inherit it, and the Python ADK extends
`os.environ` when `kagent-adk` starts (its `bash` tool still puts the venv
first). `KAGENT_TOOL_PATHS` is reserved; a Harness `spec.env` entry of that
name is rejected.

An image may ship any number of binaries in its `bin/`. `PATH` resolves
conflicts: a binary the runtime image already ships is never shadowed by a
toolchain, and when two toolchains ship the same binary the earlier entry
wins. Nothing reports a shadowed binary.

Toolchains follow the same rules as every other image in the API: the
reference carries a sha256 digest and the controller resolves no tags. Keeping
a digest current is the job of whatever writes the template. A change prepares
a new revision; running Sessions keep theirs. Each entry costs one of
Substrate's 32 volume and 32 mount slots, shared with skill images, and a
non-empty list costs one of its 32 environment entries. Substrate pulls
toolchain images with the node's image credential provider, the same path as
the runtime image.

A toolchain image is a plain filesystem: it ships its files under one prefix
with the executables in `bin/`, its entrypoint is never run, and the mount is
read-only. Binaries must be static or self-contained for the runtime image
they are mounted into: the built-in Claude, Codex, and Go ADK images are
Alpine (musl), the Python ADK image is Debian (glibc). The template does not
name a Harness, so this fit is checked by whoever pairs them in an Agent.

Toolchains reach the runtime container only. A sandbox guest runs in its own
tools image and does not see them.

## Prepared revision pipeline

The controller compiles each Agent through one pipeline:

```mermaid
flowchart TD
    A[Agent] --> T[template: inline or ref]
    A --> H[harnessRef]
    T --> RESOLVE[resolve template tree and references]
    H --> RESOLVE
    RESOLVE --> INPUTS[build explicit inputs]
    INPUTS --> REGISTRY{runtime type}
    REGISTRY --> K[kagent compiler]
    REGISTRY --> X[Codex compiler]
    REGISTRY --> C[Claude compiler]
    REGISTRY --> B[BYO compiler]
    K --> POOL[resolve WorkerPool sandbox class]
    X --> POOL
    C --> POOL
    B --> POOL
    POOL --> REV[immutable revision and digest]
    POOL -->|error| STATUS
    REV --> ATE[ate-api ActorTemplate]
    ATE --> BUNDLE[persist revision, template UID and bootstrap bundle]
    BUNDLE --> GOLDEN[golden snapshot]
    GOLDEN -->|ready| LATEST[latest successful revision]
    RESOLVE -->|error| STATUS[Agent status]
    ATE -->|error| STATUS
```

1. Resolve the template tree and referenced Kubernetes objects.
2. Build explicit, harness-independent inputs.
3. Select the harness compiler from the runtime-type registration map.
4. Produce an immutable revision containing workload, configuration, Agent Card,
   capacity, snapshot, provenance, and inferred egress inputs.
5. Resolve the Harness's WorkerPool sandbox class, hash the revision, and build
   its immutable bootstrap bundle.
6. Apply the ate-api ActorTemplate, then atomically record its observed identity
   and bootstrap bundle.
7. Let the golden runtime bootstrap its configuration and wait for its snapshot
   to become ready.
8. Advance the Agent's latest-successful pointer.

[Creating an Agent](agent-creation.md) traces these steps, including the SQL and
gRPC calls each one makes.

Agent owns readiness, warnings, the desired revision, and the latest successful
revision. AgentTemplate is shared context with no runtime status. Child template
references are resolved under the root Agent's Harness; they do not require
separate Agents or matching Harness references.

A failed compile or apply retains the previous successful revision, which
remains available for fresh Sessions during pending or failed edits. Initial
creation requires a successful revision. Existing Sessions and creation retries
keep their pinned revision until a caller
[upgrades the Session](runtime-and-lifecycle.md#upgrading-a-session-to-a-newer-revision).
Explicit egress grants use current policies
independently of runtime preparation.

Harness compilers only translate inputs. The controller and Substrate adapter own
application and readiness. The central entry points are
[`translator/compiler.go`](../../go/core/internal/translator/compiler.go) and
[`controller/reconciler.go`](../../go/core/internal/controller/reconciler.go).

Reconciliation and runtime-observation collections compare ActorTemplates and
nested revision Agent Cards with protobuf semantic equality. Lazy protobuf
reflection and size caches are not state changes and must not be inspected by
KRT's reflection-based comparison. Other fields retain their existing equality
semantics.

The compilation graph publishes a target only when the revision, its digest,
and the desired ActorTemplate have all been built successfully. Compilation
diagnostics remain separate from runtime preparation failures. When compilation
fails, `desiredRevision` is empty in status and the persisted desired edge is
cleared; an unresolved request is never represented as a runtime digest. The
last successful revision remains available, while abandoned preparations can
be collected and cannot become the latest successful revision through a delayed
completion.

### Configuration delivery

Each prepared revision owns an immutable bootstrap bundle in PostgreSQL containing
its compiled configuration and rendered Agent Card. Their combined limit is
256 KiB of UTF-8 bytes, including shared subagents; oversized bundles are rejected
before compute creation.

The ActorTemplate carries a small `KAGENT_BOOTSTRAP_JSON` descriptor with the
control-plane URL, revision, format version, and bundle digest. The URL and
bootstrap version participate in revision identity; changing the URL creates new
revisions and golden snapshots for affected agents. The controller creates the
template, then atomically records its identity and publishes the bundle.
The bootstrap service returns only the bundle bound to the authenticated actor's
template. Golden initialization presents a separate `kagent-bootstrap` JWT
audience, which requires no Session and grants no user, TaskStore, or Memory
authority. The service also accepts the runtime audience, the only one normal
Session egress mints, so an upgraded Session can fetch its new revision's bundle.

During golden initialization, the runtime fetches and verifies the bundle, then
atomically saves it at `/data/kagent/bootstrap/bundle.pb` before becoming ready.
Transient failures, including a pending template binding, retry within the startup
deadline. New Sessions and forks inherit the saved bundle through snapshots;
process restarts and volume restores load it without contacting bootstrap.
A corrupt bundle fails startup. An intact saved bundle of another revision means
the Session was upgraded: the runtime fetches the bundle of its current template
and replaces the saved one atomically. Existing Sessions otherwise keep their
pinned configuration after Agent edits. Bundles are collected with their revisions once
sources, runtimes, and checkpoints no longer retain them.

Go ADK, Python ADK, Codex, Claude, and supported BYO images use this contract.
Credentials and actor identity retain their separate delivery paths. Golden
egress allows the control-plane origin with bootstrap authority; normal Session
egress uses runtime authority.

Managed startup explicitly materializes the bootstrap bundle before loading files.
File loaders (`KAgentConfig.from_file()` in Python and `LoadAgentConfigs` in Go)
only read and validate files, so standalone callers can supply configuration on disk.
Python BYO entry points call `materialize_from_bootstrap("/config")` from `kagent.core`
before loading their configuration.

Bootstrap requires matching controller and runtime images; older runtimes that
expect configuration in environment variables cannot consume the descriptor.

### WorkerPool sandbox selection

For every harness type, the controller resolves `spec.substrate.workerPoolRef`
in the Agent namespace unless the reference names another namespace (see
below). Substrate v1.0.0 chooses the sandbox runtime from
the selected WorkerPool's `spec.sandboxClasses[]` and `configRef`; ActorTemplates
no longer specify a SandboxConfig. Operators must install the referenced
cluster-scoped SandboxConfig and provision compatible workers and runtime assets.
Selecting `microvm` does not install those prerequisites or configure a Kubernetes
RuntimeClass. The standard configurations are `gvisor-default` and `microvm`.

The central compiler also resolves each runtime's CPU and memory limits into the
agent revision. `Harness.spec.resources.cpu` and `Harness.spec.resources.memory`
override the operator-owned `runtimeDefaults.cpu` and `runtimeDefaults.memory`
independently; an omitted limit uses the default, and admission rejects a
non-positive one. Both limits are required by Substrate, default to 1 CPU and
1 GiB, and participate in the digest, so changing a Harness limit prepares a new
revision for its Agents while existing Sessions keep their pinned one. The Substrate
adapter validates their quantities and emits ActorTemplate limits in CPU
millicores and memory bytes for every harness, rounding positive fractions up
to the next unit. Standalone sandbox limits remain under `sandboxes` configuration.

`Harness.spec.securityContext.capabilities` adds and drops Linux capabilities
for the runtime container, with the fields of a Kubernetes container's
`securityContext.capabilities`:

```yaml
spec:
  securityContext:
    capabilities:
      add: [SETUID, SETGID]
```

Admission accepts in `add` only the names Substrate allows a container to add,
and refuses a repeated name or more than 64 names in either list, so a Harness
with such a list is rejected when it is applied.

The central compiler copies both lists into the revision, sorted and without
repeats, so they participate in the digest and their order does not. A Harness
without the field compiles to the revision it had before. Substrate applies
`drop` first, then `add`, to the container's default set; `drop: [ALL]` with an
`add` list gives exactly that list.

What the runtime's process holds depends on the user its image runs as.
Substrate writes the resulting capabilities into the container's bounding,
effective and permitted sets. A process that runs as root, as a BYO image or a
`workload.image` override may, therefore holds them itself: adding
`DAC_OVERRIDE` or `SYS_CHROOT` gives that process the capability directly.

The built-in runtimes run as a non-root user, so their process holds none of
them. For it the capabilities are the bounding set: what a setuid-root program
it starts can gain. Adding `SETUID` and `SETGID` is what lets `newuidmap` and
`newgidmap` work, which a rootless container engine needs. This non-root
behaviour was verified on the gVisor sandbox class only.

Harness and SandboxTemplate snapshot locations require Substrate's
`PerTemplateSnapshotLocation` preview gate; configuration bootstrap requires
`GoldenEgressPolicy`. The CLI installer enables both. Direct Substrate
installations must include both in their Helm `preview` list. The Substrate
client opts ActorTemplate creation requests into preview features.

A missing WorkerPool reports `WorkerPoolNotFound`; an unsupported class reports
`RevisionInvalid`. Neither produces a desired ActorTemplate. WorkerPool updates
are tracked through KRT and recompute the desired revision.
Empty and explicit `gvisor` hash the explicit `gvisor`
class; both sandbox classes participate in the digest, so a prepared MicroVM runtime
cannot be confused with a gVisor revision. Returning to gVisor restores the
original digest. Existing Sessions remain pinned to their revisions, but the
WorkerPool owns runtime selection. Use a separate pool when existing revisions
must keep using the previous runtime.

Generated ActorTemplates select workers with both `kagent.dev/worker-pool-name`
and `kagent.dev/worker-pool-namespace`. The labels identify the referenced pool's
name and namespace. The Helm chart sets both labels on the pool it creates, and
externally managed pools must carry both. Substrate matches worker labels without
checking them against the pool's namespace. Placement therefore stays within a
namespace only while every pool's labels name the pool's own namespace.

#### WorkerPools in another namespace

Workers run with more privileges than Pod Security `baseline` allows, so an
operator may keep them in a separate `privileged` namespace while Agents stay in
`baseline` namespaces. `workerPoolRef.namespace` on a Harness or SandboxTemplate
names such a pool. The controller does not restrict the reference. Unlike
[shared models and MCP servers](cross-namespace-references.md#target-controlled-access),
WorkerPools belong to Substrate and have no `spec.allowedNamespaces`. A Harness or
SandboxTemplate is platform configuration at the same level as the WorkerPool, so
RBAC on those resources decides who can choose a pool. Where tenants write their
own, pin the allowed pools with an admission policy, for example a
ValidatingAdmissionPolicy on `spec.substrate.workerPoolRef`. A pool that does
not exist reports `WorkerPoolNotFound` for Agents and SandboxTemplates.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: runner
  namespace: team-a
spec:
  kagent: {}
  substrate:
    workerPoolRef:
      name: shared
      namespace: kagent-workers
    snapshotPolicy:
      location: gs://ate-snapshots/kagent/
```

Only placement moves: Actors, Sessions and sandboxes stay in the Atespace of the
Agent or SandboxTemplate namespace, and credential-provider policies remain keyed
on that namespace. The pool's namespace participates in the revision digest, so
moving to another pool prepares a new revision, while references without a
namespace keep their digests.

A controller that watches all namespaces finds a pool in any namespace. With
`kubernetes.watchNamespaces` set, it watches WorkerPools only in those
namespaces, so the pool's namespace must be in that list (and in the Helm
chart's `rbac.namespaces`). A pool outside that scope reports
`WorkerPoolNotFound`.

Substrate and persistence failures during preparation report
`Ready=False` with reason `RuntimePreparationFailed`, rather than remaining
silently pending. Status includes a safe error code. Raw backend error messages
are not copied into Kubernetes status. The reconciliation queue owns failure retries,
with exponential backoff from one second to thirty seconds and no operational
attempt budget. It clears the failure after the prerequisite or service recovers.
Periodic polling checks observed templates whose golden snapshots are still
pending and wakes golden retries whose retry time has passed. Observation and
status updates do not bypass backoff; changed desired revisions, unresolved
inputs, and Agent deletion are reconciled immediately. Compilation errors and
immutable template conflicts stop preparation until the desired inputs change.
A golden-snapshot failure is retried instead: the controller deletes the failed
ActorTemplate and recreates it on the persisted schedule described in
[Sandboxes](sandboxes.md#configuration-and-preparation), reporting `Ready=False`
with reason `ActorTemplateRetrying` and only the failure reason in its message.
The one allowlisted detail is an image pull failure for an image that the
ActorTemplate itself names: the message then adds `could not pull image <ref>`.
The reference comes from the template spec, never from the backend text, so
configuration quoted in an error cannot reach status.

ActorTemplate construction checks the size of each emitted environment value
against Substrate's 32,768-character limit. Configuration and Agent Card
payloads use the separate [bootstrap bundle](#configuration-delivery) budget.
The environment-value check counts Unicode code points after JSON encoding,
including its escaping.
ActorTemplate construction checks capabilities again at the Substrate boundary,
and its error names the capability. An added capability must be one Substrate
allows, which admission already enforces for a Harness applied with the current
CRD. A dropped capability is checked for its spelling: upper case, without the
`CAP_` prefix, and at most 64 of them. Whether it is a Linux capability is left
to Substrate.
Oversized values and refused capabilities produce `Compatible=False` with reason
`ActorTemplateInvalid` before any Substrate call. A subsequent `InvalidArgument`
from `CreateActorTemplate` is recorded as a terminal `ActorTemplateRejected`
preparation failure. Its backend message is not copied into status because it
can include rejected configuration values. Changing the desired revision allows
preparation to run again.

This selection does not by itself guarantee full MicroVM lifecycle or
cross-node restore compatibility; those also depend on Substrate, runtime
images, and compatible worker hardware.

## Harness-specific output

### OCI skill delivery

OCI sources in `spec.skills` and `spec.plugins` are digest-pinned container
images. Compilation normalizes each reference and emits both a Substrate image
volume and a runtime source directory. The public `source.oci` and optional
`source.path` fields are unchanged. The directory in the internal runtime
contract replaces the former OCI download reference.

Substrate pulls and mounts the whole image read-only before starting the golden
runtime, and prepares the image volume again when restoring an Actor. It uses
the same worker image cache and registry credential path as workload images.
Private registries therefore use the existing Substrate worker credentials;
kagent neither copies those credentials into agent configuration nor adds
registry destinations to agent egress. Kubernetes pod `imagePullSecrets` alone
do not configure worker-side pulls.

Images shared by standalone skills, plugins, or Go ADK shared subagents produce
one volume per normalized reference, mounted at
`/run/kagent/artifacts/<reference-hash>`. Different repositories remain distinct
even when their digests match. Sorted image inputs participate in revision
identity. Substrate currently limits each ActorTemplate to 32 volumes and each
container to 32 mounts; the three runtime volumes leave room for 29 distinct
skill images. Exceeding that limit fails ActorTemplate construction.

The shared materializer resolves `source.path` within the mounted image and
validates that selected package, including its path, symlink, size, and file-type
constraints. Unrelated files outside the selected package are ignored. It copies
selected standalone and Agent Plugins skills to the harness's existing discovery
directory: `/skills` for Go ADK,
`/data/codex/skills` for Codex, and `/data/generated/claude/.claude/skills` for
Claude. Claude loads these selected skills through a generated `kagent-skills`
plugin passed with `--plugin-dir`; `--add-dir` discovery is disabled by the
harness's `--setting-sources` policy. Unselected Agent Plugins skills are not
installed. Claude-format plugin
roots can use the mounted directory directly. Mounted sources do not use the
download cache or fall back to an in-runtime OCI pull.

Package limits and path/symlink validation still apply. Build skill images from
scratch with just package contents; arbitrary ORAS artifact layouts are not
supported. Existing Git and S3 fetches remain runtime operations and retain
their golden-runtime networking limitations. The Python ADK does not yet consume
the `agent_plugins` runtime contract. BYO images must consume that contract to
load these skills; the Go ADK BYO fixture does so.

### Runtime configuration

- **kagent** emits configuration for the Go or Python ADK, the Harness's memory and context
  compaction policy, Shared native subagents, and the kagent HITL extension.
- **Codex** emits native App Server configuration, OpenAI or Bedrock model setup,
  Streamable HTTP MCP servers, Shared agents, and skills. Codex's own sandbox,
  rule, and skill approval prompts are disabled; MCP tools on a binding with
  `requireApproval` prompt for approval.
- **Claude** emits Anthropic, Bedrock, or Vertex model setup, HTTP/SSE MCP
  servers, Shared agents, and skills.
- **BYO** runs a digest-pinned user image that implements private A2A gRPC and
  `/readyz`, and uses the private TaskStore at `runtime.control_plane_url` for task creation,
  persistence and settlement. The shared Go app and Python runtime builders
  provide this integration. Other images must implement the same TaskStore
  contract; an upstream A2A server with only an in-memory store is insufficient.
  Optional model, prompt, tool, skill, and plugin configuration is
  supplied in the ADK-shaped format when requested. Tool images are mounted
  under `/opt/kagent/tools` and listed in `KAGENT_TOOL_PATHS`; a BYO image
  extends its own `PATH` from that variable.

The kagent and BYO compilers serialize the same `ADKConfig` protobuf
contract from `adk.proto` using ProtoJSON. Go and Python use generated messages;
validation rules live in the schema. Model providers form a required `oneof`,
while a BYO root can omit the model entirely.
`adkconfig.Builder.Build` assembles the agent tree and its model dependencies,
environment, and egress contributions. Harness compilers place that tree under
`agent` and process settings under `runtime` in the top-level `ADKConfig`.
The recursive `ADKAgentConfig` has no runtime field.

The builder compiles the shared agent tree, then applies root runner settings.
Both harnesses receive the durable session URL at `/data/sessions.db`; kagent
also receives its configured memory, compaction, and structured-output policy.
Shared subagents use the root runner's session store and do not receive their
own runtime policy. BYO model configuration remains optional. Supplying the
ADK payload does not make an arbitrary BYO image consume it: the image must
implement the fields it uses and the platform's private runtime contract.

Dedicated agent bindings are not compiled yet.

The Python ADK image's default entrypoint runs a named Python agent module. To
consume the kagent compiler's configuration, set `spec.workload.command` to
`["/.kagent/.venv/bin/kagent-adk", "static"]`.
The compiler sets `runtime.port="80"` for private A2A traffic in both ADKs. Go uses
that port for its shared HTTP/gRPC listener; Python uses it for gRPC and serves its HTTP readiness probe on port 8081.

`spec.kagent.compaction` on the Harness is runtime policy, like `spec.kagent.memory`:
it belongs to the runner that drives the root agent and is not part of the
portable template. The kagent compiler applies it to every root agent the
Harness runs. A summarizer `ModelConfig` other than the agent's own is resolved
from the Harness namespace like the memory model and joins the revision's
credentials, egress, and provenance.

## Explicit Agent examples

For a single agent, inline the template and reference a Harness:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: assistant
  namespace: kagent
spec:
  template:
    inline:
      modelConfig:
        name: default-model-config
      systemPrompt: You are a helpful assistant.
  harnessRef:
    name: kagent-default
```

The referenced ModelConfig and Harness must already exist. `kagent install`
creates both `default-model-config` and `kagent-default`.

To reuse an existing AgentTemplate, replace the inline template with its reference:

```yaml
spec:
  template:
    ref:
      name: shared-context
  harnessRef:
    name: kagent-default
```

Template behavior may be inline or referenced. The Harness is always referenced;
no synthetic Kubernetes object is created for an inline template.

Create a session with `kagent agent session create --agent assistant -n kagent`.
The gRPC create request and ScheduledRun target one `agent` resource reference.
The store selects that Agent's latest successful revision, including while an
edit is pending or failed. Deleting an Agent
retires its definition; sessions and checkpoints retain their pinned revisions.
Recreating the same name creates a new identity and cannot inherit the old
Agent's last successful revision.

Namespace reference policies constrain compilation. Failed resolution preserves
the last successful revision for new sessions; existing sessions remain pinned.

This replaces implicit label selection and the old template/Harness inputs as a
breaking API change. SandboxTemplate hosting configuration is not part of this
change.
