# Telemetry

Kagent exports OpenTelemetry traces from agent runtimes when a user enables them. This document describes what a runtime produces, so consumers can rely on it without reading runtime internals.

## Contract

The contract is a Weaver registry in [`telemetry/registry`](../../telemetry/registry). It defines every `kagent.*` attribute, and it references each upstream attribute kagent writes, with kagent's requirement level and notes. Everything else is generated from it:

- [Telemetry contract reference](telemetry-contract.md), the attribute, span and resource tables
- `go/pkg/telemetry/conv`, the Go constants
- `kagent.core.telemetry.conv`, the Python constants
- `telemetry/resolved.yaml`, the resolved kagent definitions and the names of the imported upstream signals, so a contract change shows up in review

| Concept | Attributes | Where |
| --- | --- | --- |
| Operation | `gen_ai.operation.name` | A span is a GenAI operation when it carries this. kagent writes `invoke_agent` only where the runtime emits none of its own |
| Runtime | `kagent.runtime` | Resource |
| Agent | `gen_ai.agent.name`, `gen_ai.agent.id` | invoke_agent and request spans. The resource carries the same identity as `gen_ai.main_agent.name` and `gen_ai.main_agent.id` |
| Provider and model | `gen_ai.provider.name`, `gen_ai.request.model` | Resource and invoke_agent span, for harnesses compiled against one model |
| Conversation, task, user | `gen_ai.conversation.id`, `a2a.task.id`, `user.id` | Request spans. Never on a resource or a metric |
| Segment | `kagent.invocation.segment`, `kagent.invocation.disposition`, link `kagent.invocation.relationship` | Request spans |
| Outcome | status, `error.type`, `a2a.task.state` | Request spans |
| Content | `gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.tool.call.arguments`, `gen_ai.tool.call.result`, `kagent.capture.*_truncated` | invoke_agent, inference and execute_tool spans, under the capture opt-in |
| Usage and finish reason | `gen_ai.usage.*`, `gen_ai.response.finish_reasons` | Inference spans only, never invoke_agent. The harness runtime writes them for Claude Code and Codex, and other runtimes' own instrumentation writes theirs |
| Duration | `gen_ai.invoke_agent.duration` | Recorded with every invoke_agent span kagent opens |
| Model calls | `gen_ai.client.inference.duration`, `gen_ai.client.inference.operation.*_tokens`, `gen_ai.client.inference.usage.*` | Recorded with the chat spans of the Claude Code and Codex runtimes |
| Tools and call counts | `gen_ai.execute_tool.duration`, `gen_ai.invoke_agent.inference_calls`, `gen_ai.invoke_agent.tool_calls` | Recorded with the execute_tool and invoke_agent spans of the Claude Code and Codex runtimes |

