# Egress policies

`EgressPolicy` grants an Agent or standalone sandbox additional network access:
HTTP(S) origins the gateway intercepts, and TLS it forwards without decrypting.
An Agent selects policies through `spec.egressPolicyRefs`; a SandboxTemplate
selects them through the same field. References resolve in the workload's
namespace. Policies are managed through the Kubernetes API.

A reference may also set `kind`, and `group` with it. Omitted values select an
EgressPolicy; any other kind grants nothing and reports reason `InvalidKind`.
Names are unique within the list, whatever their kind. Before you roll back to
v1.0.x, remove references to other kinds: that controller selects the
EgressPolicy with the same name.

AgentTemplate owns reusable behavior, and Harness owns how it runs. Neither
selects egress policies. This lets two Agents reuse a template while granting
different access for their tasks. A shared child template contributes its
inferred model, MCP, and artifact destinations, but cannot select additional
policies. The root and all shared children execute in one Actor and share its
complete grant; there is no per-child network isolation.

## Grant access for a task

For example, a dependency-installation policy can grant access to registries:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: node-dependencies
  namespace: team-a
spec:
  destinations:
    - origin: https://registry.npmjs.org
    - origin: https://nodejs.org
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: code-reviewer
  namespace: team-a
spec:
  template:
    ref:
      name: code-review
  harnessRef:
    name: codex
  egressPolicyRefs:
    - name: node-dependencies
```

An origin is a scheme, DNS name, and optional port. Omitted ports mean 443 for
HTTPS and 80 for HTTP. Every path on that origin is allowed. URL paths, queries,
fragments, user information, IP addresses, and non-HTTP protocols are rejected.
A wildcard replaces exactly one leftmost label: `https://*.example.com`
allows `api.example.com`, but neither `example.com` nor `a.b.example.com`.
`*` and `*.com` are not accepted. Redirects and downloads from other origins
require their own grants. A registry grant is not a guarantee that every
package's install script or release download can reach its dependencies.

For a standalone sandbox, select the policy on its template:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: SandboxTemplate
metadata:
  name: node-tools
  namespace: team-a
spec:
  workload:
    image: registry.example.com/tools@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  substrate:
    workerPoolRef:
      name: default
    snapshotPolicy:
      location: s3://example/snapshots/
  egressPolicyRefs:
    - name: node-dependencies
```

Each workload can select up to 16 policies, each containing 1–64 destinations.
Every hostname and port of a [`tlsPassthrough`](#pass-tls-through-the-gateway)
entry counts as one destination toward that limit, repeats included.
Grant admission combines them with inferred integration access, removes equivalent
origins, and orders the result deterministically. The final Actor policy is
limited to 256 rules. References are additive; they cannot restrict inferred
model, MCP, artifact, or control-plane access. No references means no additional
access. A standalone sandbox with no references has no allowed egress.

## Call an API with a credential

Each destination can list `rules`. A rule names a header, an optional prefix,
and a credential source: a Secret in the same namespace, an
[Actor JWT](credential-injection.md#actor-jwt-authentication), a
[token exchange](credential-injection.md#token-exchange), or an
[external credential provider](#use-an-external-credential-provider). A rule
applies to every request to the destination's origin. Rules require an exact
HTTP(S) origin. HTTP supports in-cluster services whose transport is secured by
a service mesh; the gateway injects the credential without exposing it to the
guest:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: ticket-api
  namespace: team-a
spec:
  destinations:
    - origin: https://tickets.example.com
      rules:
      - header: Authorization
        prefix: "Bearer "
        secretKeyRef:
          name: ticket-auth
          key: token
    - origin: https://search.example.com:8443
      rules:
      - header: X-API-Key
        secretKeyRef:
          name: search-auth
          key: api-key
```

The gateway sets the header value to `prefix + secretValue`. Prefixes are literal:
include the trailing space in `"Bearer "`. Omitting the prefix or setting it to
an empty string uses the Secret value directly, as with an API-key header.

A destination can list up to 16 rules, one per header, when an API needs more
than one credential on every request. Header names must be unique, ignoring case:

```yaml
    - origin: https://tickets.example.com
      rules:
      - header: Authorization
        prefix: "Bearer "
        secretKeyRef:
          name: ticket-auth
          key: token
      - header: X-Tenant-Key
        secretKeyRef:
          name: ticket-auth
          key: tenant-key
```

