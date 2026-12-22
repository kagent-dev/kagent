# Catalog

An Agent can call a model or an MCP server that Substrate's egress gateway
serves, instead of a provider or server it reaches itself. The gateway keeps the
catalog of these entries and the credentials they need, so the Agent names an
entry and holds no key. Use it to decide where a change belongs.

## How an Agent names an entry

A catalog entry is not a Kubernetes object. An Agent names one with a kind on the
existing references:

```yaml
modelConfig:
  kind: Model
  name: gpt-5
tools:
  - mcp:
      server:
        kind: MCPServer
        name: github
```

`Model` works wherever a `ModelConfigReference` does, including the kagent
harness's summarizer and memory models. The name is the gateway's own and has
no namespace. Admission stores both references as written; the translator
resolves them (`fetchModel` and `fetchMCPServer`).

| Entry | Sandbox calls | Compiled as |
| --- | --- | --- |
| Model | `http://llm.internal/v1` | An OpenAI model with that base URL, and a placeholder key |
| MCP server | `http://mcp.internal/<name>/mcp` | A Streamable HTTP remote MCP server at that URL, with no credential |

Each harness speaks to the gateway in its own format. Claude Code uses the
Messages API at `http://llm.internal`, Codex the Responses API at
`http://llm.internal/v1`, and the kagent runtimes chat completions. A kagent
runtime asks the gateway once which endpoints a model prefers
(`GET /v1/models/<name>`) and switches to the Messages API when the model takes
only that. The Go and Python runtimes apply the same rule.

The compiled addresses become the sandbox's egress destinations, like any other
model or MCP URL. Substrate's DNS relay answers `llm.internal` and
`mcp.internal` only for a sandbox whose egress policy allows the host, and the
egress gateway serves the request itself with the catalog's credentials. A
sandbox allowed `llm.internal` can call every catalog model; per-entry access is
not part of this design.

## The catalog API

`kagent model` and `kagent mcpserver` call the `CatalogService` gRPC API,
which passes each command through to the gateway's configuration API
(`/api/config/resources`). kagent stores nothing: the gateway owns the catalog
and keeps it in PostgreSQL.

| Command | Gateway resources |
| --- | --- |
| `kagent model apply`, `list`, `delete` | One `llm.model` per model |
| `kagent mcpserver apply`, `list`, `delete` | One `mcp.target` per server behind the entry, all at the entry's endpoint, plus an optional `mcp.settings` |

An MCP entry may hold several servers. The gateway serves their tools together
at the entry's endpoint, each prefixed with its server's name.

Entries the gateway reads from its own config file are listed with source
`file` and cannot be changed through the API.

The gateway's configuration API requires mTLS and serves one client: the
controller, known by its pod identity certificate. The controller uses the same
certificate and CA for it as for Substrate's API. A NetworkPolicy in the
Substrate chart also admits only the controller to the API port. The gateway
cannot tell kagent's users apart, so kagent authorizes each call with its own
authorizer.

## Agent status

A poller reads the catalog every `gatewayCatalog.pollInterval` (15 seconds by
default) and keeps the last complete read. An Agent that names an entry the
catalog does not have gets a warning in its status, such as
`model "gpt-6" is not in the catalog`. The Agent is not
blocked: the entry may be added later. Reconciling an Agent never calls the
gateway, and a catalog change rewrites the warnings without a new revision.

## Where changes belong

| Change | Owner |
| --- | --- |
| How a reference to an entry resolves | `go/core/internal/translator` |
| How a harness reaches catalog models | That harness's compiler, or the runtime's model client |
| Catalog commands and their mapping to gateway resources | `go/core/internal/service/catalog` and `go/core/internal/gatewaycatalog` |
| Missing-entry warnings | `go/core/internal/controller/catalog.go` |
| What the gateway serves, and to whom | Substrate's egress gateway configuration |

## Configuration and installation

The controller's `gatewayCatalog.url` points at the gateway's configuration API.
Without it, the catalog commands fail with a failed precondition and Agent
status has no catalog warnings. `kagent install` sets the URL when it sets up
the bundled database, and prepares a login and schema there for the gateway's
catalog (`agentgateway_user` and the `agentgateway` schema).

## Failures

A refused gateway call keeps the gateway's own error text. An unreachable
gateway fails the command as unavailable. Applying an MCP entry takes several
gateway calls with no transaction across them: a failure can leave the entry
part-way, and applying the same entry again completes it. A failed poll keeps
the last snapshot, since an unreachable gateway says nothing about what its
catalog holds.

## Code

- References: [translator/references.go](../../go/core/internal/translator/references.go), [translator/modelconfig.go](../../go/core/internal/translator/modelconfig.go)
- Catalog client: [gatewaycatalog](../../go/core/internal/gatewaycatalog)
- Catalog service: [service/catalog](../../go/core/internal/service/catalog)
- Poller and warnings: [controller/catalog.go](../../go/core/internal/controller/catalog.go)
- Runtime format choice: [go/adk/pkg/agent/gateway_model.go](../../go/adk/pkg/agent/gateway_model.go), [kagent/adk/models/_gateway.py](../../python/packages/kagent-adk/src/kagent/adk/models/_gateway.py)
- API: [catalog.proto](../../proto/kagent/api/v1/catalog.proto)
