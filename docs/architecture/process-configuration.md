# Process configuration

The CLI and controller read YAML or JSON documents described by
[`config.proto`](../../proto/kagent/config/v1/config.proto). Protovalidate
annotations define valid values and cross-field constraints. Files have no
`apiVersion` or `kind`: the executable selects its schema.

## CLI

The default file is `kagent/config.yaml` under the platform's user configuration
directory (`$XDG_CONFIG_HOME`, or `~/.config`, on Linux). A missing default file
uses built-in defaults. An explicitly supplied `--config` file must exist.

Precedence is built-in defaults, file, then explicitly supplied flags. Existing
connection and output flags remain useful for one command. Relative file paths
in a document resolve against its directory; flag paths resolve against the
working directory.

```yaml
connection:
  apiUrl: http://localhost:8083
  gatewayUrl: http://localhost:8083
  namespace: kagent
  userId: admin@kagent.dev
  timeout: 300s
output:
  format: table
logging:
  level: info
install:
  defaultModelProvider: OpenAI
  kagent:
    valuesFiles: [kagent-values.yaml]
  atelet:
    valuesFiles: [atelet-values.yaml]
database:
  owner:
    urlFile: secrets/postgres-owner-url
    role: kagent_owner
tui:
  sidebar: shown
  bell: true
```

```bash
kagent --config config.yaml config validate
kagent --config config.yaml config view
kagent config schema --component controller
```

`schema` emits a protobuf descriptor set with validation annotations. `view`
prints resolved settings and file references, never secret file contents. These
commands make no service connections. Database credentials are opened only by
database commands, which connect as `database.owner`; `--db-url-file` and
`--db-role` override its configured values.

`tui.sidebar: hidden` starts the interactive `kagent` workspace with only the
chat showing. Typing `/sidebar` in the chat toggles the panels for that run and
changes no file.

`tui.bell: false` stops the terminal bell that otherwise rings when a turn
finishes or waits for input while the terminal window is unfocused.

`install.bundledPostgresImage` selects the development PostgreSQL image, including
mirrors.

Installation passes embedded defaults before configured chart values files.
Files are applied in order, with the last file winning. Provider credentials
continue to use the provider SDK environment interface.

`kagent install --provider` overrides `install.defaultModelProvider` for one
install; the protovalidate `in` rule on that field defines the accepted names.
After a successful install the CLI prints next steps.

`kagent version --client` prints only the CLI build without connecting to the
controller. The `get-kagent` install script uses it to skip reinstalling a
matching version.

## Controller

The controller reads `/etc/kagent/controller.yaml`, or the file selected by
`--config`. `--log-level` overrides its configured log level.
`--check-config` validates the document and required secret files without
starting the controller.

```yaml
kubernetes:
  namespace: kagent
  leaderElection: true
server:
  bindAddress: :8083
  auth:
    mode: insecure
database:
  owner:
    urlFile: secrets/database-owner-url
    role: kagent_owner
  readWrite:
    urlFile: secrets/database-readwrite-url
    role: kagent_readwrite
  schema: kagent
  vectorSchema: extensions
  skipMigrations: false
gateway:
  publicUrl: https://kagent.example.com
push:
  signingPrivateKeyFile: secrets/push-private-key.pem
  signingKeyActivationDelay: 300s
sessions:
  idleTtl: 604800s
runtimeDefaults:
  controlPlaneUrl: http://kagent-controller.kagent.svc:8083
  gatewayUrl: http://kagent-controller.kagent.svc:8083
  logging:
    level: info
```

`sessions.automaticRecovery` enables recovery of crashed runtimes during sends
and in the background, every `sessions.automaticRecoveryInterval` (one minute by
default). It defaults to false. The chart renders both only when set, so a
rollback to a release that predates the settings can still read the default
config. Explicit
`RevertSession` calls remain available with either value. The setting does not
change migrations or stored data.

