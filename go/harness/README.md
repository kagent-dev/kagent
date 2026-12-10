# Native Harness runtimes

This directory contains the Actor-side runtimes for native agent harnesses.
Each runtime receives compiler-owned configuration, runs its native agent
process, and translates native events into the shared runtime event model. The
shared A2A executor then exposes those events through Kagent's private A2A
endpoint.

Controller-side compilation does not live here. It is under
[`core/internal/translator`](../core/internal/translator), where Kubernetes resources are
resolved into an immutable runtime revision and a versioned harness config.

## Request flow

```text
Harness + AgentTemplate
        |
        v
core/internal/translator/{claude,codex}   controller-side compilation
        |
        v
Bootstrap bundle + environment    immutable Actor inputs
        |
        v
harness/{claude,codex}/cmd         process entrypoint
        |
        v
internal/adapter -> internal/driver
        |
        v
runtime events -> runtime/a2a      private A2A task stream
```

## Layout

| Path | Responsibility |
| --- | --- |
| [`claude`](claude/README.md) | Claude Code configuration, materialization, process protocol, and image |
| [`codex`](codex/README.md) | Codex App Server configuration, JSON-RPC driver, and image |
| [`runtime/runtime.go`](runtime/runtime.go) | Public runtime-neutral turn, event, sink, and outcome model |
| [`runtime/a2a`](runtime/a2a) | Serializes Actor execution and maps runtime events to upstream A2A events |
| [`runtime/continuation`](runtime/continuation) | Atomically persists the one native continuation ID owned by an Actor |
| [`internal/utils`](internal/utils) | Bounded diagnostic capture, private-file materialization, and process-group signaling |

The native runtimes deliberately share only mechanisms. Claude- or
Codex-specific configuration and protocol behavior stays in the owning
harness.

## Runtime state

`DurableDir` contains private state that must survive Actor replacement and
snapshot restore, including the native continuation ID and native runtime home.
Ephemeral credentials and generated files that should not enter snapshots must
remain outside it. The utilities under `internal/utils` enforce restrictive
permissions and atomic replacement for private files.

Upstream A2A owns public tasks, contexts, history, and streaming semantics. A
native continuation ID is private Actor state; it is not a second public session
model.

## Human-in-the-loop runtime contract

A native driver returns ordinary completion or failure through
`runtime.Outcome`. When the native process instead pauses for approval or user
input, the outcome contains a `runtime.PendingTurn`:

```go
type PendingTurn interface {
        Request() InputRequest
        Resume(context.Context, InputResponse, EventSink) (Outcome, error)
        Cancel(context.Context, ModelCallSink) error
}
```

The handle owns the live native process or session. The shared A2A executor
keeps it while the task is `input-required` or `auth-required`, then calls either
`Resume` with the validated response or `Cancel`. A resumed process can return
another pending handle for sequential questions.

An MCP server's URL mode elicitation, such as a sign-in link, is a
`runtime.URLElicitationRequest`. The executor parks it as `input-required` with
a `url_elicitation_request` payload of the HITL extension. The native process
exits before the pause, and its continuation survives suspension. Approvals and
user questions use `input-required`. The client answers with a
`url_elicitation_response` whose `action` is `accept` once the person completed
the interaction at the URL, or `decline` or `cancel`. Opening the URL alone does
not complete the interaction. This completion confirmation belongs to kagent's
A2A HITL extension. In [MCP URL mode](https://modelcontextprotocol.io/specification/2026-07-28/client/elicitation#url-mode-elicitation-requests),
`accept` means consent to open the URL; it does not prove completion or grant
authorization. The MCP server must verify authorization when the call resumes.
The harness does not implement an OAuth client, exchange credentials, or infer
authorization from the A2A task state.
The state names here are shorthand; the pinned A2A SDK serializes
`TASK_STATE_AUTH_REQUIRED` and `TASK_STATE_INPUT_REQUIRED`.
Clients must activate the HITL extension to receive a URL interaction. Other
callers receive a failed task after local pending-input cleanup, without a model
retry or URL in status text. Status text omits server-authored prose; the typed
HITL payload retains it for clients that can render it safely.

Both native harnesses intercept root MCP calls before execution and execute
the retained operation through the shared MCP client. An `input_required` result
keeps its `requestState` and correlated `inputResponses` in private durable
storage. Responses retry that operation rather than asking the model to invent
a replacement call. Native URL callbacks are declined because they omit the
state needed for durable continuation. Claude's `tool.run` mod supplies the
saved result to the original native call. Codex's `turn/start.toolOutput`
supplies a standalone named output in a new turn; its original call ID is kept
in harness events only. Legacy standalone `elicitation/create` upcalls are
declined; they do not carry the durable MRTR continuation.

The Go MCP SDK is pinned to a v1.9.1 backport that generates fresh string
JSON-RPC IDs across client recreation, satisfying the
[MRTR distinct-ID requirement](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr#client-requirements-basic-workflow).
The [dependency patch ledger](../../docs/dependency-patches.md) records its exact
source and upstream removal condition.
Legacy `notifications/elicitation/complete` messages do not automatically resume
a task; this interaction requires the person's explicit response.

The executor also serializes access to the Actor's one native conversation. Its
state is either active, parked on a `PendingTurn`, canceling that handle, or
idle. Drivers therefore implement native protocol and process cleanup without
maintaining a second global parked-task state.

## Development

From `go/`, run the focused unit tests with:

```bash
go test ./harness/...
```

The root Makefile builds the runtime images with `make build-claude-harness`
and `make build-codex-harness`.