The single-rule `authentication` field is deprecated. It is still accepted, but
a destination cannot set both `authentication` and `rules`. To migrate, move the
`authentication` object into a one-item `rules` list.

Create these Secrets separately. Policy resolution validates that each Secret and key
exists, but persists only the reference. Substrate's credential provider fetches
the value and the gateway replaces the request header. Scripts and SDKs must
send that header, using an inert placeholder:

```sh
curl -H 'Authorization: Bearer kagent-credential-injected' \
  https://tickets.example.com/tickets
curl -H 'X-API-Key: kagent-credential-injected' \
  https://search.example.com:8443/search
```

The gateway replaces an existing header; it does not add a missing one. Policy
selection does not automatically configure arbitrary tools or environment
variables. Clients must honor the projected gateway trust bundle. See
[credential injection](credential-injection.md) for provider namespace grants,
CA setup, inferred SDK placeholders, and rotation behavior.

### Use an external credential provider

A destination can instead name a credential provider registered with the
Substrate egress gateway, for credentials that do not live in a Kubernetes
Secret, such as short-lived tokens minted per request:

```yaml
spec:
  destinations:
    - origin: https://api.github.com
      rules:
      - header: Authorization
        prefix: "token "
        credentialProvider:
          name: github-app.example.com
          path: my-org/token
```

Kagent compiles this to `ate-secret://<name>/<policy namespace>/<path>`; the
policy above in `team-a` yields
`ate-secret://github-app.example.com/team-a/my-org/token`. The gateway sets the
header to `prefix + value`, where the value is what the provider returns.
`secretKeyRef`, `actorJwt`, `credentialProvider`, and `tokenExchange` are
mutually exclusive.

The administrator registers providers with the Substrate egress gateway. Kagent
keeps no list of its own: any namespace can name a registered provider, and
naming one the gateway does not know fails the request at the gateway. Two
rules keep one provider safe to share between teams:

- **Built-in providers cannot be named.** `k8s.io`, `kagent.dev`, and names
  under `kagent.dev` are reserved, so a policy cannot reach the Kubernetes
  Secret or caller token providers through this field.
- **The namespace cannot be chosen.** The first path segment is always the
  namespace of the EgressPolicy. `path` is one or more segments of letters,
  digits, `.`, `_`, and `-`, each starting with a letter or digit, separated by
  `/`. Empty, `.`, `..`, and percent-encoded segments are refused, so a policy
  cannot produce a URI for another namespace.

The API server rejects a policy that breaks either rule at admission. Kagent
does not check that the provider is registered or that the credential exists;
either failure fails the request at the gateway.

