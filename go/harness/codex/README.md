# Codex Harness

The Codex Harness compiles an `api.kagent.dev/v1alpha3` `AgentTemplate` into a
compiler-owned Codex configuration and runs one Codex App Server `0.161.0`
process for each native turn within a public A2A Task. Its native thread and workspace are retained
in the Actor's `DurableDir`.

## Code structure

The controller and Actor share only the versioned config contract. Kubernetes
resolution stays in the controller; Codex App Server behavior stays in this
harness.

| Path                                                                           | Look here for                                                                                                              |
| ------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------- |
| [`../../core/internal/translator/codex`](../../core/internal/translator/codex) | Translating `Harness`, `AgentTemplate`, model, MCP, plugin, and Secret inputs into a runtime revision                      |
| [`config/config.go`](config/config.go)                                         | The versioned JSON contract shared by the compiler and runtime, including defaults and validation                          |
| [`cmd/main.go`](cmd/main.go)                                                   | Actor startup, environment inputs, Codex version validation, continuation-store wiring, and private A2A startup            |
| [`internal/adapter`](internal/adapter)                                         | Materializing `CODEX_HOME`, native TOML, shared agents, skills, and MCP configuration                                      |
| [`internal/driver`](internal/driver)                                           | App Server lifecycle, JSON-RPC framing, event translation, thread resume, cancellation, and process supervision            |
| [`protocol/schema`](protocol/schema)                                           | Generated App Server schema used as a development reference; regenerate it from the pinned CLI rather than hand-editing it |

## Implemented support

- OpenAI through a Secret-backed API key, the Responses API, and an optional
  absolute HTTP(S) base URL.
- Amazon Bedrock through `AWS_BEARER_TOKEN_BEDROCK` in a Secret.
- Streaming text, command and file activity, direct Streamable HTTP MCP (with
  allowed-tools selection), and native Shared agents.
- Per-server MCP tool approval with durable DATA-only restart and cancellation.
- Native ask-user questions in default mode
- Standalone and plugin-selected skills without plugin hooks, commands,
  executables, or implicit plugin MCP servers.
- Native thread resume and bounded cancellation through `turn/interrupt`.

Credentials use [Substrate gateway injection](../../../docs/architecture/credential-injection.md).
AWS IAM keys are rejected because they cannot be injected as outbound HTTP
headers. Harness environment entries accept only literal values.

The adapter deliberately fixes the native sandbox to `danger-full-access`; the
Substrate Actor remains the security boundary. Its granular native approval
policy enables MCP elicitation and rejects command, sandbox, rule, skill, and
`request_permissions` prompts. MCP servers marked for approval prompt through
App Server elicitation, while other MCP servers remain automatically approved.
Account login, ModelConfig `tokenPassthrough`, custom TLS, legacy SSE MCP, Dedicated agents,
checkpoint/fork guarantees, and configurable native policy are not advertised.

Runtime configuration and the Agent Card are loaded through the immutable
bootstrap bundle identified by `KAGENT_BOOTSTRAP_JSON`. Private A2A is served on port 80 and readiness on
`/readyz` at port 8081.

The adapter disables Codex's default `unbounded_connection_retries` feature.
Substrate DNS policy denials appear as connection failures, so retrying them
indefinitely would leave a task working until canceled. Production runs retain
the provider's native request and stream retry budgets. E2E fixtures opt into
zero retry budgets through an internal test switch while upstream denial
handling still triggers long backoffs. The built-in Bedrock provider rejects
retry-budget overrides and retains its bounded native retries.

## Human-in-the-loop flow

An MCP binding with `requireApproval: true` is emitted with Codex's default
tool approval mode set to `prompt`; other configured MCP servers use `approve`.
The driver exposes only approval requests for the configured protected servers.
Although Codex transports these requests using the `mcpServer/elicitation/request`
App Server method, the external MCP server is not performing MCP elicitation.

The harness interrupts the unanswered native turn, saves the pending operation,
and exits App Server before returning `input-required`. The shared executor
recovers task ownership from this record after DATA restore. Approval executes
the saved MCP call through the harness; denial executes no tool. The harness
resumes the native thread and starts a new turn with `turn/start.toolOutput`.
Ask-user answers similarly start a new turn with the saved questions and answers.

```mermaid
sequenceDiagram
    participant User
    participant Executor as A2A executor
    participant Driver as Codex driver
    participant Codex as Codex App Server
    participant MCP as Remote MCP server
    Executor->>Driver: Run task
    Driver->>Codex: turn/start
    Codex-->>Driver: Protected MCP approval
    Driver->>Codex: turn/interrupt, await completion
    Driver->>Driver: Persist pending operation, exit App Server
    Driver-->>Executor: input-required
    Note over Executor,Driver: Shutdown, DATA snapshot, restore into fresh harness
    User->>Executor: Approve or deny
    Executor->>Driver: Restore ownership, resume saved request
    opt approved
        Driver->>MCP: Execute exact saved tool and arguments
        MCP-->>Driver: Result
    end
    Driver->>Driver: Persist result or denial
    Driver->>Codex: Restart, thread/resume, turn/start.toolOutput
    Codex-->>Executor: More events or completion
```

