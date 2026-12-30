# Standalone Sandboxes

A `Sandbox` is an owner-scoped scratch environment for running commands and
working with files. Users and agents create one from a `SandboxTemplate`, use
its process and file APIs, and delete it or let its lifetime expire. PostgreSQL
stores its identity and lifecycle; a Substrate Actor runs the guest.

## Relationship to agents

The agent and sandbox APIs have separate configuration and lifecycle ownership:

| Configuration | Runtime resource | Execution interface |
| --- | --- | --- |
| `Agent` pairs an `AgentTemplate` and `Harness` | `Session` | A2A interactions and tasks |
| `SandboxTemplate` defines a tools environment | `Sandbox` | Guest process and file operations |

`Harness` owns agent startup and runtime configuration. `SandboxTemplate` owns
the standalone workload image, environment, WorkerPool reference, and snapshot
policy. Both resources use `RuntimeEnvVar`, `RuntimeSubstratePolicy`, and
`RuntimeSnapshotPolicy` from `go/api/v1alpha3/runtime_types.go` for their shared
configuration. Neither resource references or inherits from the other.

Sessions do not run the sandbox guest. An agent can create an independent Sandbox
through MCP, using the same service as a human caller. Its conversation and the
sandbox's lifetime remain independent. Session task admission, checkpoints, and
automatic quiescence remain governed by the [Session lifecycle](runtime-and-lifecycle.md).

Shared persistence and Substrate lifecycle components implement common
mechanics. Resource-specific services retain authorization, lifecycle policy, and
recovery decisions; there is no public generic runtime-instance API.

## Anthropic Managed Agents