See [credential injection](credential-injection.md#external-credential-providers)
for the provider contract and how to register one.

Bindings use the complete origin and a case-insensitive header name. Different
ports can use different credentials. Identical bindings merge; conflicting
Secret references or prefixes for the same origin/header hold new grants.
Pinned integration bindings take precedence over additional grants. Caller-token passthrough
cannot share its origin with static gateway credentials. Routing, framing,
hop-by-hop, proxy-authentication, and Cookie headers cannot carry credentials.
At most 16 credential headers are supported per origin.

`RemoteMCPServer.spec.headersFrom` applies the same credential-header rules to
Secret-backed entries during Kubernetes admission. Literal and ConfigMap-backed
headers do not use gateway credential injection. A server may configure up to
64 headers, with names of at most 256 characters.

An exact credential-bearing rule wins over a matching wildcard rule. Credentials
are never attached to wildcard rules or implicitly copied to other ports or
schemes. HTTP and HTTPS cannot both use the same hostname pattern and port,
because Substrate cannot distinguish that rule selection.

## Pass TLS through the gateway

The gateway intercepts every HTTPS destination: it ends the client's TLS
connection with its own certificate so that it can authorize each request and
inject credentials. A client that pins its server's certificate authority
rejects that certificate, and a protocol over TLS that is not HTTP has nothing
for the gateway to read. For these, list the server under `tlsPassthrough`:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: build-cache
  namespace: team-a
spec:
  destinations:
    - origin: https://registry.npmjs.org
  tlsPassthrough:
    - hostnames:
        - cache.example.com
      ports:
        numbers:
          - 443
```

An entry grants each hostname on each port. Hostnames follow the rules of an
origin's DNS name, including the leftmost-label wildcard. `ports.numbers` is
required and lists 1–16 ports; there is no default port. `destinations` is
optional when a policy has a `tlsPassthrough` entry.

The gateway matches a connection once, on the server name and port of its TLS
handshake, and forwards the bytes unchanged. Passthrough therefore gives up
what interception provides:

- The gateway cannot authorize, record, or change individual requests. Any
  path on the server, and any protocol inside the connection, is reachable.
- An entry has no `rules`. No credential is injected, so a credential the
  client needs must already be in the runtime.
- A connection that sends no server name, or that starts in cleartext and
  upgrades to TLS, does not match.
- Removing a grant stops new connections only. A connection that is already
  open continues until either side closes it or the actor is suspended.
- The server name is the only name the gateway sees. Where several sites
  share an address, as behind a content delivery network, a client can name a
  granted host in the handshake and another site in the request inside it.

One hostname and port has one protocol. The API server accepts a policy that
passes through a hostname and port it also lists as an HTTP(S) destination,
but the policy grants nothing: an Agent or SandboxTemplate that selects it
reports `InvalidEgressPolicy`. Across policies, or against an inferred model,
MCP, artifact, or control-plane origin, the same clash is an
`EgressGrantConflict`.

A wildcard and an exact hostname it covers do not conflict. Substrate applies
the more specific rule, whichever of the two is passed through.

Prefer an intercepted destination whenever the client can trust the gateway's
certificate authority.

## Preparation and lifecycle

KRT watches selected policies and their Secrets independently of runtime
compilation. Each policy resolves separately. A missing or deleting policy,
missing Secret key, or invalid policy contributes no access; grants from the
remaining policies are still considered. Invalid reference names or more than
16 references revoke all additional access. Grant errors never block runtime
compilation or change revision identity.

Both Agent and SandboxTemplate expose an independent `EgressPoliciesApplied`
condition:

| Status | Reason | Meaning |
| --- | --- | --- |
| True | `Applied` | All requested grants are admitted. |
| False | `EgressPolicyNotFound` | A referenced policy is missing or deleting. |
| False | `InvalidEgressPolicy` | A policy, Secret reference, credential provider, or reference list is invalid. |
| False | `InvalidKind` | A reference names a kind other than EgressPolicy. |
| False | `EgressGrantConflict` | New grants are held; still-requested, compatible previous grants remain. |

Messages identify affected policies and conflicts. A conflict takes precedence
when there are also resolution errors. This condition never affects `Ready` or
`ResolvedRefs`; missing policies no longer fail runtime reference resolution.
It reports admission from the controller's current inputs, not acknowledgement
that every actor has received the update.

Runtime revisions retain the integration access inferred from models and tools,
including credential references and caller-token passthrough constraints. This
pinned access is the revision's base.
The combined additional access from a source's referenced EgressPolicies is its
`EgressGrant`: destinations it may contact and credentials the gateway may inject.
Reconciliation and source definition structs carry it as `EgressGrant egress.Access`.
Revision identity covers compiled runtime inputs and the owning Kubernetes UID.
The full source specification is preserved as provenance for the first preparation
of that revision. Explicit policy grants and policy references do not enter
revision identity.
Changing a grant or its Secret reference does not prepare a new runtime image.
Secret values remain outside compiled inputs; the gateway handles value rotation.

The elected controller's Agent and SandboxTemplate reconcilers resolve current
grants independently of runtime compilation. A missing Harness, AgentTemplate,
or WorkerPool cannot freeze a revocation. Each preparation queue is the sole
writer of its source definition's grants in PostgreSQL. Definition updates
persist admitted grants and retire replaced Kubernetes UIDs atomically.

The stored grant set is the last good set: valid on its own and compatible with
the desired revision's base when compilation succeeds. If the complete candidate
conflicts, preparation retains only previously admitted destinations and identical
credential bindings that are still requested, filtering any that conflict with
the desired base. Removals apply immediately; all additions wait until the
conflict is fixed. A new Kubernetes UID inherits no grants. When unrelated
compilation fails, admission checks grants on their own and still applies
revocations.

A single store transaction records the runtime revision and, when ready, promotes it if
the active source still desires it. Failed runtime preparation preserves
the last successful revision while continuing to update source grants.

Effective policy is computed when read: the revision's pinned integration access
is merged with grants from its active source UID. Retired or replaced identities
contribute no grants. There is no separately published per-revision policy and
no notification needed when a revision is recorded: every read joins against
the current persisted grants, including for newly recorded revisions.

Every preparation persists the source definition, then pages its allocated actors
across all retained revisions and Kubernetes UIDs and applies effective policy
with at most 16 actor updates in parallel. Unchanged policies skip the Substrate
write. Failures return to the existing preparation queue, which retries the whole
source with exponential backoff even when grants have not changed. Slow actor
updates therefore delay further work on that preparation queue. Startup replays
every Agent and SandboxTemplate through preparation; no separate actor sweep is
needed.
After its input cache syncs, Agent preparation also enqueues stored definitions
whose Agents are absent from watched namespaces. Retired identities are included
only while they have non-deleted instances, so a restart retries interrupted
revocations without re-enqueueing every historic source. Agent deletion does not
need a finalizer. SandboxTemplate preparation retains its existing
finalizer until retirement and actor updates succeed.

Running and suspended actors receive updates without replacement or a new
invocation. Missing or invalid policies and Secrets revoke only the affected
policies' grants. Actors on older revisions can have different pinned access:
their effective policy drops only the destinations or credentials that conflict
with that base, caller-token origins, or combined limits. Nonconflicting grants
remain. The pinned base always wins; dropping a credential retains its network
destination if the destination itself is compatible. Missing revisions or malformed persisted inputs return errors and
block execution.

New Sessions and sandboxes pin the latest successful runtime revision, including
while a configuration edit is unresolved, preparing, or failed. Initial creation
still requires a successful revision. Existing instances and checkpoint forks
retain their runtime configuration.

[Shared model/MCP namespace policies](cross-namespace-references.md) constrain
compilation. If `allowedNamespaces` no longer permits a reference, recompilation
fails but the Agent's last successful revision remains available for new sessions.
Existing sessions retain their pinned revision. An Agent without a successful
revision cannot create sessions.

Create, creation retries, and resume load and apply the effective policy from
persisted revision inputs and source grants. They do not read or translate
Kubernetes policy. The workflow creates a suspended Actor and installs its
`default` egress policy before it can
run; a fork cannot restore an old policy from a snapshot. Applications read the
Substrate policy version before loading intended policy, then write using its UID
and version preconditions. Conflicts reload both. After applying, they recheck
intended policy to catch updates whose actor discovery raced with creation.
Missing revisions or malformed persisted inputs block execution and are retried.
No database transaction or lock is held across Substrate calls.

Policy convergence is asynchronous: a Kubernetes write is not a synchronous
revocation barrier. Once the gateway observes the changed policy, subsequent
requests use it. An update does not cancel a request already in flight. Golden
Actor preparation and artifact-startup egress are separate from this API's runtime
Actor access.

## Authorization and scope

Policies are namespace-scoped configuration. Administrators can grant separate
RBAC permissions to author EgressPolicy objects; kagent's controller needs only
get/list/watch. Workload authors who can select a policy in that namespace can
use its grant. There is no separate per-policy `use` authorization check. Treat
the namespace as the sharing boundary for selectable policies and credentials.

The same trust-boundary consideration applies to existing ModelConfig and
RemoteMCPServer Secret references. This resource does not turn the namespace
into a per-workload Secret isolation boundary. Credential injection keeps values
out of compiled inputs; it does not prevent an allowed destination from echoing
credentials back to a client. Do not grant credentials to destinations that
should not receive or disclose them.

This API intentionally does not expose Substrate rule effects, raw TCP/SSH,
TLS passthrough, OAuth exchange, request signing, cross-namespace references,
or unrestricted public-internet access. Substrate remains the enforcement
backend; kagent exposes task-oriented reusable grants and static authentication.

## Credential reference status

`EgressPolicy.status.conditions` reports `ResolvedRefs` for credential Secret
references. Missing Secrets and missing keys have distinct reasons. The condition
updates when Secrets change and carries the policy generation it describes.
Policies without Secret references report `ResolvedRefs=True`.

Resolution confirms object and key existence, including keys with empty values.
It does not validate credentials, grant admission or remote connectivity. Request
time credential resolution and the workload's `EgressPoliciesApplied` condition
remain independent.

`RemoteMCPServer` reports the same condition for Secret and ConfigMap header
references, including when discovery is disabled or `actorJwt` is configured.
Its `Accepted` condition continues to report discovery results independently.