### MCP URL elicitation

Every root MCP call uses Codex's native tool-approval callback before execution.
The harness checkpoints the call and exits App Server. Calls without
`requireApproval` proceed automatically through this boundary. The harness-owned
MCP client can then retain a server's URL elicitation before returning
`input-required` with the kagent HITL extension's `url_elicitation_request`.
After `accept` it retries the saved operation; after `decline` or `cancel` it
supplies an error result without retrying. Native URL callbacks are declined
because they omit the continuation needed for durable resumption.

Results resume the thread through `turn/start.toolOutput`. This upstream API
supplies a standalone named tool output in a new turn; it does not reattach the
result to the interrupted native call ID. The harness retains the original ID
in its own tool events. Its generated output omits the elicitation URL.

The harness runs the saved call itself after `accept`, and after the approval of
a protected tool. This client advertises URL elicitation support without form
support. An MCP `input_required` result parks the call with the server's new
link and privately retains its `requestState` and correlated `inputResponses`
across suspension. The retry echoes that continuation. Other safe URLs remain
unanswered until their own interaction completes; forms and unsafe URLs in the
same result are declined on retry. An approval already given stays given.

A form elicitation is declined because its content would reach the model.
Native URL callbacks from child threads are also declined. URL elicitation can
request authorization, payment or another external interaction. Acceptance is
the person's response, and the MCP server verifies completion. This mechanism
does not implement OAuth authorization to the MCP server.

## Key limitations

- **Tool parenting is not retained across DATA suspension.** Resumed invocations
  link to the task's original invocation. Deferred tool spans use the resumed
  invocation and exclude approval wait time. Other tool spans still open when
  input is published are settled as unfinished; previous tool parents are not
  restored. Parenting within an execution segment is retained.
  Reusing a saved MCP result does not create another execution span.

- **Child-thread MCP approvals are declined.** Durable approval continuation
  resumes only the root thread. Shared subagents must return protected tool work
  to the root agent; a child approval callback does not fail the parent task.
- **One pending input at a time.** Only one approval or ask-user request survives
  DATA restore. Concurrent requests are canceled with the interrupted native
  turn; batch approval is not supported.
- **Approval resumes in a new native turn.** The interrupted call stays in Codex
  history, and the harness supplies its result as a standalone named tool output.
  The model may request the operation again after seeing the earlier interruption.
  Journal replay protection does not prevent a newly requested duplicate call.
- **A URL elicitation's call runs again after `accept`.** Codex started the call
  before the server asked for the URL, and the interrupt aborted it. The retry
  is a new `tools/call`.
- **Native callbacks do not expose MCP continuation state.** The pinned
  [App Server request](https://github.com/openai/codex/blob/rust-v0.161.0/codex-rs/app-server-protocol/src/protocol/v2/mcp.rs#L420)
  has neither `requestState` nor the MCP input request ID. Its retry therefore
  requires a server that retains the URL after interruption and accepts a fresh
  call. A call may have performed work before asking for input; interruption
  does not guarantee that replay is free of duplicate effects. Calls made by
  the harness's MCP client retain the MCP continuation instead. Legacy
  `elicitation/create` callbacks on that client cannot be suspended; use an
  `input_required` result or a `-32042` URL elicitation error.
- **A parked URL elicitation does not survive a downgrade.** An older harness
  rejects the pending record, so a task waiting on one fails after a rollback.
- **Protected MCP results are serialized as JSON text.** Image and audio results
  are not delivered as equivalent native multimodal tool output.

## Development

The Codex driver launches App Server and communicates with it using JSON-RPC
2.0. To refresh the reference schemas from the pinned Codex CLI, run:

```text
codex app-server generate-json-schema --out go/harness/codex/protocol/schema
```

For protocol details, see the [Codex App Server message
schema](https://learn.chatgpt.com/docs/app-server#message-schema).

## Example

The platform-managed `Harness` selects the Codex runtime, and the `Agent`
references it while defining behavior inline. The referenced ModelConfig and
RemoteMCPServer must already exist in `kagent`. The installed release supplies
the default Harness image. To override it, set `workload.image` to a full
`@sha256:`-pinned reference.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: codex
  namespace: kagent
spec:
  codex: {}
  substrate:
    workerPoolRef:
      name: kagent-default
    snapshotPolicy:
      location: s3://ate-snapshots/kagent/
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: kagent-codex
  namespace: kagent
spec:
  template:
    inline:
      description: test
      modelConfig:
        name: default-model-config # This modelconfig must have openAI.apiFormat set to "responses"
      systemPrompt: |
        Follow the selected skill and use the configured MCP tool.
      tools:
        - mcp:
            server:
              kind: RemoteMCPServer
              name: kagent-tool-server
      plugins:
        - source:
            git:
              url: https://github.com/agentplugins/agent-plugins-example.git
              commit: 5f3f5084a821aefa792e79500dd8f0462ab83473
          skills:
            - migrate-agent-plugin
  harnessRef:
    name: codex
```