The [optional Anthropic adapter](#enabling-the-anthropic-adapter) polls for
assignments and relays tool calls through the public Kagent gRPC API.
It uses a dedicated schema in the shared PostgreSQL database for assignment
leases, encrypted provider credentials, command handles, and pending results.
The adapter, not the sandbox, connects to Anthropic.

The provider assignment, adapter pod, and sandbox have independent lifetimes.
On pod shutdown, the adapter stops dispatching but does not signal the sandbox
process. The next lease holder reconnects to the same assignment and reads the
result by process ID. Idle suspension affects only sandbox compute; the stream
and heartbeat stay up. A new tool call resumes the sandbox or creates another
if it has expired. If an interruption makes the result unavailable, the
adapter returns a tool error instead of rerunning the command.

If Anthropic's advertised heartbeat TTL elapses without renewal, or a heartbeat
reports `stopped` or returns HTTP 404 or 410, the adapter closes the
event stream and stops dispatching new commands. It has up to 20
seconds to send saved results and report errors for unfinished
calls, in queue order, before releasing its PostgreSQL claim. It records each
error before attempting delivery. If delivery of an earlier result fails,
later calls may be left untouched for the next worker. Before reporting an
error for a running Bash process, the adapter makes a best-effort
attempt to kill it.
If signaling fails, the adapter still sends the error; the process may keep
running until its own command timeout. After a terminal heartbeat response,
the adapter parks the work item until Anthropic offers it again; the session
itself may still be open.

### Enabling the Anthropic adapter

A non-empty `environments` list deploys the adapter; an empty list leaves it
disabled. Add these values to a normal Kagent Helm values file. With `kagent
install`, list the file under `install.kagent.valuesFiles` in your CLI config:

```yaml
experimentalAnthropicSandboxes:
  environments:
    - environmentSecretRef:
        name: anthropic-environment
      sandboxTemplateName: anthropic-bash
```

Create each environment Secret in the Helm release namespace with
`environment-id` (the Anthropic self-hosted environment ID) and
`environment-key` (its environment credential, not an Anthropic API key).
Override the Secret entry names with `environmentSecretRef.idKey` and
`environmentSecretRef.credentialKey`. Each list entry must reference a
distinct Secret and a distinct Anthropic environment ID.

On startup, the controller creates a release-named encryption Secret if it
doesn't already exist. The Secret is not deleted by Helm uninstall. To use
an existing key instead, set `credentialEncryptionSecretRef.name` to a Secret
in the release namespace. The entry named by `credentialEncryptionSecretRef.key`
(default `key`) must contain the base64 encoding of 32 random bytes. Keep the
same key as long as PostgreSQL holds assignments encrypted with it.

Each environment selects one SandboxTemplate, and thus one workload image,
for all its agents. The template namespace defaults to the release namespace;
set `sandboxTemplateNamespace` to use a template in another namespace.

The adapter connects to the release's in-cluster gRPC endpoint and reuses the
existing Kagent PostgreSQL Secret references and roles. In `trusted-proxy`
mode, set `config.server.auth.serviceAccount.authority` (for example,
`kubernetes`). When ServiceAccount authentication is enabled, the worker uses
a dedicated release-named ServiceAccount and a rotating `kagent-invocation`
token verified by the controller via Kubernetes TokenReview. Allow the worker
to reach the private controller listener; keep that traffic on a trusted
network because the chart uses cleartext gRPC. With a custom authorizer, grant
the worker Sandbox operations and read access to its configured
SandboxTemplates. Without ServiceAccount authentication, the adapter works
only in `insecure` mode; sandboxes created as `admin@kagent.dev` do not transfer
to the new identity when you enable ServiceAccount authentication.

The adapter has its own migration track in the configured main Kagent schema.
When the adapter is enabled, Helm sets `config.database.experimentalAnthropicSandboxes`
so the controller applies that track along with core and any other enabled tracks.
The track does not import assignments from earlier development builds. If a
development build already applied the initial migration with unprefixed table
names, use a fresh database for this version.
If you configure PostgreSQL Pod Certificates outside the installer, register
the worker's ServiceAccount with the signer for the read/write login.
If `config.database.skipMigrations` is enabled, apply the track before the
upgrade using the CLI configuration below and the owner connection settings.
The worker uses read/write credentials to check the migration track before polling.
To manage the track with `kagent db migrate`, set
`database.experimentalAnthropicSandboxes: true` in the CLI configuration. Then
`status` lists the `anthropic` track, `down 1 --source anthropic` rolls it
back (deleting the worker journal), and `up` applies it along with the
other registered tracks. The CLI skips this track by default.

## Configuration and preparation

`SandboxTemplate` is a namespaced `api.kagent.dev/v1alpha3` Kubernetes resource.
Creating one prepares a reusable runtime; it does not allocate a user Sandbox.
An optional [workspace source](workspace-sources.md) checks out a repository
before golden readiness. New Sandboxes reuse that prepared commit; restored
Sandboxes retain their own files.
The workload image must be pinned by SHA-256 digest. The template has no startup
command or guest toggle: kagent supplies the guest entrypoint.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: SandboxTemplate
metadata:
  namespace: team-a
  name: scratch
spec:
  workload:
    # Replace with an available tools image and its digest.
    image: registry.example.com/tools@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  env:
    - name: LANG
      value: C.UTF-8
  substrate:
    workerPoolRef:
      name: default
    snapshotPolicy:
      location: s3://example/snapshots/
```

SandboxTemplate preparation uses the shared KRT informer runtime and the same
queue pattern as Agent preparation. A pure collection resolves the WorkerPool in
the template's namespace, or in the namespace that `workerPoolRef.namespace`
names (see [WorkerPools in another namespace](configuration-and-compilation.md#workerpools-in-another-namespace)),
tracks that dependency, and combines its sandbox class
with the template and operator-controlled CPU, memory, and guest-image
settings to compute an immutable revision. WorkerPool changes and deletion
recompute affected templates without waiting for a polling interval.
Credential environment injection and reserved runtime-variable overrides are
rejected during preparation.

```mermaid
flowchart LR
    T[SandboxTemplate] --> P[Prepare immutable inputs]
    W[WorkerPool and operator policy] --> P
    P --> AT[Substrate ActorTemplate]
    AT --> G[Golden snapshot ready]
    G --> R[Latest successful revision]
    R --> S[Sandbox pins revision]
    S --> A[Actor with guest and durable directory]
    C[gRPC or MCP caller] --> API[Sandbox service in apiserver]
    API --> S
    API --> SA[Substrate API]
    SA --> A
    API --> ROU[Atenet router]
    ROU --> A
```

Database, Substrate, finalizer, and status writes run outside KRT transforms in
queued workers. The configured guest digest is an immutable compilation input;
changing it produces a new prepared revision. Only pending preparation and
cleanup work is polled, including recovery from transient failures, except a
golden retry before its retry time (see below).

The controller persists a deletion finalizer before allocating inputs, then
persists the desired revision before backend creation. It publishes a ready
runtime observation only after database persistence succeeds. Observations are
scoped to the revision, so edits and recreated templates cannot inherit stale
readiness. Deletion retires the database preparation before removing the
finalizer, including when deletion starts while the controller is offline.

The controller advances the latest-successful revision only after the golden
snapshot is ready and reports preparation through the template's `Ready`
condition and observed generation. Failed preparation preserves the previous
successful revision, which remains available for fresh creation while edits
are unresolved, pending, or failed. Initial creation requires a successful
revision. Existing Sandboxes and
creation retries retain their revision when a template changes.
Template deletion retires preparation; retained instances continue to
pin the runtime artifacts they need.

A golden build that fails for any reason is rebuilt without a template edit,
because Substrate never works on a template again once it records a golden
error. The controller deletes the failed ActorTemplate by UID and creates it
again after 15 seconds, 1 minute, 4 minutes, then every 10 minutes, each with up
to 20% jitter and no retry cap. The database records the attempt count and when
the build failed, in the same transaction as the revision. The controller
computes the retry time from them, and the jitter comes from the failed
template's UID, so a controller restart keeps the schedule. While a retry waits,
`Ready` is `False` with reason `ActorTemplateRetrying`, and the message names
the retry number, its time and the failure reason. Substrate's full error is
not copied into status, because it can quote configuration. The only detail
added to the reason is `could not pull image <ref>` when the failure is a pull
of an image that the template's own spec names. The controller takes that
reference from the spec, not from the error text. It logs the full error at
WARN once per failed attempt. While the rebuild is pending, the `Preparing`
message names the retry number. A successful build resets the count. The 1-second poll wakes a waiting retry once its retry time passes;
after a failed delete, queue backoff wakes it instead.

Sandbox execution is enabled by default. Lifecycle calls run on the serving API
replica; expiration workers coordinate through PostgreSQL.
Configure `config.sandboxes.guestImage` in Helm with an
`image@sha256:...` reference. The guest image is required for sandbox preparation
and passes unchanged to Substrate. The controller does not resolve tags or
contact image registries.

The remaining `config.sandboxes` settings configure CPU, memory, and default/max
TTL. Helm supplies these through the controller ConfigMap. Defaults are one CPU,
1 GiB memory, a one-hour TTL, and a 24-hour maximum TTL. Activity does not extend
expiration.

Sandboxes have no allowed egress destinations by default. Select same-namespace
[EgressPolicy resources](egress-policies.md) through `SandboxTemplate.spec.egressPolicyRefs`
to grant additional HTTP(S) origins and static gateway credentials. The controller
persists current grants on the source definition; effective policy is merged with
pinned revision access when read.
Policy edits update running and suspended sandboxes without replacing their Actor.
Creation and resume apply that effective policy before execution, without
translating Kubernetes inputs.

## Lifecycle and recovery

`SandboxService` exposes Create, Get, List, Suspend, Resume, and Delete. Creation
requires an authenticated owner, access to the named template, and a stable
request ID. Creation atomically pins the selected revision and expiration.
Concurrent requests use the unique creator/request-ID constraint and read the
winning insert, as Session creation does; there is no per-owner advisory lock or
sandbox count limit. Retrying with the same request ID and identical input returns the
same resource; it cannot allocate another Actor or extend the original lifetime.

Sessions and Sandboxes use the shared `RuntimeState` and `RuntimeOperation`
protobuf enums. State values include `CREATING`, `READY`, `SUSPENDED`, `FAILED`,
`DELETING`, and `DELETED`, with the `RUNTIME_STATE_` prefix. Operations are `NONE`,
`CREATE`, `SUSPEND`, `RESUME`, and `DELETE`, with `RUNTIME_OPERATION_` prefixes.
Clients inspect both fields because lifecycle work may still be pending.

Sandbox lifecycle mutations persist intent and execute one attempt inline. Success
returns the resulting Sandbox; transient failures return an error and leave the
operation pending. Clients repeat the same mutation to continue work. Get and
List are read-only, and there is no general lifecycle recovery sweep. See the
[client retry contract](../lifecycle-retries.md) for error handling and examples.

Each attempt has a database execution claim and a context bounded to at most two
minutes. The attempt releases its claim on return, including failures; a crashed
executor's claim expires so a later client request can take over. The durable
operation ID and last executor remain recorded until completion or supersession.
A new attempt gets a new executor ID, so late completion or release from an older
attempt cannot overwrite it. Database locks are not held over Substrate calls.
Substrate's Actor lease and reentrant workflows handle backend contention and
partial progress. Calls remain subject to caller deadlines and backend deadlines.

Every replica can delete expired sandboxes through the same inline workflow.
The periodic scan selects expired resources only; an abandoned ordinary operation
stays pending until a client retries or the Sandbox expires. Creation resumes its
guest immediately, and retries reuse the existing matching Actor and revision.

Suspension does not wait for processes, output streams, or file transfers.
Callers accept that commands and transfers may be interrupted and files may
contain partial writes. Guest requests hold no durable admission or lifecycle
reservation, and PostgreSQL does not track process completion.

A conflicting request returns ABORTED while an attempt is active. Once that
attempt ends, a new suspend or resume request can supersede its pending intent,
even if backend work was issued. The new request executes inline; operation IDs
prevent old results from overwriting newer database state.
Creation must finish before suspend/resume; deletion can supersede creation or
other operations and cannot be canceled into a live sandbox. Resume preserves
durable files; process handles last only as long as the guest's in-memory registry.
Sandboxes take VOLUMES snapshots (see
[Runtime and lifecycle](runtime-and-lifecycle.md)). Resume starts a fresh guest
with the saved durable directories. Running processes stop during suspension,
and old process handles become unavailable after resume. Commands are not replayed;
callers can start new processes against the restored files.
Expiration immediately rejects new guest requests and lets the worker supersede
unfinished lifecycle work with deletion. Deletion finishes after backend cleanup,
releases runtime-artifact pins, and retains a tombstone and creation receipt so
old request IDs cannot recreate compute.

Sessions use the same bounded-attempt mechanics, but retain stricter task and
checkpoint admission: issued pending Session work must be retried to completion
before admitting a conflicting operation. Automatic Session idle suspension is
separate and retains its own snapshot and execution-claim rules.

## Guest access and authorization

The guest uses `agent-substrate/env/guest` for process and filesystem services.
Kagent owns its main function, flags, logging, listener, readiness, and shutdown.
The tools image supplies installed programs; an image volume supplies the managed
guest binary and replaces the tools image's entrypoint.

The Actor mounts a durable directory at `/data`. The guest creates
`/data/workspace` before readiness and stores process output in `/data/guest-logs`.
A fresh mount hides directories baked into the tools image, so the workspace
must exist before the first command can use it as its working directory.
See the [guest runtime contract](../../go/sandbox/guest/README.md) for packaging
and upstream process semantics.

The apiserver registers three services on the same listener:

| Service | Operations |
| --- | --- |
| `kagent.api.v1.SandboxService` | Create, Get, List, Suspend, Resume, Delete |
| `ateenv.v1alpha.ProcessService` | StartProcess, GetProcess, SignalProcess, StreamProcessOutput |
| `ateenv.v1alpha.FileSystemService` | ReadFile, WriteFile |

Execution uses env's exact services, requests, responses, and streaming messages.
Clients supply exactly one `kagent-sandbox-id` gRPC metadata value containing the
Sandbox UUID. The route is fixed for the RPC, including client-streaming writes;
it grants no access on its own. For example, an upstream Go client can call:

```go
ctx = metadata.AppendToOutgoingContext(ctx, "kagent-sandbox-id", sandbox.Id)
processes := guestpb.NewProcessServiceClient(conn)
started, err := processes.StartProcess(ctx, &guestpb.StartProcessRequest{
    Command: []string{"python", "script.py"},
})
```

The sandbox service forwards upstream messages intact, resolves Actor routing,
and sends authorized traffic through the Atenet router. Incoming Actor routing
headers cannot override that resolution. WriteFile follows env's contract: the
first message supplies the path and optional mode and may also contain data.
Later messages supply more data. There is no kagent-specific file envelope.
ReadFile with a nonzero mode can create a missing file, so the sandbox service
requires update authorization for those requests; ordinary reads require get.

Lifecycle calls use the Substrate API; guest calls use Atenet. Both remain in
the apiserver's sandbox service. The existing A2A gateway handles agent interactions;
moving sandbox execution to a gateway is a separate follow-up.

Env's protobuf currently has no validation annotations. Guest payload validation
is delegated to env; adding annotations upstream is a follow-up. Kagent validates
sandbox routing and enforces authorization, expiration, and transfer limits.
The env dependency remains pinned. Message changes come from the dependency;
new upstream RPCs require explicit forwarding and access policies. A sandbox keeps
the guest image it was prepared with, so an env upgrade that changes the guest
messages requires deleting existing sandboxes.

Resource authorization and owner checks apply before routing guest traffic. Agent
share tokens grant no sandbox access. An agent calling MCP operates under the
identity authenticated by that MCP connection; acting for the invoking user
requires the existing credential-propagation configuration. For the Go kagent
runtime, `runtime.token_propagation.enabled=true` opts trusted configured MCP servers into
receiving the caller's credentials and identity.

The existing `/mcp` endpoint exposes template discovery, sandbox lifecycle,
process execution, output reads, and file transfer. All sandbox tools call the
same sandbox service as the gRPC handlers.
There is no separate lifecycle or guest tool server. gRPC file transfers are
bounded at 64 MiB. MCP writes and output reads are bounded at 1 MiB and use
base64; output reads expose continuation offsets. MCP file reads return content
a model can read directly: text files as numbered pages of lines, and images
up to 10 MiB unchanged, matching the chat attachment limit. Claude Code and
Codex resize images for their models; larger images ask the agent to write a
smaller copy.

Helm installs a `RemoteMCPServer` named `<fullname>-api` (`kagent-api` for the
standard release) in the controller namespace. It points at the controller's
`/mcp` endpoint using the configured service name, namespace, port, and TLS scheme.
This registration exposes Session and checkpoint tools alongside sandbox tools.
AgentTemplates opt in through their existing tool bindings, for example:

```yaml
tools:
  - mcp:
      server:
        kind: RemoteMCPServer
        name: kagent-api
      tools:
        - create_sandbox
        - delete_sandbox
```

Bindings reference a server in the AgentTemplate's namespace; other namespaces
need their own registration. Caller credential propagation still needs to be
configured on the Harness as described above.

Each StartProcess call launches a new command. There is no process request ID or
durable receipt. After a timeout or lost response, callers must account for the
possibility that the command started; retrying may execute it again. Process IDs,
state, and outputs come directly from the guest; losing its in-memory registry
makes those handles unavailable. Kagent does not persist process records or
impose a second process-concurrency limit.
The MCP process tools include `exit_code` only when state is
`PROCESS_STATE_EXITED`, including zero for a successful exit. A successful kill
request acknowledges signal delivery; use `get_sandbox_process` to observe exit.
An interrupted file write reports an error and does not reserve lifecycle access.

## CLI access

`kagent sandbox` uses the CLI's existing API connection, identity, and TLS
settings. `templates`, `create`, `list`, `get`, `suspend`, `resume`, and `delete`
cover discovery and lifecycle. Creation requires a retained `--request-id`;
mutations make one attempt and follow the [retry contract](../lifecycle-retries.md).

`exec ID -- COMMAND [ARG...]` starts a process once and waits by default. It
copies stdout/stderr to the corresponding local streams and returns the remote
exit code. `--wait=false` returns the process ID immediately. `wait ID PROCESS_ID`
resumes observation with optional `--stdout-offset` and `--stderr-offset`;
`process` inspects status and `kill` terminates the process. `--timeout` bounds
the command. Interrupted observation does not kill or restart remote work.

`upload ID LOCAL_FILE REMOTE_PATH` and `download ID REMOTE_PATH LOCAL_FILE` stream
binary data through the public gRPC file API, up to its 64 MiB limit. Downloads
stage beside the local destination and replace it only after a complete transfer.
Uploads replace the remote destination and may leave partial writes on failure.

With `-o json`, `exec` and `wait` emit newline-delimited `started`, `output`,
`finished`, and `interrupted` events. Records retain the sandbox/process IDs and
both continuation offsets; output bytes are base64, and finished events include
state and exit code. Other commands return one JSON value. The CLI has no
dependency on MCP prompt support.

## Persistence model

The [initial migration](../../go/core/pkg/migrations/core/000001_initial.sql)
defines common runtime tables with resource-specific extension tables:

| Table | Responsibility |
| --- | --- |
| `runtime_revision` | Immutable resolved inputs, backend ActorTemplate identity, and artifact retention |
| `agent_revision`, `sandbox_revision` | Configuration provenance and resource-specific revision data |
| `agent_definition`, `sandbox_template_definition` | Desired and latest-successful revision pointers |
| `runtime_instance` | Identity, owner, create request ID, revision pin, state, operation generation, and bounded executor claim |
| `session` | Complete Session protobuf, A2A/history bindings, checkpoint pins, and agent execution coordination |
| `sandbox` | Complete Sandbox protobuf, template identity, create receipt, and expiration |

Base and extension rows are written in one transaction. Primary and foreign keys
preserve references; store operations verify resource kinds at write time.
The common lifecycle enum names are persisted directly, without resource-specific
enum translation layers.

Both resource subtypes store their complete protobuf in `data`. Names, failure
details, and creation/update timestamps remain in protobuf. Relational columns
exist where identity, queries, constraints, joins, retention, or lifecycle
coordination need them. Reads overlay authoritative SQL values onto the protobuf
for duplicated fields. Transitions update both representations under the runtime
row lock, preserving unknown protobuf fields and concurrent metadata changes.

The shared `RuntimeOperation[T]` and runtime-row implementation keep operation
results typed while reusing transition and claim mechanics. Session admission
checks tasks, dispatches, cleanup, and checkpoints. Sandbox lifecycle checks
creation, deletion, and expiration; guest activity does not participate. Each
resource applies its policy in the same transaction as its lifecycle transition.

## Implementation boundaries

- [API contracts](../../proto/kagent/api/v1/sandboxes.proto) and
  [template catalog](../../proto/kagent/api/v1/sandbox_templates.proto)
  define lifecycle/catalog shapes and request-intrinsic validation. Execution
  uses the upstream [env contract](../../proto/ateenv/v1alpha/guest.proto) and
  [sandbox routing metadata](../../go/api/sandbox/metadata.go).
- [KRT collections](../../go/core/internal/controller/sandbox_collections.go)
  derive sandbox inputs, and [queued preparation](../../go/core/internal/controller/sandbox_reconciler.go)
  owns template readiness; the [Substrate compiler](../../go/core/internal/substrate/sandbox.go)
  builds immutable ActorTemplate inputs.
- [Sandbox service](../../go/core/internal/service/sandbox) owns authorization,
  lifecycle orchestration through the Substrate API, and process/file access
  through the guest.
- [Database](../../go/core/internal/database) owns transactional invariants and
  persistence; it performs no runtime network calls.
- [MCP tools](../../go/core/internal/mcp/sandboxes.go) and gRPC handlers adapt
  requests to the sandbox service.

Store and service tests cover creation idempotency, lifecycle supersession,
suspension during guest activity, revision retention, lost responses, and client retries after restart.
Transport tests exercise gRPC and MCP against an in-process guest and PostgreSQL. The [E2E suite](../../go/core/test/e2e/README.md)
exercises the public gRPC/MCP APIs against Substrate, including an agent creating
a sandbox, process/file access, suspend/resume, expiration, and controller restart.
