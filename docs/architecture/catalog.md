# Catalog

An Agent can call a model or an MCP server that Substrate's egress gateway
serves, instead of a provider or server it reaches itself. The gateway keeps the
catalog of these entries and the credentials they need, so the Agent names an
entry and holds no key. Use this page to decide where a change belongs.

## Catalog entries

An entry has a `kind`, a `name` and a `spec`. It looks like a Kubernetes object
but is not one: `kagent catalog apply -f` sends it to the gateway, not to the
cluster. This file adds a model and an MCP server:

```yaml
kind: Model
name: gpt-5
spec:
  provider: openAI
  params: {apiKey: $OPENAI_API_KEY}
---
kind: MCPServer
name: github
spec:
  servers:
    - name: github
      spec: {mcp: {host: https://api.githubcopilot.com/mcp}}
```

[The catalog API](#the-catalog-api) lists the other kinds.

## How an Agent names an entry

An Agent names an entry with a kind on the existing references:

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
harness's summarizer and memory models. The name is the gateway's own, such as
`Qwen/Qwen3-32B`, and has no namespace. For a wildcard entry like `claude-*`, an
Agent gives the full name of a model it covers. Admission stores both references
as written; the translator resolves them (`fetchModel` and `fetchMCPServer`).

| Entry | Sandbox calls | Compiled as |
| --- | --- | --- |
| Model | `http://llm.internal/v1` | An OpenAI model with that base URL, and a placeholder key |
| MCP server | `http://mcp.internal/<name>/mcp` | A Streamable HTTP remote MCP server at that URL, with no credential |

Each harness speaks to the gateway in its own format. Claude Code uses the
Messages API at `http://llm.internal`, Codex the Responses API at
`http://llm.internal/v1`, and the kagent runtimes chat completions. A kagent
runtime asks the gateway which endpoints a model prefers
(`GET /v1/models/<name>`) and switches to the Messages API when the model takes
only that. The Go and Python runtimes apply the same rule. Without an answer they
use chat completions: Go asks up to three times when it builds its model client,
and Python asks again with the next request.

The compiled addresses become the sandbox's egress destinations, like any other
model or MCP URL. Substrate's DNS relay answers `llm.internal` and
`mcp.internal` only for a sandbox whose egress policy allows the host, and the
egress gateway serves the request itself with the catalog's credentials.

## Limiting who can use an entry

A sandbox allowed `llm.internal` or `mcp.internal` can call every entry unless
the gateway's configuration says otherwise. An authorization rule limits an
entry, and can read the calling sandbox's identity from its certificate. This is
the `github` entry again, limited to Agents in the `team-a` namespace. Apply it
with `kagent catalog apply -f`:

```yaml
kind: MCPServer
name: github
spec:
  servers:
    - name: github
      spec: {mcp: {host: https://api.githubcopilot.com/mcp}}
  policies:
    authorization:
      rules:
        - source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/team-a/")
```

The identity is `worker-for-actor/<namespace>/<actor>`, with the Agent's
namespace. A Model takes the same rule in `spec.authorization`. A ModelPolicy or
MCPServerPolicy named `authorization` applies to every entry, on top of the entry's own.

These rules limit which sandboxes call an entry. They do not limit who edits the
catalog: that is the authorization of kagent's own API, and names are shared by
every namespace.

## The catalog API

`kagent catalog apply`, `list` and `delete` call the `CatalogService` gRPC API,
which passes each command through to the gateway's configuration API
(`/api/config/resources`). kagent stores nothing: the gateway owns the catalog
and keeps it in PostgreSQL.

An entry's `spec` is the gateway's own configuration. One file can hold several
entries, applied in order:

| Kind | Holds | Gateway resources |
| --- | --- | --- |
| `Model` | A model | `llm.model` |
| `VirtualModel` | A model that routes to other models. An Agent names it with `kind: Model` | `llm.virtualModel` |
| `MCPServer` | One or more MCP servers at one address, with their settings and policies | One `mcp.target` per server, an optional `mcp.settings`, and one `mcp.policy` per policy |
| `ModelProvider` | A provider that models refer to by name | `llm.provider` |
| `ModelPolicy` | A policy for every model, named for what it does | `llm.policy` |
| `ModelAPIKey` | A key for callers of the models. It needs the ModelPolicy named `apiKey`. A sandbox sends only a placeholder, so a policy that requires a key refuses every sandbox | `llm.apiKey` |
| `MCPServerPolicy` | A policy for every MCP server | `mcp.policy` |
| `ModelCatalog` | Model prices and limits. There is one, named `default` | `modelCatalog` |

The gateway serves the tools of an MCPServer's servers together, each prefixed
with its server's name. The API has one `CatalogResource` message for every kind,
and authorizes each call by the entry's kind and name.

Responses never carry a secret. kagent replaces each one, such as a provider's
key, with `<redacted>`. Applying an entry that still says `<redacted>` keeps the
secret the catalog holds in that place, so a listed entry can be edited and
applied again. The one exception is a ModelAPIKey the gateway generates: its key
is in the response to that apply, and never again. kagent finds secrets by field
name, so a literal inside a CEL expression is shown as written. Anyone who may
update an entry can also point its stored key at another address.

kagent finds an entry by its name. The gateway can store a model under an id that is
not its name, as its own UI does, and applying the entry keeps that id. If two models
share a name, a delete is refused, and an apply must set the `id` in the spec.

A listed entry has a `revision` that changes whenever the entry does. An apply or
delete can send it back as `expected_revision`, and fails with `ABORTED` when the
entry has another by then. An apply with an empty one only creates. Without the
field, as `kagent catalog` sends it, the last write wins. For most entries the
gateway checks the revision together with the write. An MCPServer is several
gateway resources without a revision in common, so kagent derives one from theirs
and checks it just before it writes. A change made between the two is overwritten.

The gateway's listeners, routes and own API (`traffic.*`, `frontend.policy`,
`ui.*`, `identity.apiKey`, `llm.settings`) are not exposed. All sandbox egress
runs through them, and the Substrate chart configures them.

