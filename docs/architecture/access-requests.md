# Access requests

An agent reports a blocker: something its task needs and cannot get itself, such
as an origin that egress policy does not allow. When controller state shows that
access is the cause, the report opens an access request in its session. The
session creator then has two ways to unblock the agent:

- **Allow for this session.** kagent grants the key to one session.
- **Allow for agent.** kagent shows YAML. The user applies it.

kagent never writes Agent policy. An access request has no status. The user
tells the agent when to try again.

```mermaid
flowchart LR
  A[Agent calls report_blocker] --> T{Triage}
  T -->|blocked| R[(Access request)]
  T -->|no block found, not grantable, or no host| N[Answer only]
  R --> S[Grant for one session]
  R --> Y[User applies Agent YAML]
  S --> M[User sends a message to the waiting task]
  Y --> M
```

## Report

Every harness gets the `report_blocker` tool from the actor MCP endpoint,
`/actor/mcp`, which accepts only actor credentials. The session, its creator,
and its Agent come from the actor identity, never from tool arguments.

The tool takes `target`, `error`, `reason`, and an optional `action`, all written
by the agent. Triage parses only `target`. kagent stores only a blocked report,
and only its `target` and `reason`. The `action` and `error` stay in the
transcript. The tool returns at once and does not pause the task.

| Result status | When | Message to the agent |
|---|---|---|
| `pending` | The report opened or joined an access request | Tell the user and end the turn. The user says when to try again. |
| `no_block_found` | Policy already allows the target | If the call went to another URL, report that URL. Otherwise treat it as an outage. |
| `not_grantable` | No grant can allow the target, or it names no host | Tell the user and end the turn. |

Each session can have 100 access requests. A report on a key that the session
already has joins that request and does not count again.

## Triage

There is one kind of access request, `egress`. Triage reads only controller
state. It never resolves, connects to, or fetches the target.

Triage reduces the target to an origin, the request's key, for example
`https://api.github.com:443`. The verdict is `blocked` when the session's
effective egress policy does not allow the origin, and `no_block_found` when it
does. The verdict is `not_grantable` for IP addresses and wildcards, which are
not one EgressPolicy origin. Any host an EgressPolicy accepts can be granted,
and the person who reviews the request decides whether to grant it.

The same check runs again when kagent shows a request and when a user grants it.

## Deduplication and lifetime

There is one access request for each session, kind, and key. A unique
constraint on `(session_id, kind, key)` makes the join atomic. A later report on
the key joins the request, and the request keeps the text of the first report.
Other sessions of the Agent open their own requests.

After a user allows the key, triage says `no_block_found` and the session opens
no new request for it. If someone later removes the grant or the policy, a new
report joins the old request again.

An access request lasts as long as its session. kagent deletes it when the
session is deleted, together with the session's grants.

## Visibility

Report text comes from inside one session, so the store filters access requests
on the session creator, not through the authorizer.

| Data | Written by | Who sees it |
|---|---|---|
| Access request: key | kagent | Only the session creator |
| Access request: target, reason | The agent | Only the session creator |
| Session grant: key, time | kagent | Only the session creator |

All RPCs refuse actor callers and session share holders. Both act as another
user, so they would see that user's report text and grants.

## API

`AccessRequestService` in `kagent.api.v1`:

| RPC | Who may call it | Behavior |
|---|---|---|
| `GetAccessRequest` | The session creator | Returns the request, its `session_access`, `agent_policy_yaml`, and `warning`. |
| `GrantForSession` | The session creator, with `create` on `SessionEgressGrant` | Stores the grant, then applies egress to the session's actor. |
| `ListSessionGrants` | The session creator | Returns the session's grants. |
| `RevokeSessionGrant` | The session creator | Removes the grant and applies egress to the actor. |

Other users get `NotFound`, so request and session IDs do not leak.

Each RPC requires only an authenticated user at the gRPC layer. The service then
does two kinds of check:

- **`create` on `SessionEgressGrant`** in the Agent's namespace, for
  `GrantForSession` and `can_grant`. kagent asks its `auth.Authorizer`. This is
  not Kubernetes RBAC. The default authorizer allows every authenticated user.
  An operator can give this right to users who cannot change the Agent, so they
  can unblock their own sessions. A user with `update` on the Agent does not get
  it automatically. The resource name is the request's key, such as
  `https://registry.example.com:443`, so an authorizer can limit which origins
  a user may grant.
