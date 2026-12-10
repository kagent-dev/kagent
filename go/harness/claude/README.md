# Claude Harness

The Claude Harness runs Claude Code as a native Kagent runtime. It compiles an
`AgentTemplate` into Claude Code configuration, runs each turn in a Substrate
Actor, and exposes the result through Kagent's A2A API.

## Code structure

The controller and Actor share only the versioned config contract. Kubernetes
resolution stays in the controller; native process behavior stays in this
harness.

| Path                                                                             | Look here for                                                                                                         |
| -------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| [`../../core/internal/translator/claude`](../../core/internal/translator/claude) | Translating `Harness`, `AgentTemplate`, model, MCP, plugin, and Secret inputs into a runtime revision and warnings    |
| [`config/config.go`](config/config.go)                                           | The versioned JSON contract shared by the compiler and runtime, including defaults and reserved environment variables |
| [`cmd/main.go`](cmd/main.go)                                                     | Actor startup, environment inputs, Claude version validation, continuation-store wiring, and private A2A startup      |
| [`internal/adapter/adapter.go`](internal/adapter/adapter.go)                     | Materializing Claude home, skills, MCP config, and ephemeral provider credentials                                     |
| [`internal/driver`](internal/driver)                                             | Claude CLI arguments, stream-JSON parsing, runtime-event translation, cancellation, and process supervision           |

## Working

- [x] Anthropic API keys and Amazon Bedrock bearer tokens, injected by the gateway
- [x] Streaming text, tool calls, and tool results over A2A
- [x] Task cancellation
- [x] Durable Claude session resume between turns
- [x] Claude Code built-in tools
- [x] Shared local subagents
- [x] Standalone skills and plugin-provided skills
- [x] Direct HTTP and SSE MCP servers with whole-server tool access
- [x] Human-in-the-loop MCP tool approval across DATA-only restart
- [x] Native ask-user questions through durable deferred input

Credentials use [Substrate gateway injection](../../../docs/architecture/credential-injection.md).
AWS IAM keys and Vertex service-account keys require local signing and are rejected
by the compiler. Harness environment entries accept only literal values.

Production runs retain Claude's native retry defaults. E2E fixtures opt into
zero retries through an internal test switch while upstream denial handling
still causes minutes of waiting.

## Telemetry

The driver passes each prompt to Claude Code on stdin as stream-JSON. When
Claude Code telemetry is on, it holds the prompt until that telemetry has
initialized. Claude Code starts a turn without waiting for its telemetry, and
with first-party Anthropic credentials that initialization first waits on a
managed settings fetch. A turn that starts earlier drops its spans, events and
metrics, and ignores `TRACEPARENT`. The driver therefore adds a loopback
Prometheus metrics reader and sends the prompt once `claude_code.session.count`
appears there, which Claude Code increments only after its providers are
registered. That ordering is a Claude Code implementation detail, verified on
2.1.341. The pinned CLI is also exercised against local protocol fixtures.

The wait is bounded at 10 seconds, so a stalled settings fetch delays a turn by
at most that much. The driver then sends the prompt and records a
`kagent.claude.telemetry_not_ready` event on the turn's `invoke_agent` span, as
it also does when it cannot reserve the loopback port. Claude Code stops waiting
for the fetch after 30 seconds, so in a turn that runs past then, spans started
after its telemetry initializes become roots of new traces rather than being
absent.

The gate delays new stdin prompts only. Deferred replay starts automatically on
`--resume`, so the gate cannot ensure telemetry is initialized before replay.

## Human-in-the-loop approval flow

Claude runs in print mode with compiler-owned `PreToolUse` hooks. Configured MCP
calls and `AskUserQuestion` return `permissionDecision: "defer"` before execution.
Claude exits with the pending call preserved in its transcript. The driver saves
A2A task ownership and the pending input, then returns `input-required` after
reaping the process.

