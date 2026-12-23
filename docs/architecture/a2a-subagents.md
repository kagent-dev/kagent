# A2A Agent Tools

Kagent has two distinct subagent mechanisms. They should not be confused.

```mermaid
flowchart TB
    PARENT[Parent agent]
    PARENT -->|Shared binding compiled into one runtime| LOCAL[Native in-process subagent]
    PARENT -->|remote A2A tool call| REMOTE[Addressable A2A agent]
    REMOTE -->|task + context IDs retained| CONTINUE[input-required continuation]
    PUBLIC[Public cross-session delegation] -. deferred .-> POLICY[credential and lineage policy]
```

## Shared agent tools

An `AgentTemplate` can bind another template as a Shared tool through `spec.tools[].subAgent.templateRef`. The
translator resolves the referenced template in the same compilation tree and
the selected harness compiler emits its native, in-process representation.
Kagent, Codex, and Claude support Shared bindings according to their runtime
capabilities.

For example, in an AgentTemplate spec (or an Agent's inline
`spec.template.inline`):

```yaml
tools:
  - subAgent:
      name: reviewer
      description: Review proposed changes before applying them.
      templateRef:
        name: review-context
```

Tree resolution detects missing references and cycles before compilation.

### Handoff and AsTool modes

By default a subagent shares the parent's Session: the parent transfers control
and the subagent answers in the same conversation history. `mode: AsTool`
on the binding changes the call model. The parent calls the subagent as a tool and
receives its answer, and every call runs in a session of its own, seeded with a
copy of the parent's state:

```yaml
tools:
  - subAgent:
      name: reviewer
      description: Review proposed changes before applying them.
      mode: AsTool
      templateRef:
        name: review-context
```

| | `Handoff` (default) | `AsTool` |
| --- | --- | --- |
| Control flow | The parent transfers the conversation | The parent calls a tool and gets a result |
| History the subagent sees | The whole conversation | Only the request it was given |
| Parallel calls | Share one conversation | One session each |
| State | Shared | A copy; writes are not copied back |
| Human input and approvals | Reach the person through the parent | Not possible |

Use `AsTool` to fan out to the same subagent in parallel, to keep a long parent
conversation out of the subagent's context, or to keep the subagent from seeing
what the parent was told. The copy of the parent's state is what the subagent
starts from, so do not keep values there that it should not see.

The Go ADK runs each call in an in-memory ADK session inside the parent Actor.
BYO images must implement the binding themselves. The Python ADK does not implement it.

On the kagent Harness a reviewer can declare its own
[structured result](structured-output.md#shared-astool-results) using
`outputSchema` or `outputSchemaFrom`. The parent receives validated JSON text
or a failed tool response on the original call ID. Each call is checked
independently, including parallel invocations of one binding.

If your Harness pins a Go ADK image, use a build that supports `mode: AsTool`.
Older builds ignore the field and use `Handoff` behavior, so the specialist can
see the parent’s conversation history and take over the conversation.

Give each `AsTool` binding a name unique among the parent’s tools. When an MCP
binding exposes all tools, their names are discovered at runtime and a collision
fails the model request.

The controller reports `Compatible=False` for these configurations:

- A Codex or Claude Harness with an `AsTool` binding.
- A structured `AsTool` child outside the kagent Harness or using a child
  model other than OpenAI Chat Completions with a single choice.
- An `AsTool` binding whose name matches an explicitly selected MCP tool on the parent.
- An `AsTool` subagent with an MCP binding that sets `requireApproval`.
- An `AsTool` binding with in-process ADK token exchange configured through
  `runtimeDefaults.tokenPropagation.stsWellKnownUri`. The ADK caches the
  exchanged credential by session and caller. Each subagent call starts a new
  ADK session, so its MCP requests cannot use the parent's cached credential.
  Plain token propagation alone is compatible with this binding.

An `AsTool` subagent cannot pause for human input and does not expose `ask_user`.
If an MCP tool requests URL elicitation at runtime, the child session cannot
resume. The parent receives a failed tool result and can continue.

The root agent has no parent and must leave mode unset. A `Handoff` or
omitted binding keeps its previous behavior, and its revisions do not change.

## Dedicated agent tools

Dedicated bindings would select an independently configured Agent with its own
Harness and Session, invoked over A2A. This execution path is deferred. The
`agentRef` field is commented out in the source and absent from the served API;
subagent bindings currently require `templateRef`.

## Runtime remote A2A tools

The Go and Python ADKs also contain a remote A2A tool. Each call sends an A2A
message to an already-addressable remote agent and preserves the child task and
context IDs. If the child enters `input-required`, the parent can retain those
identifiers and continue the same child task after receiving human input.

Implementations:

- [`go/adk/pkg/tools/remote_a2a_tool.go`](../../go/adk/pkg/tools/remote_a2a_tool.go)
- [`python/packages/kagent-adk/src/kagent/adk/_remote_a2a_tool.py`](../../python/packages/kagent-adk/src/kagent/adk/_remote_a2a_tool.py)

This runtime helper is not public cross-Session delegation. Gateway-level
delegation still requires scoped credentials, lineage/depth/cycle enforcement,
and streamed child execution; that work remains deferred.