Entries the gateway reads from its own config file are listed with source
`file` and cannot be changed through the API.

The gateway's configuration API requires mTLS and serves one client: the
controller, known by its pod identity certificate. The controller uses the same
certificate and CA for it as for Substrate's API. A NetworkPolicy in the
Substrate chart also admits only the controller to the API port. The gateway
cannot tell kagent's users apart, so kagent authorizes each call with its own
authorizer.

The UI uses the same API. The Models and MCP Servers pages have a Catalog tab, where
models, virtual models and MCP servers are created, edited as YAML and deleted. The
other kinds are only in the API and the CLI. An edit sends the revision it started
from, so it never overwrites someone else's change unseen. The editor completes and
checks fields against a copy of the gateway's schema
(`ui/scripts/generateCatalogSchema.mjs`). What it finds are only hints, because the
installed gateway can be another version: the gateway checks each write itself. The
agent and template forms offer catalog entries beside the Kubernetes ones. The tab is
hidden when the controller has no catalog.

## Agent status

A poller reads the catalog every `gatewayCatalog.pollInterval` (60 seconds by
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
part-way, and applying the same entry again completes it. The entry's policies
are written before its servers and removed after them, so a server is never
served without the rules that limit it. A failed poll keeps
the last snapshot, since an unreachable gateway says nothing about what its
catalog holds.

## Code

- References: [translator/references.go](../../go/core/internal/translator/references.go), [translator/modelconfig.go](../../go/core/internal/translator/modelconfig.go)
- Catalog client: [gatewaycatalog](../../go/core/internal/gatewaycatalog)
- Catalog service: [service/catalog](../../go/core/internal/service/catalog)
- Poller and warnings: [controller/catalog.go](../../go/core/internal/controller/catalog.go)
- Runtime format choice: [go/adk/pkg/agent/gateway_model.go](../../go/adk/pkg/agent/gateway_model.go), [kagent/adk/models/_gateway.py](../../python/packages/kagent-adk/src/kagent/adk/models/_gateway.py)
- API: [catalog.proto](../../proto/kagent/api/v1/catalog.proto)
