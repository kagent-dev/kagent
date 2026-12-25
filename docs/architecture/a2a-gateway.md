# A2A Gateway

The public gateway implements the upstream A2A handler for message send/stream,
task get/list/cancel, and subscription. It also serves the extended Agent Card
compiled into the Agent's latest successful revision (or the pinned revision of a shared conversation).

[Sending a Message to an Agent](agent-send-message.md) traces a send from the
client to the Actor and back.

## Routing and execution

The public endpoint is a named `Agent`. HTTP selects it through
`/agents/{namespace}/{name}`; gRPC uses the standard A2A `tenant` field,
`namespace/name`. A nonempty HTTP request tenant must agree with its URL.
Actor addresses and runtime credentials remain internal.

Agent selection belongs to the transport boundary. The HTTP adapter binds the
URL's Agent after JSON-RPC decoding, while the gRPC SDK reads the request tenant.
Both supply the same SDK routing metadata to the gateway; Session and task
routing do not depend on which transport carried the request.

`Session.id` is the public A2A `contextId`. A send with no context or task ID
creates a conversation from that Agent. A context ID continues the corresponding
session. A task ID alone resolves its session; if both IDs are present they must
agree. Every operation verifies that the session belongs to the endpoint's Agent
and that the caller owns it or holds an appropriate session share. A share cannot
create conversations here; one that names a fork checkpoint lets its holder fork
through `CheckpointService.ForkSession`
([forking through a share](persistence-checkpoints-and-forks.md#forking-through-a-share)). Task-only get, cancel, and subscribe use globally unique task
IDs. ListTasks without a context lists only authorized conversations of that Agent;
a share restricts the list to its own conversation. Authorization precedes totals
and pagination. Card discovery does not create a session.

The gateway resolves the transport's Agent route and owns actor communication:
send, cancel, live subscription, connection cleanup, and response recovery. The
Session `InteractionService` owns authorization, Session resolution, dispatch
reservations, and persisted task reads. It receives the selected Agent explicitly
and verifies Session membership before returning a target or task. It has no actor
client. These operations form the persistence boundary for a separate API service.

The service prepares a send by creating or resolving its Session and reserving a
dispatch, or returning the task for an already accepted initial message. The gateway
forwards the reservation to the actor and asks the service to release it afterward.
The store enforces acceptance and revocation atomically; no database lock is held
across an actor call. Cancellation and subscription preparation return an authorized
Session target and stored task. The gateway serves terminal cancellations and
quiescent subscriptions from storage without contacting the actor.

Ownership and share policy stay private to the services; callers never select
authorization verbs. Result recovery uses the original operation's permissions.
Shared listings are restricted to one conversation and denied Sessions are filtered
before pagination. Public Agent Card URLs and SDK transport handling belong to the
gateway.

The runtime owns execution and persists updates through the private gRPC
`TaskStoreService`. The gateway owns each caller's observation connection.
Disconnecting a client or gateway does not cancel the native runner or remove
its persistence writer. Public authentication and authorization stay in the
API services; the runtime SDK serializes execution and continues waiting tasks.

```mermaid
flowchart LR
    CLIENT[client] --> GATEWAY[public A2A gateway]
    GATEWAY -->|resolve / reserve / stored reads| INTERACTIONS[Session interaction service]
    GATEWAY -->|send / cancel / live subscribe| RUNTIME[agent A2A runtime]
    RUNTIME -->|private TaskStore gRPC| API[API]
    API --> DB[(PostgreSQL)]
    INTERACTIONS -->|queries / transactions| DB
    DB -->|idle session| WORKER[Session lifecycle worker]
    WORKER --> SUBSTRATE[Substrate suspend]
```

## Durable ordering

The SDK creates a task through CreateTask and applies versioned UpdateTask saves.
With `sessions.incrementalArtifactSaves` enabled, a save that only adds, extends,
or replaces one artifact carries that artifact update without the task, and the
controller applies it to the task it stored. A streamed chunk then costs its own
size on the wire, not the size of the task. Every other save carries the complete
task, which the controller checks against the result of applying the event to
its stored copy. The controller reports the setting in each CreateTask, GetTask,
and UpdateTask response, and a runtime omits the task only while the last
response it received reported it. A controller that predates the setting never
reports it, so runtimes send it the complete task on every save. The controller
accepts a save without the task whatever the setting, because a runtime may act
on a response from before the setting was disabled.
Native work waits for the initial active task save, so lifecycle operations cannot
miss an execution that has already started. Immutable storage mutation receipts
allow lost save responses to be retried without duplicating history. Both SDKs persist intermediate updates
before streaming them. Public task history remains synthesized from the retained
messages and artifacts; this is not an exact replay archive of every wire event.

The final waiting or terminal save is staged until native cleanup is complete.
The runtime acknowledges that exact version, and the store publishes task state
and history in one transaction. Clients can read completion even when runtime
suspension is slow, unavailable, or has not started. TaskStore performs no
runtime lifecycle calls and runs no background workers.

An independent Session lifecycle worker suspends the Actor after waiting and
terminal work alike and records the matching snapshot. A new turn can supersede idle
work that has not been claimed. Once claimed, suspension blocks new execution,
explicit lifecycle changes, and checkpoint capture until its outcome is recorded.
The gateway obtains a dispatch reservation from the interaction service before forwarding input. A reservation
blocks idle work, checkpoint capture, and explicit lifecycle operations until the
runtime saves an active task. Continuations may first save input while waiting;
the reservation stays held until their active save. Each attempt expires after two
minutes, and late first saves are rejected before native work. This timeout never
transfers permission to execute running native work.

The interaction service waits up to ten seconds for a claimed idle operation before forwarding.
A rejected send carries A2A `ErrorInfo.metadata.reason=KAGENT_SEND_NOT_ACCEPTED`
(and `retryAfterMs=100`) only if no dispatch occurred, or the unused attempt was
atomically revoked and its input was never persisted. Clients may retry that
response with the same message. They must not blindly retry transport errors.
Persistence and revocation serialize on the session; an ambiguous outcome stays
an error, and previously accepted input is recovered only from its own saved task.
Uncertain issued work remains claimed; it cannot safely be reassigned just because
a timeout expires. It blocks new execution but never hides completed task results.

Checkpoint readiness is separate from task completion. Creating a checkpoint
requires `expected_head_task_id`, the terminal task the caller intends to capture.
The store checks that boundary atomically. `FailedPrecondition` includes a
`google.rpc.ErrorInfo` in domain `kagent.dev`: `KAGENT_CHECKPOINT_SNAPSHOT_PENDING`
permits retry with the same request and task IDs; `KAGENT_CHECKPOINT_CONVERSATION_ADVANCED`
requires refreshing the conversation and choosing a new boundary. The UI retries
only the pending reason, for at most 30 seconds. A checkpoint reservation
blocks both new turns and idle lifecycle work while the snapshot is retained.

The persistence model enforces:

- one non-quiescent task per session history;
- task-ID uniqueness and optimistic version checks;
- idempotent retries of the same storage mutation; and
- an exact snapshot identity and history sequence for each checkpoint.

Tasks contain current materialized A2A state. Complete message history is rebuilt
from ordered event rows, not stored as one history blob.

Actor communication is implemented in
[`go/core/internal/a2agateway`](../../go/core/internal/a2agateway). Authorization and
persistence operations live in
[`go/core/internal/service/session`](../../go/core/internal/service/session).

## Runtime SDK adapters

Go uses the SDK's local execution manager. The runtime executor's call interceptor
admits one send at a time and frees that slot before it settles the boundary, so
a client that sees a terminal task can send again at once. The SDK's own
`MaxExecutions` limiter is not used: it frees its slot only after settlement.
Cancellation uses its separate path, so it remains available while work runs.
The SDK's cluster workqueue is not enabled: with a single execution slot, that
queue also rejects cancellation while work is running.

Python (minimum SDK 1.1.5) uses the SDK's request queues and an `asyncio.Lock` to
serialize native work across tasks in one actor. Busy requests are rejected at
the handler; simultaneous requests that passed that check serialize at the lock.
Its `save(task)` adapter tracks expected versions per request and chooses ordinary
CreateTask or UpdateTask. Cancellation refreshes its version when it takes over
the SDK writer, after any in-flight execution save. Waiting task state is copied before the SDK mutates its
cache, preserving the original question for native approval/input validation.

Both adapters persist an initial active event before native work, stop execution
on persistence failure, and wait for native cleanup before settling a boundary.
Go runtime writes use the store's bounded retry context independently of SDK
execution cancellation. An executor error can cancel an intermediate save as
well as the subsequent failure update; both must finish against known versions
before cleanup can publish the failed task and permit suspension.
Go uses the SDK cleanup callback; Python withholds the final event until its native
runner returns. Snapshot work runs independently after publication.
Substrate self-suspend is planned. Moving suspension into the runtime after native
cleanup and final persistence may remove the API-side worker and settlement
handoff. Current Go ADK cancellation and SDK-generated failures can save final
state before cleanup, so `SettleTask` remains until those ordering guarantees hold.

SDK upgrades must run the real gRPC/PostgreSQL fixtures covering failed saves,
cancellation, continuation, disconnects, and slow subscribers.

## Reconnect and client behavior

The core MCP `list_agents` tool returns authorized `{namespace, name}` references
that can be passed directly to `invoke_agent`. It accepts optional `namespace`,
`page_size` (0 for all, or 1–100), and `page_token` arguments. Authorization scope
filtering precedes pagination, using the same Agent service and cursors as gRPC.
Both text and structured results include `agents` and `next_page_token` when
another page exists. Discovery does not require an existing Session and does not
guarantee readiness or invocation permission.

The core MCP `invoke_agent` tool accepts either `session_id` to continue an
existing conversation or `agent: {namespace, name}` to start one. An Agent target
sends the message through A2A without a context or task ID, so the gateway owns
Session creation, authorization, and initial-message deduplication. Reuse the
same `message_id`, Agent, and message when retrying creation. Supplying an unknown
`session_id` returns an error. Synchronous results and completed MCP task results
include the assigned Session and A2A task IDs in structured content.

Get/List serve committed state without waking the runtime. Subscribe returns
current stored state for quiescent tasks; otherwise the runtime supplies its
initial task followed by live updates. If completion races subscription setup,
the gateway recovers the committed public result through the interaction service. Unary sends also recover the
task containing the input if suspension interrupts the response; ambiguous message
IDs and protocol errors are not recovered. Cancellation recovers only a terminal
task. An interrupted request with unfinished work
still returns an error. Clients can replace their
projection with that current task and apply subsequent upstream A2A updates.
There is no event cursor or promise of replaying every previous token event.
For an initial send with neither context nor task ID, the authenticated creator,
Agent, and message ID form the creation retry key. Repeating that request reuses
the conversation. Dispatch checks its persisted input under the session lock;
an accepted message returns its task (or subscribes to ongoing work) without a
second execution. A retry may still fail while creation or lifecycle work is in
progress; keep the same message ID to retry it. A new message ID starts a new
conversation. Replaying an accepted task-opening message in an existing context
also reuses its task. Messages that specify a task ID continue that task and do
not gain this guarantee; use GetTask or SubscribeToTask after an ambiguous response.
Storage RPC retries remain internal to the runtime adapter and have a separate
guarantee.

For an accepted opening, blocking unary SendMessage waits up to 30 seconds for a
published terminal, input-required, or auth-required result. If the task is still
working or its events remain unpublished, expiry returns a JSON-RPC internal error
(`-32603`, reason `KAGENT_REPLAY_WAIT_EXPIRED`), not a successful task snapshot.
The `ErrorInfo` metadata includes `taskId` so clients can call `GetTask` even if
they lost the original response. The timeout does not cancel the turn or dispatch
the accepted input again.
A shorter caller deadline still applies. New sends have no replay wait budget.

With automatic recovery enabled, a unary or streaming replay of an active task without
`returnImmediately: true` first
attempts the existing authorized recovery check once. A healthy Actor is left
alone; after a confirmed crash the gateway reads the stored outcome. If the
caller cannot revert the Session, the ordinary replay wait still applies. The
recovery attempt (10 seconds, plus a status read of up to 5 seconds on error)
precedes the completion wait; an admitted recovery can outlive the caller.
Immediate unary replays skip the check and return the saved snapshot. Streaming
replays never inherit the unary completion deadline.


The scheduler records its single dispatch attempt before sending, using a message
ID prefixed with `scheduled-run/`. After an uncertain send it only looks for the
task holding that message ID in stored history; it never sends again. A send the
Session explicitly refused started no work, so that execution returns to pending
and is sent again on a later attempt until its deadline. The prefix
is reserved for the in-process control plane: the session service rejects it from
every other caller, so a Session's creator cannot plant a task the scheduler would
adopt.
A crash between claiming and sending can therefore leave an execution unresolved
until its deadline, when normal timeout cleanup runs.

A ScheduledRun may target an existing Session instead of an Agent. Every
execution then sends its prompt to that Session as its own task. Pending
executions are the Session's queue: the scheduler leases an execution only after
every older unfinished execution of the same Session has settled, or once its own
deadline passes, and a send refused because the Session is busy is retried. A
send that failed without a refusal is retried too, once the Session's dispatch is
released and its history holds no such message, which proves the runtime never
accepted it. An occurrence that comes due while an earlier execution of the same
schedule is unfinished is skipped rather than queued, since it could only wait
out its deadline unsent; manual triggers and other schedules still queue. Turns
sent by other callers are not queued and may run between executions. At its
deadline the scheduler cancels only that execution's task; it never suspends or
deletes a Session it did not create. If the task cannot be stopped, the scheduler
asks for a crash-verified revert when `sessions.automaticRecovery` is on, since a
revert discards the interrupted turn. Either way, two minutes past the deadline
it records the execution as timed out so later executions are not blocked behind
it. Executions fail once the Session's runtime is lost. A schedule's target never
changes, so deleting the Session, by request or by idle expiration, deletes its
schedules in the same transaction and keeps their execution history. A Session
with a schedule that is not paused is exempt from idle expiration; schedule
creation and idle admission lock the same Session row, so neither can miss the
other.

Codex and Claude reserve their native session while approval/input is pending.
Their local executor interceptor rejects input for another task before SDK
execution. Other harnesses retain their existing policy for parked tasks. All harnesses permit at most one active execution.

## Runtime authority

Actor and user calls use the same controller listener (`server.bindAddress`,
`:8083` by default). Actor calls require a Substrate-issued Actor JWT in
`Authorization`. Go and Python controller clients send `Bearer placeholder`;
the exact control-plane origin's egress rule replaces it with a five-minute JWT
bound to the `kagent-runtime` audience. Other destinations receive no runtime JWT,
and this rule does not grant network access to sandboxes that cannot already
reach the control plane.

HTTP, MCP, and gRPC use the same `auth.AuthProvider`. It selects the Actor JWT
verifier using the issuer or actor claim, then binds the verified identity to the
current session's atespace and Actor UID. Invalid or stale actor credentials never
fall back to user authentication. `Principal.RuntimeBinding` identifies the verified
runtime's Session. Its `CreatorID` selects that Session's data partition and does
not grant the creator's permissions. Human and service-account callers have no
runtime binding. The bound Agent is resolved through the verified Session.

`Principal.ID` always identifies the caller. `UpstreamAuth` receives the destination
Session ID separately; principals do not carry agent names or destination IDs.

Services authorize resources through `auth.Authorizer` / `CollectionAuthorizer`.
The default actor policy permits reading its own Agent, listing only that Agent,
and reading, sending to, or updating its existing Session. Session collections
filter out every other session before pagination, including sessions for the same
agent and owner. Creating or deleting sessions, using shares, and access to other
protected resources are denied. Namespace inventory requires the
`SystemNamespaces` capability and is denied to actors. Static APIs without protected resources remain
available after authentication. Unconfigured gRPC methods remain denied.

The same policy applies to MCP tools and HTTP/gRPC A2A calls. Permitted calls to
the private runtime carry the bound owner's ID; the incoming Actor JWT is never
forwarded as a user credential. Cross-agent delegation and configurable actor
grants are not implemented. User permissions continue through the configured
authorizer independently of the actor policy.

User calls retain configured authentication. Insecure mode intentionally permits
unauthenticated user access. Substrate replaces Authorization only when the actor
sends the header; a request without it follows the configured user authentication
policy. TaskStore and actor-only Memory methods always require an Actor JWT.
Secure user access still requires the configured trusted authentication boundary.

The controller trusts `substrate.actorJwtIssuer` (default
`https://idp.ate-system.svc`). It fetches OIDC discovery and JWKS over TLS using
`substrate.caFile`, checks the exact issuer, signature, audience, and required
expiration, issued-at, and not-before claims. Time checks allow 30 seconds of
clock skew. It requires an `actor.ate.dev` identity consistent with the subject.
Worker-for-actor tokens are not accepted. Signing keys refresh every
minute; publish new verification keys at least a minute before using them.

The service checks the verified actor name against the requested session and
matches its atespace and recorded Actor UID. Memory derives its agent namespace
and user from that persisted session binding, ignoring caller-supplied identity
fields. Users can also list and delete their own memories on the same endpoint.
Both actor and user memory operations check the `Memory` resource, whose name is
the exact `namespace/name` Agent key. User management calls use the requested
agent key and the authenticated user ID,
ignoring the request's user ID, and do not require a live actor or session.
User and share credentials cannot grant access to actor-only methods. The
unsigned identity header is not accepted.

Substrate supplies the calling Actor's current identity after restore and fork;
no token is persisted in a runtime snapshot. Only the projected actor name is
read locally, to choose the session being addressed. Controller and runtime
images must be upgraded together; snapshots of older runtime images still send
the removed header and must be recreated. Memory keys now use the stored
`namespace/name` agent reference; existing memories keyed by runtime display
names are not migrated.

## Push notifications

See [A2A push notifications](a2a-push-notifications.md) for setup, callback
behavior, delivery guarantees, and receiver responsibilities.