- **Ownership**, for everything. The store returns an access request and
  session grants only to the session creator. `RevokeSessionGrant` needs no
  other right, because less access is always safe.

Kubernetes RBAC applies only to "Allow for agent": the user applies the YAML with
their own credentials.

`session_access` tells how the key stands in the request's session.

## Allow for agent

`GetAccessRequest` returns `agent_policy_yaml` to the session creator. A user
who cannot change the Agent can give the YAML to an Agent owner. The Agent
change is a comment, so `kubectl apply -f` of the whole text works:

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: release-checker-egress-1a2b3c
  namespace: kagent
spec:
  destinations:
    - origin: https://api.github.com:443
# Then add the policy to Agent kagent/release-checker:
# spec:
#   egressPolicyRefs:
#     - name: release-checker-egress-1a2b3c
```

The policy name is `<agent>-egress-<hash>`, where the hash is the first six hex
digits of the origin's SHA-256. For a cluster-internal origin, such as `*.svc`,
`*.cluster.local`, `*.internal`, or `kubernetes.default`, `warning` tells the
user that the agent can then reach a service inside the cluster.

## Allow for this session

A session grant allows the key for one session's actor only. Other sessions of
the Agent stay blocked.

```mermaid
sequenceDiagram
  participant U as User
  participant S as AccessRequestService
  participant DB as PostgreSQL
  participant A as Actor
  U->>S: GrantForSession(request)
  S->>DB: insert session_egress_grant
  S->>A: EnsureActorEgressPolicy
  U->>S: RevokeSessionGrant(session, key)
  S->>DB: set session_egress_grant.revoked_at
  S->>A: EnsureActorEgressPolicy
  S->>DB: delete session_egress_grant
```

kagent stores the change before it applies egress, and skips a missing or
replaced actor. A new actor gets the stored policy when kagent creates it. If
the apply fails, the RPC returns `Unavailable` and the user sends it again.

A revoke sets `revoked_at`, which removes the grant from the policy, and deletes
the row only after the actor takes the change. Until then, `ListSessionGrants`
shows the grant with `removal_pending`. A new grant of the same key clears
`revoked_at`.

A session grant stays until a user removes it or the session ends. Grants stop
when the Agent is deleted or recreated: kagent lists them as dropped and refuses
new ones. [Merge](#merge) tells when kagent ignores a grant. Forks and scheduled runs start new sessions, so they do not get the
grant.

## Without the UI

A turn that opens an access request ends `AUTH_REQUIRED` with an
`access_request` payload. See
[Waiting on access](human-in-the-loop.md#waiting-on-access). A client gets the
state and the payload through streaming, `GetTask`, or a push notification.

To continue, the client calls `GrantForSession` on `AccessRequestService`, or
the user applies the Agent YAML. Then the client sends a message to the same
task. The message starts a new turn in the same native conversation. A message
without a grant also continues the task, for example to give the agent a
different instruction.

A scheduled run stays running until a message continues its task, or the run
gets `TIMED_OUT`. A parent agent gets this tool result:
`<agent> is waiting on access to <key> (request <id>).`

kagent does not have other client support yet, such as CLI commands or a notice
when a scheduled run waits.

## Merge

kagent reads a runtime instance's egress policy by its ID and a revision. The ID
lets two sessions on one revision differ. The caller names the revision because
a [session upgrade](runtime-and-lifecycle.md#upgrading-a-session-to-a-newer-revision)
applies the target revision's policy and runs the target for a settle window
before it commits the new prepared revision. The instance must pin that
revision, as its prepared revision or its pending upgrade target. Triage, a
grant, and a revoke read the upgrade target while one is pending. Sandboxes use the
same read and have no session grants. The merge applies, in order:

1. The revision base.
2. The Agent grants that fit beside the base.
3. The session grants that are not revoked, while the Agent identity is active.

The merge drops a session grant, with a reason, when:

- The base or an Agent grant already allows the origin. Substrate applies only
  the most specific rule for a host, and the Agent's rule must win so its
  credentials stay.
- The origin conflicts with the result, for example HTTP on a port that uses
  HTTPS.
- The Agent was deleted or recreated. This drops every session grant.

kagent computes the reason on each read and never stores it, so it follows
later policy changes.