`sessions.incrementalArtifactSaves` lets runtimes save a streamed artifact update
without its task; see [Durable ordering](a2a-gateway.md#durable-ordering). It
defaults to false and the chart renders it only when set. Releases that predate
it reject such a save and cannot read a task that still has updates to apply, so
enable it only once every controller replica runs a release with the setting,
and before rolling back to a release without it, disable it and let running
turns finish. The controller reports the setting in its TaskStore responses, so
it applies to running sessions from their next save, without a new runtime
revision.

The controller connects with two logins. `database.owner` applies migrations at
startup; `database.readWrite` serves every runtime query. Each assumes its `role`
after connecting. Set `database.skipMigrations: true` when migrations are applied
out-of-band; the owner login is then not needed, and startup still verifies,
through the read/write login, that all required migrations are applied.

Before applying or verifying migrations, the controller waits up to two minutes
for PostgreSQL to accept the corresponding login. It retries transient
connection failures and returns authentication, schema, and migration errors
immediately. The controller remains unready until database setup completes.
The Helm chart's startup probe allows about ten minutes for the connection
checks, migrations, and controller startup. The readiness probe controls when
the pod receives Service traffic.

Push settings live under `push` (`config.push` in Helm). Set
`push.signingPrivateKeyFile` to an unencrypted PKCS#8 Ed25519 PEM key to enable
JWT signing. Helm mounts the Secret named by `controller.push.signing.secretName`.
For restart handoff, optionally set `push.previousSigningPrivateKeyFile`, or
`controller.push.signing.previousSecretName` in Helm. Current is hot reloaded;
previous is read only at startup. The existing `push.signingKeyActivationDelay`
applies to startup staging when a distinct previous key is available and current
is not the latest database activation. Without previous, startup uses current
immediately. Signing-state migrations must complete before signer initialization.
See [push notifications](a2a-push-notifications.md) for mounts, rotation timing,
and retry behavior.

### TLS listener

The controller serves its API on one plaintext listener, `server.bindAddress`.
Setting `server.tls` adds a second listener that serves the same gRPC and HTTP
API over TLS:

```yaml
server:
  bindAddress: :8083
  tls:
    bindAddress: :8444
    certFile: /run/kagent-controller-tls/credential-bundle.pem
    keyFile: /run/kagent-controller-tls/credential-bundle.pem
```

`certFile` and `keyFile` may name one PEM bundle holding the key and the chain.
The controller re-reads the files when they change, so a rotating certificate
needs no restart; if a rewrite cannot be loaded, it keeps serving the last key
pair that did. The listener authenticates the server only. Callers are
authenticated exactly as on the plaintext listener, so runtimes still present
the Actor JWT that the Substrate egress gateway injects.

The plaintext listener stays because a runtime revision records the
control-plane URL it was compiled with. Existing sessions keep calling that URL
until their Agent is recompiled, so both listeners must serve during a switch
to HTTPS, and switching back is a URL change.

The Helm chart always sets `server.tls`. It mounts a Substrate ServiceDNS pod
certificate for `<fullname>-controller.<namespace>.svc` in the controller,
serves TLS on `controller.tls.port` (8444), and opens that port on the pod and
the Service. It leaves `runtimeDefaults.controlPlaneUrl` on the plaintext
listener. The port must differ from the plaintext port and the metrics port; the
chart rejects a clash. The certificate needs Substrate's pod certificate
controller and ServiceDNS signer.
Setting `config.runtimeDefaults.controlPlaneUrl` to
`https://<fullname>-controller.<namespace>.svc:<port>` compiles new runtime
revisions against the TLS port. The host has no cluster domain because the
ServiceDNS signer issues the certificate for that name only.

Changing `runtimeDefaults.controlPlaneUrl` between listeners of the same
controller Service does not interrupt existing Sessions. A Session's runtime
keeps calling the URL its revision was built with, and the egress gateway adds
the Actor JWT to every URL in a revision that is on the current control-plane
host, whatever its scheme or port. `<service>.<namespace>.svc` and
`<service>.<namespace>.svc.<clusterDomain>` count as the same host. A Session
built with the plaintext URL therefore keeps using plaintext after runtimes
switch to HTTPS, and one built with the HTTPS URL keeps using the TLS port after
a switch back. The change produces a new revision for every Agent; each Session
reports it as
`available_revision`, and
[`kagent session upgrade`](runtime-and-lifecycle.md#upgrading-a-session-to-a-newer-revision)
moves the Session onto the new URL. Moving the control plane to a different host
is the exception: Sessions built with the old host lose the Actor JWT and must
be upgraded.

Cluster DNS answers only the full name,
`<service>.<namespace>.svc.<clusterDomain>`, and the sandbox DNS relay refuses
any query name that the egress policy does not list. A runtime's resolver
reaches the full name by appending its search domains, so when a revision's
control-plane URL is a `<service>.<namespace>.svc` host, its egress rule is
paired with a rule for the same host under `runtimeDefaults.clusterDomain`
(`global.clusterDomain` in Helm, default `cluster.local`). Only the
control-plane rule is paired; other destinations still need full names. The
paired rule is a copy of the first, so it injects the same Actor JWT and neither
name reaches the control plane without it. A revision that does not list the
control plane, such as a Sandbox's, gets neither rule. The paired name is derived from the
cluster domain each time an egress policy is built; it is not part of the
revision. Set the cluster domain once: after it changes, an Agent whose
control-plane URL is a `.svc` name no longer matches its immutable ActorTemplate
and reports `ActorTemplateConflict`.

A runtime never connects to the controller directly. The Substrate egress
gateway terminates the runtime's TLS with its interception certificate, which
the runtime trusts through `SSL_CERT_FILE`, and opens its own TLS connection to
the controller. The gateway therefore has to trust the ServiceDNS CA. The
Substrate chart's `atenetEgress.serviceDNSHostname` names the hosts the gateway
verifies against that CA. It defaults to `*.kagent.svc`, and the kagent CLI
sets it to `*.<namespace>.svc` for the namespace it installs into. A Helm
install into another namespace has to set it on the Substrate release before
pointing runtimes at the TLS port; otherwise new sessions cannot reach the control
plane. `gatewayUrl` is not changed by either value.

Config files use `sigs.k8s.io/yaml.YAMLToJSONStrict` followed by Go's
`protojson.Unmarshal`. Protovalidate checks the schema after command-line overrides
and application defaults are applied. Parsing follows those libraries:

- Duplicate keys and unknown protobuf fields are rejected. Supplying both the
  camelCase and snake_case names of the same protobuf field is also rejected.
- YAML 1.1 scalar rules apply: unquoted `yes`, `no`, `on`, and `off` are booleans;
  quote them when a string is intended. YAML numeric forms such as `0x10` are
  converted to numbers, and numeric mapping keys become strings.
- YAML anchors, aliases, and merge keys are resolved by the YAML library. Strict
  mode rejects duplicate keys, including an explicit override of a merged key.
- Only the first YAML document is read; subsequent documents are ignored.
- ProtoJSON accepts quoted integers for integer fields, but a quoted boolean is
  a string and fails boolean decoding. Durations use `60s`, `0.5s`, or `0s`.
- Field `null` means unset; it does not disable a setting. Null list elements are
  rejected. An explicitly empty string is validated against the field's schema.

Defaults follow protobuf presence. Ordinary scalars use their protobuf zero value;
for example, omitted and explicit zero `database.pool.minConns` both mean zero.
Optional scalars and message fields distinguish omission from an explicit value:
`kubernetes.leaderElection` defaults to true but accepts false, `sessions.idleTtl`
defaults to seven days but `0s` disables expiration, and omitted
`runtimeDefaults.maxContentLength` selects the runtime limit while zero disables
that limit. Session shares have no TTL bound by default; nonzero intervals must
be positive.

Helm's top-level `config` block mirrors the schema and includes both controller
settings and managed runtime defaults. The chart writes one config file,
projects database and signing secrets separately, and changes the pod checksum
when settings change. Deployment settings (images, probes, volumes, Services,
Secret references) remain Helm values outside `config`.

Release charts populate `harnessImages` from their packaged image catalog.
`config.harnessImages` can override individual defaults; keys are
`release`, `kagent`, `claude`, and `codex`. An empty image disables that default.
The controller checks a nonempty catalog release against its own version.
See [Harness image selection](configuration-and-compilation.md#harness-images-and-workload-overrides)
for compilation and upgrade behavior.

The controller loads and validates once, then passes typed settings to owners.
Reconciliation and request handling do not read application settings from env.
Configuration changes require a process restart.

## Runtimes

ADK and BYO configuration uses `ADKConfig` from
[`adk.proto`](../../proto/kagent/config/v1/adk.proto) in `kagent.config.v1`, serialized as ProtoJSON
in `config.json`. Go and Python consume generated messages and enforce the
same Protovalidate rules. Agent, model, tool, memory, compaction, plugin, and
process settings have one schema. Process settings live in the root `runtime`
object. Agent behavior lives under `agent`, whose recursive `sub_agents`
contain only `ADKAgentConfig` messages. Runtime fields cannot be set on any
agent node; the entire tree shares the top-level process settings.
Go callers use the generated types from `go/api/gen/kagent/config/v1` directly.
`go/adk/pkg/config` owns validated ProtoJSON encoding and decoding, runtime
defaults, and model and plugin conversions shared by the compiler and runtime.
Native Claude and Codex retain their harness-specific Go structs. The controller
compiles `runtimeDefaults` into these payloads independently of its own settings.

```json
{
  "runtime": {
    "control_plane_url": "http://kagent-controller.kagent.svc:8083",
    "gateway_url": "http://kagent-controller.kagent.svc:8083",
    "name": "researcher",
    "namespace": "kagent",
    "log_level": "info",
    "port": 80,
    "max_content_length": "0",
    "builtin_tools": { "disable_file_search": false },
    "token_propagation": { "enabled": false }
  }
}
```

Models select exactly one provider, for example:

```json
{ "agent": { "model": { "model": "gpt-4o", "openai": { "temperature": 0 } } } }
```

Provider-specific fields live inside the selected provider; shared transport
settings remain beside `model`. ProtoJSON accepts snake_case and camelCase
field names and emits 64-bit integers as strings. Optional fields preserve an
explicit false or zero. Listener ports use `uint32` (1–65535), so they emit JSON
numbers; absent ports retain the runtime default. Body limits remain `int64` to
match the HTTP API, with zero meaning unlimited. Model and MCP timeouts use
protobuf durations (for example, `"0.250s"`), preserving fractional seconds.
Durations must be positive and fit Go `time.Duration`; count fields are bounded
where downstream SDKs require narrower integers. Kagent-owned model counts and
seeds retain `int64` through the Go SDK boundary. Structured output carries canonical schema bytes as
base64 so its SHA-256 still identifies the exact bytes. Bedrock
`additional_model_request_fields` also carries raw JSON bytes as base64, preserving
provider integer values without conversion to floating point.

This is a complete cutover from the previous `model.type` JSON discriminator;
runtime images and controller payloads must use the same contract. BYO images
using the kagent ADK must use the Go or Python ADK from the same release (or
source revision for development builds) as the controller. Rebuild these images
when updating the controller; mixed controller/ADK versions are not supported. Unknown
fields and multiple model providers fail configuration loading. Telemetry uses
the same `TelemetryConfig` as controller settings (including protobuf durations).

An absent request size limit uses the runtime default; zero means unlimited.

Built-in tool settings live under `runtime.builtin_tools`:
`disable_file_search`, `bash_venv_path`, `disable_bash`, and `disable_ask_user`.
This replaces the former `runtime.skill_tools` block
(Helm: `config.runtimeDefaults.builtinTools`).
Replace the former `file_search_tools` flag with `disable_file_search`, reversing
its value: `file_search_tools: true` becomes `disable_file_search: false`.
Go and Python ADK register `read_file`, `write_file`, `edit_file`, `list_files`,
`grep_file`, and `bash` for the root agent and subagents, even when no skills are
configured or installed.
Set `runtime.builtin_tools.disable_bash` to `true` to omit built-in bash.
Set `runtime.builtin_tools.disable_file_search` to `true` to omit `list_files`
and `grep_file`. Both opt-outs default to `false`. Skill discovery and loading
remain conditional on installed skills.
For controller-managed runtimes, set
`config.runtimeDefaults.builtinTools.disableBash: true` in Helm values.
`bash_venv_path` selects a separate environment for shell commands in both runtimes:
its `bin` directory is prepended to `PATH`, and `VIRTUAL_ENV` is set.
Set `runtime.builtin_tools.disable_ask_user` to `true` to omit the built-in
question tool in the Go and Python ADKs, including Go Shared subagents. This
defaults to `false`; for controller-managed runtimes, use
`config.runtimeDefaults.builtinTools.disableAskUser: true` in Helm values.
See [Configuring built-in questions](human-in-the-loop.md#configuring-built-in-questions)
for scope and limitations.

Python integrations load this document with `KAgentConfig.from_file()` or receive
an explicit generated `RuntimeConfig`. Python ADK loads the full document with
`parse_config()` and constructs the SDK agent with `create_agent()`.
Managed runtimes receive configuration and the Agent Card through the
[prepared revision's bootstrap bundle](configuration-and-compilation.md#configuration-delivery).
The controller supplies `KAGENT_BOOTSTRAP_JSON`; configuration payloads are not
passed through environment variables.

Runtimes ignore unknown fields in the compiled configuration (Python logs a
warning), so a newer controller can add settings that a pinned image predates. Runtime images
built before that change reject unknown fields, so a setting those images must
tolerate is passed as an environment variable instead. These transitional
variables, currently `KAGENT_IDLE_TIMEOUT` and `KAGENT_DRAIN_TIMEOUT`, are listed in
`go/core/pkg/env/runtime.go` and `kagent/core/_runtime_env.py`, and move to typed
fields once supported images ignore unknown fields. The controller config itself
stays strict, so typos in operator-written settings fail at startup.

## OpenTelemetry

File settings provide telemetry defaults; a process's standard `OTEL_*` inputs
override them. Signal-specific env values win over generic OTLP env values, and
both win over file defaults. An absent exporter stays off unless env explicitly
enables it. `OTEL_SDK_DISABLED=true` disables all SDK export.
An endpoint or protocol override replaces the file's entire connection pair;
provide both to avoid using an SDK default for the missing counterpart.

Controller overrides apply only to the controller. Managed runtimes use
`runtimeDefaults.telemetry` plus their own `Harness.spec.env` overrides. Helm
supports `controller.env` and `controller.envFrom` for controller OTEL and
external SDK inputs. See [telemetry](telemetry.md) for exporter and capture details.

Other remaining public env interfaces are registered in `go/core/pkg/env`: provider credentials, SDK trust, `KUBECONFIG`, UI settings,
and test inputs. Application settings have no env fallback.