The registry describes the contract the runtimes are moving to. [Who emits what](#who-emits-what) says what each runtime emits today, and [Blind spots](#blind-spots) lists where the two still differ.

## Session and push recovery

| Metric | Unit | Counts |
| --- | --- | --- |
| `kagent.session.quiescence.claimed` | `{session}` | Session quiescence claims |
| `kagent.session.quiescence.failed` | `{attempt}` | Session suspension attempts that failed |
| `kagent.push.delivery.claimed` | `{attempt}` | Push delivery attempts, including retries |

The first claim after a wake uses `kagent.worker.trigger` = `signal`, `recovery`,
`startup`, or `retry`. Follow-on claims, including worker handoffs and capacity
refills, use `backlog`. All five series start at zero; claims count even if
processing later fails.

To inspect recovery activity in Prometheus, with the usual name translation:

```promql
increase(kagent_session_quiescence_claimed_total{kagent_worker_trigger="recovery"}[1h])
```

A recovery increase of 20 means 20 timer-driven discoveries of work, not 20
delayed items. Repeated discoveries warrant investigating whether the interval
is acceptable; the counter does not measure waiting time or prove lost signals,
including when another replica is already processing work. Zero discoveries
support retaining the interval only with healthy workers and telemetry.

Each recovery discovery logs `recovery scan found work` at info level with
`operation`, `recovery_interval_seconds`, and the first `session_id` or
`registration_id` for investigation. Empty scans remain silent.

## Who emits what

| Runtime | `kagent.runtime` | Request span | `invoke_agent` | Inference spans | Keys outside the contract |
| --- | --- | --- | --- | --- | --- |
| Go ADK | `adk-go` | `otelgrpc` or `otelhttp` SERVER span and kagent's `a2a.request` | The ADK's own | The ADK's own | `gcp.vertex.agent.*` and `gen_ai.workflow.name`, written by the ADK itself |
| Claude Code, Codex | `claude`, `codex` | `otelgrpc` or `otelhttp` SERVER span | kagent's wrapper, `invoke_agent <agent>` | kagent's harness runtime, `chat <model>` and `execute_tool <tool>` | None |
| Python ADK | `adk-python` | gRPC SERVER span and kagent's `a2a.request` | The ADK's own | The ADK's `generate_content` | `gcp.vertex.agent.*`, and usage repeated on `call_llm`, both written by the ADK itself |
| LangGraph | `langgraph` | gRPC SERVER span | kagent's wrapper, `invoke_agent <agent>` | `opentelemetry-instrumentation-genai-langchain` | None |
| CrewAI | `crewai` | gRPC SERVER span | kagent's wrapper, `invoke_agent <agent>` | `opentelemetry-instrumentation-genai-openai` and `-genai-anthropic` | None |
| OpenAI Agents | `openai-agents` | gRPC SERVER span and kagent's `a2a.request` | `opentelemetry-instrumentation-genai-openai-agents` | `opentelemetry-instrumentation-genai-openai` | None |
| BYO on `kagent-core` | `byo` | gRPC SERVER span with the shared server | kagent's wrapper, `invoke_agent <agent>` | Whatever the image installs | Whatever the image installs |

## Enabling export

Controller telemetry is configured under `config.telemetry` in Helm.
Managed runtime defaults live separately under `config.runtimeDefaults.telemetry`.
Each contains optional `traces`, `metrics`, and `logs` exporters with `endpoint`,
`protocol` (`grpc` or `http/protobuf`), and `timeout` (a protobuf duration such as
`10s`). An absent signal is disabled unless its process explicitly enables it
through OTEL environment variables. HTTP file endpoints include the signal path,
for example `http://collector:4318/v1/traces`.

```yaml
config:
  telemetry:
    traces:
      endpoint: http://controller-collector:4317
  runtimeDefaults:
    telemetry:
      traces:
        endpoint: http://agent-collector:4317
      captureContent: false
      maxCaptureBytes: 16384
```

Each process resolves defaults, file settings, then its own `OTEL_*` overrides.
A signal-specific environment setting takes precedence over its generic OTLP
equivalent, and either takes precedence over the file. Endpoint and protocol
form one connection: overriding either replaces the file's pair, with an omitted
counterpart taking the SDK default. Set both when changing transport or collector
address. Generic HTTP endpoints are base URLs; signal-specific endpoints include
the signal path. `OTEL_SDK_DISABLED=true`
and `OTEL_<SIGNAL>_EXPORTER=none` disable export. Sampling, batching, headers, and
trust settings use the upstream SDK's environment interface. File validation
runs at startup; invalid file settings fail validation.

Keep SDK sampling parent-based AlwaysOn and perform sampling in the collector.
Independent sampler settings on individual Harnesses can produce incomplete
distributed traces. SDK sampler overrides remain supported for operators who
intentionally need them. Exporter setup errors are logged without stopping the
agent process; malformed file configuration still fails validation.

Controller overrides never change managed runtimes. Use `controller.env` or
`controller.envFrom` for the controller and `Harness.spec.env` for a runtime.
Compilers include a runtime's OTLP endpoint overrides in its egress destinations.
The controller compiles file defaults into the existing runtime JSON contracts;
opaque BYO SDKs receive corresponding OTEL defaults. Environment entries retain
Substrate's limit of 32 variables, with at most 32,768 characters per value.
The BYO environment omits the SDK's default timeout and shares a generic gRPC
connection when all three signals use the same destination. HTTP endpoints keep
their signal-specific paths.

`resourceAttributes` supplies resource defaults. `OTEL_RESOURCE_ATTRIBUTES`
overrides them per key and `OTEL_SERVICE_NAME` overrides the service name.
Runtime file attributes cannot contain `service.name` or `service.namespace`:
these default to the compiled agent name and namespace. Use `OTEL_SERVICE_NAME`
for an explicit service-name override. Opaque BYO images receive the
agent's service name as a resource default, so an image's own
`OTEL_SERVICE_NAME` remains authoritative.
Compiler-owned agent and runtime identity remains authoritative. The controller
reports `kagent-controller`, its version, and pod identity from the downward API.

Runtime defaults include `OTEL_PROPAGATORS=tracecontext`, gzip compression, and
base-2 exponential histograms. The native Codex exporter does not support gzip;
its adapter removes the generic compression setting. Python uses
`opentelemetry-distro`, Go uses `autoexport`, and both delegate SDK options to
upstream. Python respects `OTEL_PYTHON_DISABLED_INSTRUMENTATIONS` and defaults to
stable HTTP and current GenAI conventions. Duplicate a2a-sdk spans are always disabled. Legacy ADK content keys
default to off through the upstream ADK environment settings. CrewAI's independent anonymous exporter is
also disabled before import.

Both ADK runtimes pin their ADK telemetry schema through `ADK_TELEMETRY_SCHEMA_VERSION_OPT_IN`: the Go
runtime defaults it to `otel_semconv_1_44` and the Python runtime to `2`, which both ADKs read as the
OpenTelemetry GenAI aligned schema. An explicit value in `Harness.spec.env` wins, and `otel_semconv_1_36`
restores the legacy schema. The ADKs match only the legacy values and read anything else as their current
default, so a pin holds only while the ADK release keeps that default. An ADK bump that changes it moves
the pin in a separate, deliberate change. `TestADKContentCapture` and `TestADKToolCallAndStreamSchema` fail
when the Go schema changes: they check the `invoke_workflow` root span, one
`gen_ai.client.inference.operation.details` event per model call, structured `gen_ai.*` message and tool
call values, and one output message per streamed response.

Propagation follows `OTEL_PROPAGATORS` in both directions: a format that is not
listed is neither extracted from incoming requests nor injected into outgoing
ones, including what the process adds itself. The default `tracecontext` therefore
omits baggage; enabling `baggage` allows it to propagate. The controller and each
runtime read their own value. Set it on the controller with the chart's
`controller.env`, and on a runtime with `Harness.spec.env`.

The Go ADK runtime adds the request's GenAI identity to the W3C baggage of each
request, so its model and MCP calls carry it whenever the runtime's
`OTEL_PROPAGATORS` includes `baggage`, for example
`tracecontext,baggage`:

| Member | Model calls | MCP tool calls |
| --- | --- | --- |
| `gen_ai.agent.name` | yes | yes |
| `gen_ai.conversation.id` | yes | yes |
| `a2a.task.id` | yes | yes |
| `gen_ai.tool.name` | no | yes |
| `gen_ai.tool.call.id` | no | yes |

The members are identifiers, never content or credentials. They replace caller
members of the same name, so a caller cannot impersonate another conversation
downstream. Other caller baggage members are propagated unchanged when the
controller and runtime both extract baggage. This includes propagation to
third-party model providers: any caller member not replaced by kagent can appear
in the `baggage` header sent to the configured model API as well as to MCP
servers. Operators should therefore treat enabling baggage propagation as
sending caller-provided metadata to those external services.

This identity injection currently applies only to the Go ADK runtime. The
Claude Code and Codex harnesses receive `OTEL_PROPAGATORS`, but kagent does not
add the GenAI identity to their process context or guarantee that their native
model and tool clients propagate caller baggage. The Python runtime likewise
does not add the GenAI identity.

Baggage remains propagation state: kagent does not copy baggage members into
span attributes. A downstream service that wants these values to be searchable
on its spans must use a baggage-to-attributes span processor, such as a
`BaggageSpanProcessor`, or configure equivalent enrichment in its OpenTelemetry
Collector.

An MCP session is shared by every request and keeps the context of the call
that opened it for its own requests: the event stream, replies to server
requests, and the close. Those requests carry neither trace context nor
baggage, which would otherwise name a past request. Gemini on Vertex AI and SAP
AI Core use their providers' HTTP clients and receive neither `traceparent` nor
baggage.

Defaults live in the runtimes because a Substrate Actor holds at most 32 environment variables, and the ActorTemplate itself uses nine. The controller renders only what differs by installation, and `TestCompiledTelemetryFitsTheActorEnvironmentBudget` pins the worst case.

`captureContent` defaults to false. A process can override it with
`OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=SPAN_ONLY` or `NO_CONTENT`.
`maxCaptureBytes` bounds captured prompts and responses to 16 KiB by default,
with a 64 KiB maximum. `captureRawApiBodies` separately controls native Claude
body logging; its own OTEL content switches can override the defaults.

## Metrics and logs

kagent records `gen_ai.invoke_agent.duration` with every invoke_agent span it opens, with the same start and end, carrying `gen_ai.operation.name`, `gen_ai.agent.name`, the compiled `gen_ai.request.model` and, on failure, `error.type`. A runtime that emits its own invoke_agent span reports its own metric, if any; the [reference collector](#reference-collector) derives it for the ADK. The Claude Code and Codex harness runtime also records metrics with the spans it writes. A chat span records `gen_ai.client.inference.duration` and the `gen_ai.client.inference.operation.*_tokens` histograms, and adds to the `gen_ai.client.inference.usage.*` counters. A zero-length call records no duration, and a partial call records no output count per call. An execute_tool span records `gen_ai.execute_tool.duration`. The end of the invoke_agent span records the agent's own model and tool calls in `gen_ai.invoke_agent.inference_calls` and `gen_ai.invoke_agent.tool_calls`. The controller records `kagent.runtime_revision.gc.*`. When it publishes a task's waiting or terminal boundary, it adds the tokens the execution added to the task's `usage/v1` total to the `kagent.turn.usage.*` counters, per `gen_ai.agent.id`, `gen_ai.response.model` and `kagent.turn.sender` (an authenticated principal, an agent's runtime calling on behalf of its Session's creator, or the controller starting a scheduled run), and logs one `turn usage` event naming the principal charged. A runtime's turn also names the runtime's own Session, so a conversation's cost can include the agents it called. Every turn is counted once, whichever client sent it and whether or not it waited for the result. A turn whose sender was not recorded is counted without `kagent.turn.sender`, and its event is logged as a warning. The counters carry no principal; count per principal from the log event. The counters and the event are best effort: a controller that stops after settling a boundary and before recording it drops that turn, and a retried settlement does not count it again. The task's `usage/v1` total stays authoritative. Everything else comes from instrumentation: kagent exports otelgrpc's `rpc.server.call.duration` and `rpc.client.call.duration` and otelhttp's `http.*.request.duration`, in seconds, over OTLP. The controller also serves them on `/metrics` when `controller.metrics.enabled` is on, so ingest one path per backend. `rpc_server_call_duration_seconds` replaces the removed `kagent_grpc_server_*` metrics.

The packaged Python runtimes export outbound HTTP metrics from httpx and the GenAI client metrics of their instrumentations. The Python gRPC server instrumentation records no metrics.

Go and Python logs are single-line JSON. Records inside a span carry `trace_id`, `span_id` and `trace_flags`, and an exception's stack trace stays in one `exception.stacktrace` field. kagent's processes can also send their logs over OTLP, as the next section describes.

### Exporting kagent's own logs

Set `bridgeLogs: true` under `config.telemetry` for the controller, or under `config.runtimeDefaults.telemetry` for the runtimes, to also send kagent's own logs over OTLP. It takes effect only when the process has a logs exporter, from `logs` or from `OTEL_LOGS_EXPORTER`, and the records share that exporter with the GenAI events. `OTEL_LOGS_EXPORTER` keeps its meaning and does not turn the bridge on. Stdout logging stays on and unchanged.

```yaml
config:
  telemetry:
    logs:
      endpoint: http://controller-collector:4317
    bridgeLogs: true
```

Each record carries `SeverityNumber` and `SeverityText` (`DEBUG` 5, `INFO` 9, `WARN` 13, `ERROR` 17), its timestamp, the `TraceId` and `SpanId` of the span it was logged in, the message as its body and its fields as attributes. In Go the instrumentation scope is `github.com/kagent-dev/kagent/go/pkg/logging`, with the schema URL of the other kagent scopes. In Python it is the name of the logger that wrote the record, such as `kagent.adk.cli` or `httpx`, without a schema URL, and a logged exception becomes `exception.type`, `exception.message` and `exception.stacktrace`. Records below the configured logging level are dropped, as on stdout. Go code in the same process can call `Providers.LogsBridged` to decide whether to bridge its own loggers.

When the bridge is on, stop collecting the same processes' stdout, for example with an `exclude` in the Collector's `filelog` receiver, or every record arrives twice. The Python runtimes write their logs to stderr, which is in the same container log file, so the same `exclude` covers them. Keep collecting stdout for processes that do not bridge.

- The bridge covers the controller, the Go ADK runtime, the Claude Code and Codex harness runtimes, and the Python runtimes. A BYO image on `kagent-core` gets it when it calls `bootstrap` with its runtime config. A LangGraph, CrewAI or OpenAI Agents app built with `tracing=False` never calls `bootstrap`, so it does not bridge.
- A process writes a few records before its telemetry starts, such as the Python runtimes' records from loading the agent. Those go only to stdout.
- In Python the bridge is a handler on the root logger, so the logs of libraries such as httpx, a2a-sdk and google-adk are bridged too, at the configured level. A logger that does not propagate to the root logger is not bridged, and neither is anything logged after code replaces the root handlers, for example with `logging.basicConfig(force=True)`.
- A runtime that Substrate checkpoints into its golden snapshot right after startup has not exported its startup records yet, so those go only to stdout. The session runtime started from that snapshot writes and exports its own.
- The Go ADK session store logs through GORM's default logger, which writes straight to stdout, so lines such as `record not found` are not bridged.
- The output of the Claude Code and Codex CLIs is not included, only the harness runtime's own logs.
- The controller's Kubernetes client libraries log through klog, which is not bridged.
- The Go ADK writes its own errors with Go's standard `log` package, so they arrive as `INFO` without trace context until [google/adk-go#2921](https://github.com/google/adk-go/issues/2921) is fixed.
- Errors from the OpenTelemetry SDK itself, such as a failed export, go only to stdout, so a failed export is never exported again. In Python this covers every `opentelemetry.*` logger and every record logged while an export runs, such as urllib3's request line for OTLP over HTTP at `debug`.

## Conventions and versioning

The registry depends on the GenAI conventions at v0.1.0, their first release, and on the core semantic conventions at v1.45.0, which that release depends on. Both are pinned in `telemetry/registry/manifest.yaml`. `telemetry/registry/imports.yaml` imports the upstream spans and metrics the runtimes emit through their instrumentation, so live-check can compare them. The `gen_ai.*` and `a2a.*` names in the generated constants come from the GenAI pin. Core names such as `service.*`, `user.id` and `error.type` come from the core Go package `semconv/v1.43.0`, which the pinned `otelgrpc` and `otelhttp` also use, and every tracer kagent creates declares its schema URL. Core v1.45.0 renamed `rpc.response.status_code` to `rpc.status_code`, so live-check reports the attribute `otelgrpc` writes as deprecated until kagent moves to a release that writes the new name. Only the `kagent.*` names are kagent's own. All of them are `development` until the v1.x contract is declared stable.

## The invocation span

Each A2A `SendMessage` or `SendStreamingMessage` request opens one span in the instrumentation scope `github.com/kagent-dev/kagent/go/adk/pkg/a2a/server`. It represents one execution segment, and what it is called depends on whether anything beneath it describes the agent invocation.

For a native harness, Claude Code or Codex, nothing does: the native runtime emits no agent invocation, and kagent's harness runtime writes the model and tool spans. The request span is therefore the GenAI conventions' `invoke_agent` operation, named `invoke_agent <gen_ai.agent.name>`, and it is the anchor consumers should read.

For the ADK runtime the ADK emits `invoke_agent` spans of its own, carrying `gen_ai.agent.name` and `gen_ai.conversation.id`: one for the root agent and one for each sub-agent it transfers to within the turn. The root one is the invocation. The Go ADK also opens an `invoke_workflow <root agent>` span around every run, which parents the root `invoke_agent` span and carries the same `gen_ai.conversation.id`. The conventions define a workflow or a framework runner as an agent invocation span, and give a runner such as this one the operation name `invoke_runner`. The request span stays a transport span named `a2a.request` with the same identity attributes and no `gen_ai.operation.name`, so the wrapper never adds an invocation of its own to what the ADK reports. A consumer that counts turns rather than agent invocations counts `kagent.invocation.segment`, which only the request span carries, whichever runtime produced the trace.

`a2a.request` stays separate from the SERVER span because it can end and export before a quiescent event leaves the process. The gateway may suspend the Actor on that event while the SERVER span is still open.

The attributes, their values and their requirement levels are in the [contract reference](telemetry-contract.md). The registry defines `a2a.request` as the span `kagent.a2a.request`.

The provider and model on this span let a consumer attribute a turn to its model from the agent span alone. The conventions allow the model on an agent span when the agent is bound to one model, which a compiled kagent agent is.

The runtime resource carries `service.name` and `service.namespace` from the compiled agent identity, plus `kagent.runtime`, `gen_ai.provider.name`, `gen_ai.request.model` and the agent identity as the GenAI conventions' `gen_ai.main_agent` entity: `gen_ai.main_agent.name` and `gen_ai.main_agent.id`. The conventions keep `gen_ai.agent.*` for the agent a span invokes, which in a process with sub-agents is not always the main one. The harness adapters merge the agent identity, `kagent.runtime`, `service.namespace` and `kagent.genai.producer=runtime` into `OTEL_RESOURCE_ATTRIBUTES` for the native child process, so its spans report the same agent and namespace while keeping its own `service.name`. They leave out the provider and model, because Claude Code copies resource attributes onto every span and a consumer would count each one as a model call. Conversation, task, and user identity never appear on a resource, since one runtime process serves many of each.

The Go ADK stamps `gen_ai.conversation.id`, `a2a.task.id` and a trusted `user.id` on the spans beneath the request span. In both ADK runtimes `gen_ai.conversation.id` is always the A2A context ID, including on `invoke_workflow`, `generate_content` and `compact_events` spans. With the actor-local session store, the ADK session reports that context ID while storage keeps a private key, so the ADK records the public ID wherever it reports the session. `user.id` is the user ID the gateway forwards in `x-user-id`. Hashing it is an operator decision. Earlier releases sent it as `enduser.id`, which semantic conventions v1.45.0 deprecated. Claude Code spans carry their own `user.id`, a hash of the Claude account, so read the trusted user from the invocation span.

The Python runtimes open the same span in the scope `kagent.core.a2a`, from the request handler every `kagent.*` package builds, with the same names, attributes and completion rules. `a2a.request` belongs to the Python ADK and OpenAI Agents, which emit their own `invoke_agent`, and `invoke_agent <agent>` to LangGraph, CrewAI and BYO images. The a2a-sdk runs every request of a task on one long-lived producer, so execution takes its request's span from the call context rather than from the ambient context. The span flushes before a quiescent event leaves the Python runtime over gRPC. Python keeps `kagent.runtime` on the resource only.

## Completion and ownership

The transport interceptor opens the span with the identity the runtime knows before execution begins, so a request rejected during validation still reports which agent rejected it. For native harnesses, the task-store wrapper takes ownership and records task identity before the initial save can block, because a2a-go runs an executor detached from the caller and a unary response can be delivered while the turn is still working. The wrapper finishes the span if execution never starts; otherwise the native executor completes it. The ADK executor does not take ownership: its request span is a transport span, completed when the response it describes is delivered, and the ADK's own `invoke_agent` describes the turn. Completion runs exactly once.

An Actor becomes eligible for automatic suspension after native cleanup and task settlement, so completion exports spans and metrics before yielding the quiescent event. The task-store wrapper flushes again before settlement to export the final save, and after the settlement attempt to export that RPC. The latter is best effort because suspension can race the RPC response. Flush failures are logged and do not prevent settlement. On a terminal event the gateway drains the runtime stream, for up to two seconds, before closing its observation connection. Suspension runs independently in the lifecycle workflow. The export waits at most three seconds, so an unreachable collector costs at most that once per segment: after a failed flush, later flushes in the same request are skipped. It does nothing when traces are off.

A segment records `abandoned` when the A2A event consumer stopped accepting events before execution finished, and `interrupted` when the execution context ended without a cancellation request. Neither is reported as cancellation, which is recorded only when a client asked for it. A harness segment observes the A2A event pipe rather than the network client, so a client that closes a streaming subscription leaves that execution running and is not visible to it. A request span the transport still owns is completed as `abandoned` when the request context ends without a quiescent event, which is how a2a-go surfaces a caller that stopped waiting; otherwise the span would never end and never export.

A failure that never publishes a task event, such as a rejected request, is recorded with its `error.type` and exported before the error leaves the process. A panic in a harness runner is recorded as `error.type=runtime_panic` without the panic value and then propagates.

Cancellation completes and exports the segment before the canceled event is published. Native cleanup and task settlement must still finish before the lifecycle workflow can suspend the Actor.

## Approvals and resumed turns

A turn that pauses for approval keeps the same native process. The trace context the native runtime received belongs to the request that started it, and neither native protocol offers a supported way to replace it when the turn resumes. Work the native runtime does after an approval therefore stays under the originating trace.

Kagent does not paper over this. Each execution segment gets its own request span carrying the same conversation and task identity, and a resumed segment records an OpenTelemetry link back to the segment that started the native turn, however many times the turn has paused since, with `kagent.invocation.relationship` set to `resume_origin`. A link states a relationship. It does not reparent spans and it does not transfer ownership of the token usage recorded under the originating segment. Consumers should expect several segments for one task and should not assume the last one owns the work. The spans kagent writes itself follow two rules. A chat span stays in the segment where its call started. A tool span belongs to the segment where its result arrives, and starts no earlier than that segment. One exception applies to subagents. A subagent's chat and tool spans go under the tool span that started the subagent, also when that span is in a later segment. They can then start before their parent span.

## Content capture

Capture is off unless a user turns it on. When it is on, a segment records the current turn's prompt as `gen_ai.input.messages` and the text that segment produced as `gen_ai.output.messages`, each a JSON array holding one message with one text part, in the shape the conventions define for those attributes. Each output message carries the `finish_reason` the conventions require: `stop` for a completed segment, `tool_call` for a segment parked for an approval or a question, since both harnesses park only at a tool call, `error` for a failure, and the disposition name for a canceled, abandoned or interrupted segment. The text is bounded by the configured byte budget, preserving UTF-8 and reporting truncation; the structure around it is not counted. Approval structures, the rest of the conversation, and native stderr are never recorded in these attributes. Under the same setting, each `execute_tool` span also records the tool input as `gen_ai.tool.call.arguments` and, for a call that succeeded, its result as `gen_ai.tool.call.result`. Both are JSON, cut to the same byte budget, which here counts the whole JSON text, with `kagent.capture.input_truncated` and `kagent.capture.output_truncated` set to show a cut.

Absent output messages mean capture is disabled; a message with empty text means the segment produced none. A resumed segment records no input messages, because its input is a structured approval or answer rather than prompt text.

These attributes come from the Go wrapper, which is only one of the producers. Suppressing them does not establish privacy for native runtime events or log bodies, which have their own settings.

## Runtime images

Build the controller and native harness images from the same commit. Their
private JSON contract version must match; the runtime rejects unknown versions
before serving requests.

Published charts supply matching digest-pinned runtime defaults. Harnesses that
omit `spec.workload.image` use the installed release's image; explicit overrides
should be updated alongside controller upgrades. Default selection does not
inspect the CLI or configuration version inside an override.

## Changing the contract

Edit the registry, then regenerate and commit the result:

```bash
make semconv-check      # Weaver validation, shared and kagent policies
make semconv-generate   # constants, reference, resolved snapshot
make semconv-verify     # both, plus the policy tests and a drift check (CI)
```

The kagent policies in `telemetry/policies` enforce that kagent defines attributes only in the `kagent.` namespace, that request identity never reaches a resource or a metric, that every kagent span references `error.type`, and that no metric name carries a unit or `_total` suffix. Each policy has a fixture under `telemetry/policies/testdata` that it must reject. Weaver runs from the version pinned in `telemetry/versions.env`, through a local binary of exactly that version or the pinned image.

A rename or removal shows up as a diff in `telemetry/resolved.yaml` and the generated files. Once an attribute is declared stable, the check also runs the upstream backwards-compatibility policy against the last release.

## Conformance

The e2e suite checks what the controller and the Go runtimes emit against the registry with `weaver registry live-check`. Its OTLP receiver keeps every trace and metric export and, with `KAGENT_E2E_LIVE_CHECK_ENDPOINT` set, replays them to live-check after the tests. The replay leaves out native child processes, recognized by a `service.name` that differs from `gen_ai.main_agent.name`, since kagent does not own the shape of Claude Code and Codex telemetry. Replaying also strips gzip, which the live-check listener does not accept, so a runtime cannot export to it directly.

[`telemetry/conformance/live-check.toml`](../../telemetry/conformance/live-check.toml) holds the matchers that bind each sample to a signal: kagent's `a2a.request` and `invoke_agent` spans by scope, other GenAI spans by `gen_ai.operation.name`, HTTP and RPC spans by kind, and runtime resources to the `kagent.resource` group, whose requirement levels are enforced. Metrics match by name. Expected findings are lowered to information there, each with the upstream issue or change behind it.

```bash
telemetry/live-check.sh start
KAGENT_E2E_OTLP_LISTEN_ADDRESS=:14317 KAGENT_E2E_LIVE_CHECK_ENDPOINT=127.0.0.1:4319 make -C go e2e
telemetry/live-check.sh stop    # prints violations; the report is in telemetry/conformance/report
```

CI runs it in the e2e job and uploads the report with the e2e logs. It reports only for now; set `fail_on = "violation"` once a release passes clean.

## Reference collector

[`examples/observability/collector-values.yaml`](../../examples/observability/collector-values.yaml) is a reference OpenTelemetry Collector, as values for the upstream Helm chart. `make otel-collector-kind` installs it into the kind cluster with a debug exporter. It:

- associates Kubernetes metadata by `k8s.pod.uid` only, which only the controller sets. A runtime on Substrate runs inside a worker pod, so a connection IP would name the worker;
- deletes `gen_ai.usage.*` from the Python ADK's `call_llm` spans, so usage is counted once per model call;
- deletes `gen_ai.operation.name`, `gen_ai.system`, `gen_ai.request.model`, `gen_ai.response.finish_reasons` and `gen_ai.usage.*` from the native Claude Code and Codex spans, which carry `kagent.genai.producer=runtime`. The harness runtime writes their model and tool spans, so each model call is counted once. A standalone Claude request keeps them, since the runtime writes no span for it;
- deletes captured content and the Go ADK's legacy payload keys, as a backstop for an installation with capture off. Remove `transform/genai_content` from the pipelines when capture is on;
- derives `gen_ai.invoke_agent.duration` from invoke_agent spans that kagent did not open, before any sampling;
- exports over gzip OTLP with a `file_storage` sending queue, so a collector restart keeps what it has accepted.

## Lint exceptions

- `gen_ai.provider.name` takes `sap.ai_core`, which the conventions do not list. The attribute is an open enum.
- `error.type` uses a bounded kagent vocabulary, listed in the reference.

## Blind spots

- The runtimes still emit the keys listed under [Who emits what](#who-emits-what) that are outside the contract. All of them are written by upstream libraries.
- The Go ADK records a streamed model reply as one `gen_ai.output.messages` entry per chunk, followed by the full reply, which alone carries the finish reason and any tool calls ([google/adk-go#2785](https://github.com/google/adk-go/issues/2785)). Keep only the message with a finish reason, in a consumer or a Collector.
- The Go ADK ends the `execute_tool` span of a call that pauses for approval as an error, with the Go type name as `error.type` ([google/adk-go#2786](https://github.com/google/adk-go/issues/2786)). Do not alert on the status of Go ADK `execute_tool` spans alone.
- The Go ADK records `gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.tool.call.arguments` and `gen_ai.tool.call.result` as structured values, while the other runtimes write JSON strings. The conventions require structured values since v0.1.0, so the strings no longer follow them. A Collector can convert the strings with `ParseJSON`. The Go ADK also drops a value over its size limit instead of cutting it, and sets no `kagent.capture.*_truncated`.
- A turn that pauses for input still ends its gateway CLIENT span as canceled.
- The Python ADK writes `gen_ai.usage.*` on `call_llm` as well as on its `generate_content` child, so a consumer that sums usage over every span counts each model call twice. Count usage on spans with `gen_ai.operation.name`, or delete usage from `call_llm` spans of the `gcp.vertex.agent` scope in a Collector.
- `google-adk` caps `opentelemetry-api` and `-sdk` at 1.42.1 ([google/adk-python#7433](https://github.com/google/adk-python/issues/7433)). The upstream GenAI instrumentations need 1.43, so the workspace lock overrides the cap and the shipped image runs the newer SDK. A plain `pip install kagent-adk` still resolves within the cap, since the ADK runtime needs no GenAI instrumentation.
- The Python gRPC server instrumentation still writes the old RPC conventions (`rpc.system`, `net.peer.*`) and records no `rpc.server.call.duration` ([open-telemetry/opentelemetry-python-contrib#3375](https://github.com/open-telemetry/opentelemetry-python-contrib/issues/3375)). Derive RPC RED metrics from the SERVER spans in a Collector until then.
- The Python OTLP exporters read `OTEL_EXPORTER_OTLP_TIMEOUT` as seconds ([open-telemetry/opentelemetry-python#4044](https://github.com/open-telemetry/opentelemetry-python/issues/4044)). `kagent.core` converts the rendered milliseconds for them.
- The Python SDK always adds a generated `service.instance.id`. An Actor restored from a shared snapshot keeps the value generated before the snapshot, so treat it as unreliable on Substrate and take Actor identity from what the Substrate relay or the Collector attaches.
- The Python ADK records no tool arguments or results, even with capture on. ADK writes them only to its legacy `gcp.vertex.agent.tool_call_args` and `tool_response` keys, which kagent turns off, and has no GenAI convention keys for them yet. Set `ADK_CAPTURE_MESSAGE_CONTENT_IN_SPANS=true` in `Harness.spec.env` to get the legacy keys back, along with a second copy of every model request and response on `call_llm`.
- CrewAI reports no crew, agent or task spans until `opentelemetry-instrumentation-genai-crewai` is published. Its model calls are traced through the OpenAI and Anthropic SDKs.
- Live-check covers the controller and the Go runtimes only, since no Python runtime runs in the e2e suite. The Python GenAI instrumentations still record `gen_ai.client.token.usage` and `gen_ai.client.operation.duration` for inference, which the pinned GenAI conventions replaced with `gen_ai.client.inference.*`.
- The Go ADK records no `gen_ai.invoke_agent.duration` for its own invoke_agent spans. The reference collector derives it.
- The Go ADK reports its runner span as `invoke_workflow` and names it with `gen_ai.workflow.name`. Since v0.1.0 the conventions call a runner `invoke_runner` and replace `gen_ai.workflow.name` with `gen_ai.agent.name`. The span carries no `gen_ai.agent.name`, so read the name from `gen_ai.workflow.name` or from the span name.
- The harness runtime records the per-call token histograms, `gen_ai.client.inference.operation.input_tokens` and `gen_ai.client.inference.operation.output_tokens`, without `error.type`, and not for every call. A call that ended without final usage records no output count, and an input count only when it reported one. Since v0.1.0 the conventions want both recorded for every call, with `error.type` on a failed call and `0` when the response had no usage. Live-check does not report this, since it does not check exponential histogram points for missing attributes.
- kagent writes `a2a.method.name`, `a2a.task.id` and `a2a.task.state` on its request span. The A2A conventions put them on the HTTP or gRPC SERVER span when there is one, which here can still be open when the Actor is suspended. kagent also records the final `a2a.task.state` of a streamed response, which the conventions leave out when a stream reports several states. It writes none of the other A2A attributes, such as `a2a.message.id` and `a2a.protocol.version`.
- The conventions name the content capture variable `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT` since v0.1.0. kagent, the Go ADK and the Python GenAI instrumentations still read `OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT`.
- Runtimes on Substrate set no `service.session.id`. An Actor can be restored from a snapshot, so an identity generated in the process would be wrong or shared.
- Native span export completeness at process shutdown is a separate concern from the Go wrapper's export, and is tracked against the native runtimes.
- Ownership of native work started after an approval is ambiguous by construction and is expressed as a link rather than asserted as a parent.
- a2a-go dispatches execution before it reads the caller's subscription. A caller that disconnects inside that window completes the invocation from the transport side, so that request's span is recorded as abandoned without conversation or task identity while execution continues untraced.
- A request rejected by a transport interceptor before execution begins has no invocation span. Such a request never reaches an agent.