After DATA restore, the shared executor recovers ownership and the harness starts
`claude -p --resume <session-id>` without adding a new user prompt. The hook reads
the saved approval or answer. The harness executes each allowed MCP operation
and saves its result. A compiler-owned `tool.run` mod supplies that result to
the original native `tool_use_id`, without executing the native MCP call.
Calls without `requireApproval` pass this boundary automatically. Explicit ask
rules consult the private MCP permission host as a fallback. Ask-user answers
are supplied through `updatedInput`.

Cancellation resolves the native deferred call with a stop decision before
writing a tombstone.

The native [defer documentation](https://code.claude.com/docs/en/hooks#defer-a-tool-call-for-later)
describes the transcript-based continuation.

### MCP URL elicitation

The harness-owned MCP client advertises URL elicitation without form support.
An MCP `input_required` result saves the tool, arguments, `requestState` and
correlated `inputResponses` in private durable storage. The executor publishes
`input-required` with the kagent HITL extension's `url_elicitation_request`.
After `accept`, the client retries that operation with its server continuation.
After `decline` or `cancel`, no retry runs. The saved result resumes the original
native call without a new prompt. Native `Elicitation` callbacks are declined
because they do not expose the continuation needed for durable resumption.

URL elicitation can request authorization, payment or another external
interaction. Acceptance records the person's response; the MCP server verifies
completion. This mechanism does not implement OAuth authorization to the MCP
server. MCP credentials use the configured gateway injection boundary.

The private result endpoint requires the exact session, tool ID, name and
arguments. A module-ready acknowledgement is required before execution and
result release. Repeated reads return the same saved result. Text and structured
content are preserved, images use the model API's image representation, and
audio or binary resources become private files. Runtime events retain the full
MCP result. The native mechanism is documented in
[Claude Mods events](https://code.claude.com/docs/en/plugins/mods/events).

## Key limitations

- **Tool parenting is not retained across DATA suspension.** Resumed invocations
  link to the task's original invocation. Deferred tool spans use the resumed
  invocation and exclude approval wait time. Other tool spans still open when
  input is published are settled as unfinished; previous tool parents are not
  restored. Parenting within an execution segment is retained.
  Deferred span duration includes replay startup and is not exact tool-only time.

- **Parallel deferred calls are not supported.** Calls that Claude cannot
  defer in a parallel batch are denied through the permission fallback. A
  remaining single call can still be deferred and approved.

- **Each MCP call crosses a process boundary.** Preserving a durable native
  call requires a defer and prompt-free resume, including calls whose approval
  policy is automatic. A restored call can require another defer to verify
  that the private result module loaded in the new harness.
- **Only root-session MCP calls can be durably relayed.** Local subagents must
  return work that needs external input to the root agent.
- **A parked URL elicitation does not survive a downgrade.** An older harness
  rejects the pending record, so a task waiting on one fails after a rollback.

## Planned / not yet supported

- [ ] Enforced selection of individual tools from an MCP server
- [ ] Dedicated subagents running in separate Sessions
- [ ] Skills, MCP tools, and nested subagents on local subagents
- [ ] Configuring Claude Code permission mode and trust boundary in Harness CRD

## Example usage

The platform-managed `Harness` selects the Claude runtime, and the `Agent`
references it while defining behavior inline. The referenced ModelConfig and
RemoteMCPServer must already exist in `kagent`. The installed release supplies
the default Harness image. To override it, set `workload.image` to a full
`@sha256:`-pinned reference.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: claude
  namespace: kagent
spec:
  claude: {}
  substrate:
    workerPoolRef:
      name: kagent-default
    snapshotPolicy:
      location: s3://ate-snapshots/kagent/
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: kagent-claude
  namespace: kagent
spec:
  template:
    inline:
      description: test
      modelConfig:
        name: bedrock-claude # Assuming you have created a modelconfig using Bedrock Anthropic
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
    name: claude
```
