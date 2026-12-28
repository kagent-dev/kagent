# Runtime and Lifecycle

An `Session` is PostgreSQL-backed control-plane state exposed through gRPC.
It pins one prepared revision and names one Substrate Actor. It is not a
Kubernetes resource.

## Creation and state

Fresh creation pins the Agent's latest successful runtime revision, prepared as
described in [Creating an Agent](agent-creation.md). Pending or
failed edits leave that revision available; an Agent with no successful revision
cannot create sessions. Creation retries retain the existing session's pinned
revision. Explicit egress grants are applied from the controller's persisted
intended policy before execution. Lifecycle
operations do not read or translate Kubernetes policy.

Namespace reference policies constrain compilation. Failed resolution preserves
the last successful revision for new sessions; existing sessions remain pinned
until a caller [upgrades them](#upgrading-a-session-to-a-newer-revision).

The control plane creates a deterministic Actor initially suspended and marks the session
ready after Substrate accepts it. Readiness of the image was already established
while preparing the ate-api ActorTemplate; Session creation does not resume
an Actor merely to probe `/readyz`.

Substrate v1.0.0 requires protocol-specific egress policies and permits
DNS queries only for hostnames matched by those policies. Kagent allows
each configured HTTP(S) origin, preserving its scheme, DNS name, and port, and
replaces credential headers in that destination's deciding rule. Conflicting
protocols on the same host and port are rejected before Actor creation. Literal
IP allowlists are unsupported by this Substrate release; model, MCP, and telemetry endpoints
must use DNS names. Host-based test services use Kubernetes Services and
EndpointSlices to provide those names.

Runtime endpoints must use full DNS names, such as
`kagent-controller.kagent.svc.cluster.local`. DNS search-domain expansion of a
short service name would query a hostname absent from the egress policy. The
Helm chart uses `global.clusterDomain` (default `cluster.local`) for its generated
controller and API tool URLs; custom model, MCP, and telemetry URLs must also
use full names.

Create (including forks), Delete, and controller-owned deadline suspension keep
their current operation UUID and executor claim on the session row. Fork creation loads its
pinned checkpoint from PostgreSQL. Namespace provisioning belongs to the Agent
controller; session creation uses the pinned ActorTemplate's existing namespace.
Read-only preparation may run concurrently, but an atomic execution claim permits
one bounded inline attempt to issue runtime mutations. Network work holds no database
transaction or lock. Completion changes the session atomically and retains its
operation UUID until a later transition supersedes it.

A joined caller observes the current session only while its admitted generation
remains current. A superseded caller gets a conflict and issues no runtime work,
even when the new operation has the same state and kind. There is no historical
lifecycle result archive or pruning requirement. Creation retries return current
session state without requiring an old operation receipt. A2A task storage and checkpoint
reconstruction have their own durable history requirements.

An unclaimed operation can retry preparation; Delete may supersede it. Every
admitted Session deletion enters DELETING. Preparation failure invalidates its
generation but leaves DELETING in place, keeping task admission closed until a
delete retry completes. Explicit deletion requires a client retry; idle deletion
is retried by the expiration worker. After an attempt issues runtime work, errors
retain the operation and resource pins. The attempt releases its execution claim
on return. A crashed executor's claim expires after at most two minutes, allowing
a client retry to claim the same operation with a new executor ID. Each attempt
uses a context bounded by that interval; no claim renewer or recovery sweep runs.
A stale executor cannot complete or release a newer attempt's claim.

Lifecycle retries inspect the pinned Actor identity and continue Substrate's
reentrant workflows, including completing egress setup for an existing creation.
Already completed creation steps are not repeated. Fork retries must still match
the retained source snapshot. Conflicting Session lifecycle, task, and checkpoint
work remains blocked until the pending operation completes. Releasing an attempt
never clears its durable intent or makes uncertain work an unissued preparation.

Clients must retry the mutation after transient errors; Get only observes it.
If the client stops retrying, the explicit operation remains pending across API
restarts. There is no general automatic lifecycle recovery. The
[client retry contract](../lifecycle-retries.md) covers error codes, deadlines,
creation request IDs, and the limitations of retries and concurrent callers.

Explicit deletion retains an indefinitely kept DELETED session tombstone with its owner,
creation request identity, and final operation UUID. It clears runtime routing,
releases the revision and checkpoint pins, and revokes shares atomically. A fork's
source checkpoint UUID remains as request identity; a generated foreign-key column
pins that checkpoint only while the session is live. Deleting a pinned checkpoint
hides it, and its snapshot is removed once the last fork that starts from it is
deleted. Ordinary session/task/share
access excludes deleted sessions. Create/Fork request IDs remain reserved after explicit
deletion and cannot recreate compute. Public Delete still returns NotFound for a
fresh request after deletion; already-authorized joined Delete callers can observe
the final tombstone. No public operation API is introduced.

Session runtime suspension and resumption are platform-managed: idle settlement
suspends the Actor while the Session stays READY, and Substrate ingress resumes
it for the next interaction. There are no public Session suspend/resume controls;
standalone Sandboxes retain their explicit controls. Scheduled-run deadline cleanup
can still suspend a Session internally when no scheduled task can be identified.
Deletion closes task admission,
stops and deletes the Actor, then tombstones the session. The workflow
entry points are in
[`go/core/internal/service/session`](../../go/core/internal/service/session).
TaskStore writes and automatic idle lifecycle work use durable task boundaries
alongside these explicit lifecycle claims. Checkpoint reservations also block
conflicting task writes and idle lifecycle work.

`DeleteSession` without `force` returns an error if the session has active turns,
outstanding dispatch, or unfinished native cleanup, without entering `DELETING`.
`INPUT_REQUIRED` and `AUTH_REQUIRED` tasks are waiting; their state alone does not
block deletion. Set `force: true` (CLI: `kagent session delete ID --force`) to
bypass these activity checks. Authorization and checks for conflicting checkpoint
or lifecycle work still apply.

A plain `DeleteSession` refused for unsettled work reads the Actor once. If it is
CRASHED, missing, or replaced, the workflow fails the interrupted turn, publishes
its push notification, and retries the deletion. A healthy runtime keeps the
refusal. This does not depend on `sessions.automaticRecovery`.

Both modes call Substrate `DeleteActor` directly with a UID precondition, without
suspension or a final snapshot. An Actor in `RESUMING` does not need to resume first.

When Substrate reports deletion or actor absence, kagent publishes saved task
outcomes and marks remaining active tasks canceled. These changes and the Session
tombstone commit atomically. Once deletion is admitted, client retries continue
without repeating `force`; new turns remain blocked.

The unreleased schema requires a clean database. Do not overlap older binaries that
can issue lifecycle calls without session-local execution claims. PostgreSQL tests with controlled
Actor responses verify claim ordering, delayed callers, and lost responses; live
Substrate settlement and the complete multi-replica rollout remain acceptance work.

## Upgrading a Session to a newer revision

Editing an Agent never moves an existing Session. A Session whose Agent has a
newer successful revision reports it as `available_revision`, and
`UpgradeSession` (`kagent session upgrade`) moves the Session there on request.
The target is always the Agent's latest successful revision when the upgrade is
admitted, so a Session cannot move to an older or unbuilt revision. A Session
already on that revision is returned unchanged.

The upgrade keeps the Session's Actor and repoints it at the target revision's
ActorTemplate, so the Actor's volumes, and with them the conversation and
workspace, carry over. Substrate only changes the template of a suspended Actor
and rejects a target whose volumes differ from the source.

```mermaid
sequenceDiagram
    participant C as Caller
    participant W as Session workflow
    participant DB as PostgreSQL
    participant S as Substrate
    C->>W: UpgradeSession
    W->>DB: admit upgrade, pin target revision
    W->>S: read Actor (read-only preparation)
    W->>DB: claim execution
    W->>S: suspend, update template, apply target egress policy
    W->>S: resume, wait for the runtime to stay up, suspend
    alt runtime started
        W->>DB: commit target revision and new snapshot, release source pin
    else template rejected or runtime crashed
        W->>S: revert Actor, restore source template and policy
        W->>DB: abort, release target pin
    end
```

Admission requires a conversation with nothing in flight. A running turn, or a
turn waiting for input or approval, returns `FAILED_PRECONDITION`: the waiting
process holds state the new revision's process cannot answer, so the caller
answers or cancels it first. Other lifecycle work or a checkpoint in progress
returns `ABORTED`. Repeating the call while an upgrade is pending joins it and
keeps its target, even if the Agent has published a newer revision since.

An upgrade stays on one kind of harness, so the target reads the conversation in
the format the source wrote it. An Agent's `harnessRef` and a Harness's type are
immutable, but a Harness can be deleted and created again under the same name
with another type. Each revision therefore records its harness type, and
admission returns `FAILED_PRECONDITION` when the target's differs from the
Session's. The type is not part of the revision's identity. A revision recorded
before the type was stored has none until the controller next observes it, and
an upgrade to or from such a revision is admitted. A Session follows one Agent
identity: an Agent deleted and created again under the same name has no revision
its earlier Sessions can upgrade to.

The image may still differ between revisions, and a runtime loads the
conversation when a turn runs, not when it starts, so the upgrade does not prove
that the new image can continue the conversation.

The upgrade starts the new runtime before committing, to show that the target
revision boots on the Actor's existing volumes. A runtime that stays up for a
short settle window is suspended again, and that suspension's snapshot
replaces the snapshot of the latest settled task boundary, so checkpoints and
crash recovery restore the upgraded state. A runtime that crashes, or a template
Substrate rejects, rolls the Actor back to its previous template, policy and
snapshot; the Session stays on its previous revision and the caller receives
`FAILED_PRECONDITION`.

Any other failure leaves the upgrade pending with both revisions pinned, like
other lifecycle operations. Repeating the call continues it from whichever step
the Actor reached. Deletion may supersede a pending upgrade; it verifies the
recorded Actor UID rather than the template, because the Actor may already be
on the target.

An attempt that ends while the target runtime may be running, because the caller
disconnected or the attempt timed out, says nothing about the target. The
workflow suspends the Actor where it is and leaves the upgrade pending rather
than rolling it back. If that suspension also fails and nobody repeats the call,
the runtime's [idle report](#idle-wakeups) still reaches the Session: idle
suspension may claim a Session whose upgrade is pending while no attempt is in
flight, and suspends the Actor on whichever revision it reached without changing
the upgrade or the latest task boundary's snapshot. An attempt and an idle
suspension exclude each other, so a repeated call made during the suspension
returns `ABORTED` and succeeds afterwards.

The upgraded runtime finds the previous revision's bootstrap bundle on its
volume, fetches the bundle of its new template, and replaces the saved one. A
Session's egress mints only the runtime JWT audience, so the bootstrap service
accepts that audience alongside the golden-initialization one. See
[Configuration delivery](configuration-and-compilation.md#configuration-delivery).

The continued conversation must also follow the new revision's instructions,
which each native CLI would otherwise keep from the conversation's first turn.
The Claude harness runs Claude Code with `--system-prompt-snapshot off`, so the
system prompt is taken from each launch instead of the recorded transcript.
Codex records developer instructions in the thread when it starts and ignores
those passed on resume, so the Codex harness keeps a digest of the instructions
the thread holds and, when a resumed turn's instructions differ, appends them
to the thread as a developer message that supersedes the earlier ones.

## Idle expiration

Sessions expire after seven days without task activity by default, using the same
bounded deletion workflow as Sandboxes. `config.sessions.idleTtl` in Helm configures
the controller. Values use protobuf durations (`604800s` for seven days,
`2592000s` for thirty); `0s` disables the worker, including retries, and negative values
are rejected. There is no per-agent override or maximum TTL.

Idle time is measured from the later of session creation and the latest stored
A2A event's database timestamp. Forks retain original event timestamps, so their
own creation time gives them a full idle lifetime. Reads, renames, lifecycle calls,
and retried writes or settlement do not extend it. INPUT_REQUIRED/AUTH_REQUIRED
turns use the same idle TTL, so an unanswered input or sign-in request does not
keep a Session alive indefinitely. Submitted and running tasks never expire, even
after that duration. Pending lifecycle operations, dispatch reservations, native
cleanup, claimed suspend work, and checkpoint creation also block expiration.

The TTL applies to Sessions already waiting when the controller is upgraded. The
next sweep may expire a wait older than the configured duration. Expiration ends
the Session through ordinary deletion; it does not resume the agent or publish a
synthetic task timeout.

A leader-only worker scans once per minute in bounded pages. Under the same
PostgreSQL row lock used by task admission, it rechecks the idle clock and active
work, then admits a normal DELETE operation with the durable reason `idle_timeout`
and moves the session to DELETING. A turn admitted after the scan but before the
lock prevents expiration. Once expiration is admitted, new task execution is
fenced, including after preparation failures.
The worker uses the existing Actor deletion workflow and execution claims, so
runtime I/O holds no database locks and overlapping attempts cannot issue the
same generation concurrently. Failed expiration resumes on later sweeps or after
leader replacement; changing a nonzero TTL does not cancel admitted deletion.

After runtime deletion succeeds, the normal delete completion transaction removes
the session, shares, runtime row, and creation receipt. GetSession returns NotFound;
CreateSession or ForkSession with the same caller/request ID can create a fresh
session. Explicit client deletion still retains its tombstone and request ID.

A2A continuation using a missing or expired context ID returns `TaskNotFound`
(JSON-RPC `-32001`, gRPC `NOT_FOUND`), matching continuation using an old task ID.
Ownership-filtered lookup gives the same response for another user's Session;
the response does not distinguish expiry from absence or hidden ownership.
Authorization-check failures still return permission denied. Clients can start a
new conversation after `TaskNotFound` by sending without a context or task ID.
Service-level not-found errors use this same A2A mapping, including missing Agents.
Agent-card HTTP discovery returns 404 for not-found errors and 403 for permission
denials. Starting a new conversation requires an existing, authorized Agent.

The retention rule preserves the existing audit policy: A2A context, tasks, event
history, and explicit checkpoints remain in PostgreSQL. Retained checkpoints can
still be forked after the source session expires and retain their own snapshot
pins. The ordinary Actor deletion workflow removes the session's runtime and
releases its revision/checkpoint references; backend snapshot garbage collection
remains governed by Substrate and retained checkpoint pins. Idle expiration does
not bound audit-history or explicit-checkpoint storage; those need a separate
retention policy. History is no longer accessible through the expired Session API.

`kagent.session.expired` counts completed sweep removals (Prometheus exports
`kagent_session_expired_total`). Each removal logs `expired idle session` at debug
level with `session_id` and `idle_time`.

## Automatic quiescence

The runtime stages a final task update and acknowledges it after native cleanup.
That acknowledgement publishes task state and history atomically, without waiting
for suspension, and requests suspension on the Session. A runtime that woke
without receiving work requests it the same way (see Idle wakeups). A Session
lifecycle worker independently claims the request in PostgreSQL. Both INPUT_REQUIRED/AUTH_REQUIRED and terminal work
suspend the Actor and record the exact durable VOLUMES snapshot. Waiting tasks
are not forkable. The Session stays logically READY, and Substrate ingress
resumes it when another authorized interaction arrives.

Unfinished native cleanup blocks new task writes and explicit lifecycle changes.
After publication, a new turn may supersede idle work before it is claimed. Once
claimed, idle work blocks new execution, explicit lifecycle changes, and checkpoint
capture until its outcome is recorded. The worker performs runtime I/O outside the
database transaction. Successful snapshot references are retried on database failure
without repeating the Substrate operation. Checkpoint creation requires the matching
snapshot and can return FailedPrecondition after task completion while it is pending.

After settlement commits, a bounded, nonblocking in-memory signal wakes the local
workers. Signals coalesce; four workers drain durable claims, handing off a wake-up
before runtime I/O so a burst can use all four workers. PostgreSQL claims coordinate
replicas. Each worker scans at startup and, when idle, every minute by default
(`sessions.quiescenceRecoveryInterval` in controller config). A crash between commit and signaling can
leave an actor running until a surviving replica's next recovery scan; increasing
the interval increases that delay and the time until its snapshot is available.
Ordinary committed settlements do not wait for the recovery interval.

An empty claim is followed by a check for unclaimed work on ready sessions. If
dispatch, checkpoint creation, a lifecycle operation, or a row lock blocks that
work, workers retry within one second until it becomes eligible or is superseded.
Database errors also use this short retry. Sessions that are not READY and claimed
work do not keep the short retry active. Idle workers make one claim attempt and
one pending-work check per recovery interval, rather than querying every second.
Other background workers and connection-pool idle settings still affect whether
PostgreSQL can become idle.

Unclaimed idle work survives API restarts. Claims use a two-minute lease with
a 90-second suspend timeout (the 30-second margin acts as the fence because
Substrate suspend requests carry no fencing token). Once a lease expires,
another worker takes over with a new executor ID and repeats synchronous
`SuspendActor`, which is reentrant and returns an already-suspended Actor while
its durable upload finishes; any late finish from the replaced worker is a
no-op. Admission stays closed until completion is recorded, while completed
results stay readable. Actor UIDs are verified before lifecycle calls.

Suspension requests and leases live on `session` (`quiescence_requested_at`,
`quiescence_executor_id`, `quiescence_executor_expires_at`) and are claimed
oldest-first. During rolling upgrades, workers also claim legacy
`session_task_event.quiescence_pending` markers and leave claims held by older
controllers alone. Older controllers only see claims on task events, so a worker
mirrors its claim onto a pending boundary, or marks the latest settled boundary
when none is pending. Two gaps remain. During an upgrade, a Session that has
never settled a turn has no event to mark, so an older replica can admit a send
that the suspension then interrupts; that Session needs a forced delete. After a
rollback mid-suspension, older controllers never expire the claim, so the
Session refuses sends and deletion until a controller with leases takes the
claim over or the claim is cleared manually. An active turn clears unclaimed
requests of both kinds. Only idle suspension and resume recovery let
`SuspendActor` and `ResumeActor` run past Substrate's 30-second call timeout.
On completion, a durable snapshot updates the
latest published settled task boundary (including forked or reverted sessions)
so checkpoints and reverts match; sessions without one record no task snapshot
and accept an already-suspended Actor with no snapshot URI.

`SessionService.RevertSession` lets an authorized caller restore a confirmed
crashed runtime. It accepts active and idle Sessions, but verifies Substrate's
CRASHED state for the recorded Actor UID and pinned template before admitting
recovery. Quiet turns, transport failures, missing Actors and same-name
replacements cannot authorize a revert. A runtime that is not crashed, including
a Session at rest outside READY, has nothing to recover, so RevertSession
returns the Session unchanged. That is also what a retry sees after a revert
whose response was lost. A missing or replaced Actor returns
`FAILED_PRECONDITION`, because no retry restores it. A transport failure returns `UNAVAILABLE`. Only an active
lifecycle operation returns `ABORTED`.

Admission records FAILED/REVERT with a RuntimeCrashed failure under the Session
lock. REVERT is its own `RuntimeOperation`: only a confirmed crash starts one, and
`BeginSessionOperation` can join a REVERT but never start one. The same transaction
publishes a durable terminal result saved before the crash, or fails nonterminal
work absent from the retained snapshot. Waiting tasks captured by that snapshot
remain available. Checkpoint creation excludes competing recovery.

Admission settles waits against the Actor's latest completed durable snapshot,
which is the one Substrate's revert restores. Every suspend kagent issues uses
synchronous durability, so its upload completes before suspension returns, and
a crashed Actor cannot be suspended. No upload can complete between admission
and the revert, so settling at admission settles against what is restored, and
the interrupted turn fails as soon as the crash is confirmed. An asynchronous
suspend would break this and require settling when the revert finishes.

The caller reads the Session's generation before it observes Substrate: its
lifecycle generation, recorded Actor UID, and Actor template, in one statement.
The observed Actor must match that template and UID. Admission takes the read
back, rejects the crash when another lifecycle operation began after it, and
re-checks the Actor UID under the Session lock. A concurrent revert keeps the
Actor UID and returns the Session to READY, so only the generation exposes a
stale observation. The recorded UID changes only through a lifecycle operation,
which also replaces the generation.

An issued idle suspension does not exclude recovery. It cannot finish against the
crashed Actor, and its worker keeps the claim when suspension fails. Admission
retires the claim in its transaction, so a late finish records nothing.

Execution reverts the same Actor to its last durable snapshot without replaying
input. A runtime without a durable snapshot returns to its initial state.
An interrupted revert continues from REVERTING; a lost response can be reconciled
from SUSPENDED. An admitted recovery survives API restarts as a durable REVERT
operation, and the client continues it by retrying RevertSession, as with Create
and Delete. Without `sessions.automaticRecovery` nothing retries it in the
background. While it is pending, `GetSession` reports FAILED/REVERT with failure
reason `RuntimeCrashed`.

With `sessions.automaticRecovery` enabled in controller config, an A2A send also
starts recovery, so chat and API clients recover with the retry they already
make. Substrate cannot resume a crashed Actor, so a send to one fails before the
runtime accepts it. When the gateway proves the input was not accepted, it runs
the same Revert on that Session before answering `KAGENT_SEND_NOT_ACCEPTED`, and
the client's retry reaches the restored runtime. A crash during a turn leaves
that turn open, and an open turn refuses every send, so a send refused for an
open turn also runs Revert once and then tries its reservation again: a crashed
runtime is restored and the send proceeds, and a busy healthy runtime refuses it
as before. Other conflicts, such as a checkpoint in progress, do not start
recovery. A send while recovery is pending joins it.

A worker can also be lost while the Actor suspends after a turn, for example
during a node drain or scale-down. The Actor is then CRASHED, the Session still
reads READY, and the idle worker keeps the suspension's claim because the outcome
is unknown. A takeover after the lease expires fails against the crashed Actor in
the same way, and the claim keeps admission closed. Every later send waits out
the 10-second busy period and is told to retry, so the conversation would never
recover on its own. Reservation reports a held suspension claim as
`ErrDispatchSuspending`, a kind of `ErrDispatchBusy`. When that claim outlasts
the whole wait, which a healthy suspension does not, the send attempts the same
bounded recovery once. Admitting the recovery retires the claim. Revert leaves a
suspension that is still running alone, and one more reservation, without
another wait, proceeds or answers retry as before.

A send waits at most 10 seconds on the recovery it starts. A recovery still
running then stays admitted: the attempt releases its claim, the send is
answered `KAGENT_SEND_NOT_ACCEPTED` with `state: RECOVERING` and a one-second
`retryAfterMs`, and the client's retry continues it. The reason is unchanged so
existing clients keep retrying. Reverting needs Session update access, as
`RevertSession` does. When the revert cannot run, whether for missing access,
contention, or an outage, the send keeps the answer it would give without
recovery, unless a recovery is already admitted, which answers RECOVERING. No
Session read calls Substrate.

A client waiting on a task or its push notification sends nothing more, so with
the setting on, a leader-elected sweeper also recovers crashes in the background.
Every `sessions.automaticRecoveryInterval` (one minute by default) it reads the
Actor of each Session a crash can leave stuck and runs the same Revert. It fails
the turns of every crashed Session before it restores any runtime, so a slow
restore does not delay another client's notification:

- Selected: a READY Session with an active task, an unpublished result, or a held
  suspension claim, and any Session with an unfinished recovery.
- Healthy Actor: left alone.
- CRASHED Actor: the turn fails, its push notification is sent at once, and the
  runtime is restored.
- Missing or replaced Actor: recorded as lost.

Substrate marks an Actor CRASHED when its worker reports the sandbox died or the
worker's pod object is deleted. On a node that stops responding while its pod
object remains, the Actor stays RUNNING and nothing recovers it until Kubernetes
removes the pod.

A send the runtime may have accepted that ends without a result is not
retryable. The gateway reads the Actor once, with or without the setting:

- Confirmed crash: an internal error with reason `KAGENT_RUNTIME_CRASHED` in its
  ErrorInfo metadata; the turn will not finish.
- Unconfirmed, internal failure: the reason is `KAGENT_RUNTIME_UNAVAILABLE`; the
  turn may still finish.
- Unconfirmed, timeout: `DEADLINE_EXCEEDED` passes through unchanged.

The task and its push notification carry the outcome. Errors with an A2A reason,
transport statuses with their own meaning, and the caller's own cancellation or
deadline pass through unchanged.

The setting is off by default. Sends then keep the refusals they had before
recovery existed, and only an explicit `RevertSession` recovers. Chat retries a
send refused as `KAGENT_SEND_NOT_ACCEPTED` with the same message ID, doubling
the wait from the gateway's `retryAfterMs` up to two seconds for 30 seconds,
and then offers Recover, which calls `RevertSession`. A crash during a turn
leaves that turn open, so with the setting off the next send is refused
outright while the Session still reads READY. The gateway names that refusal
`KAGENT_TURN_ACTIVE` in its ErrorInfo metadata, and chat offers Recover for it
too, because nothing else observes the crash. Other refusals keep a plain error.
Chat also offers Recover while a recovery is pending, because a recovery whose
attempt failed stays FAILED/REVERT until a client retries it. Recover returns a
healthy runtime unchanged and records a lost one, so it is safe to offer on a
guess.

A missing, replaced, or retemplated Actor is not this Session's runtime, and
reverting it would restore the wrong one. Whichever Revert observes that,
directly or while executing an admitted recovery, records it in one transaction
guarded by the generation it observed: the Session becomes FAILED/NONE with
failure reason `RuntimeLost`, every open task fails, and a pending dispatch is
cleared. A newer generation makes the observation stale and leaves the record
alone. Later sends and reverts answer from PostgreSQL with a non-retryable error
and do not ask Substrate again. Delete still works.

Delete supersedes an admitted recovery even after an attempt issued the revert.
Other issued lifecycle work blocks Delete because it may still create something
Delete would miss; a revert restores the recorded Actor in place and creates
nothing. Substrate serializes the two calls, and a late revert fails against the
deleted Actor. Recording a lost runtime supersedes an admitted recovery the
same way.

A successful revert returns the Session to READY with the same Actor suspended.
The next authorized interaction resumes it through Substrate ingress. Runtime
changes after the retained snapshot are lost; the discarded turn receives no
checkpoint at that older snapshot. Another revert returns the Session.

Chat shows a pending recovery and a lost runtime from the stored Session state.

### Idle wakeups

A canceled send can leave an Actor `RUNNING` with no turn.
`config.runtimeDefaults.idleTimeout` (default `300s`, `0s` disables, otherwise
`>= 1s`) is compiled into each runtime revision as the `KAGENT_IDLE_TIMEOUT`
environment variable rather than a config field, so images built before the
setting still start; existing sessions retain their pinned revision's setting.

On each `/readyz` probe, the runtime re-reads `/run/kagent/identity/name`
(golden snapshots preserve memory across sessions and forks). Template-prep and
local runtimes have no `session-<uuid>` identity and do not arm a timer.
Otherwise, unless work is in flight, `/readyz` starts a new wakeup generation
and arms one timer. Admitting a send or `CancelTask` pauses it; exiting without
settling a boundary starts a fresh timeout, while a settled boundary uses
post-turn suspension.

On expiry with no local activity, the runtime calls Actor-authenticated
`TaskStoreService.ReportIdle`. The controller requires a `READY` session with
no lifecycle op other than an upgrade no attempt is executing, and no live
dispatch, active turn, or creating checkpoint; it returns
`OK` once requested (idempotently if already pending or claimed) and
`ABORTED`/`FAILED_PRECONDITION` while busy. A turn whose result was saved but
never settled (a failed `SettleTask`, or a runtime restart) is not busy: the
report proves its work ended, so the controller publishes the result before
requesting suspension, which also reopens sends. A turn that never saved its
result still counts as active, so its runtime is not suspended. The runtime retries
these and transient failures with jittered backoff (`1s` to `30s`) until `OK`, a
terminal error such as `NOT_FOUND` or `PERMISSION_DENIED`, or new work. Unclaimed requests do not block sends: an
accepted turn supersedes them, while a revoked dispatch leaves them for
workers. Custom images may call the same RPC.

### Worker shutdown drain

When a worker pod is deleted, Substrate forwards SIGTERM to each runtime, still
honors suspensions, and kills runtimes after `workloadGracePeriod` (30m). An
Actor running when its worker exits crashes, so a session runtime drains:

1. gRPC health reports `NOT_SERVING`; all listeners stay up, so the in-flight
   turn's stream survives.
2. New sends are refused before persistence with `UNSUPPORTED_OPERATION` and
   the message `KAGENT_RUNTIME_DRAINING` (Python cannot attach `ErrorInfo`
   metadata). The gateway answers `KAGENT_SEND_NOT_ACCEPTED` without crash
   recovery. `CancelTask` is still admitted.
3. The turn runs to its boundary. After `config.runtimeDefaults.drainTimeout`
   (default `1200s`, `1s` to `1500s`, passed as `KAGENT_DRAIN_TIMEOUT`) it is
   canceled and ends `FAILED`, not `CANCELED`, with a message to resend.
4. The runtime calls `ReportIdle`, even with the idle timer disabled, and serves
   until suspended once it is accepted. Otherwise nothing will suspend it, so it
   exits at once: on `NOT_FOUND`, `PERMISSION_DENIED`, a changed session
   identity, or any other error that is not retried.

Runtimes without a session identity, and any runtime on a second SIGTERM, stop
at once.

### Interrupted resumes

A send or `CancelTask` that fails after dialing the router can leave the Actor
`RESUMING` and holding capacity. The gateway closes its router connection
before revoking dispatch; if revocation proves the message was not accepted
(or a dialed `CancelTask` fails), the controller queues process-local resume
recovery (deduplicated per session; never replaying the message). Local dial
failures queue nothing.

Recovery takes no DB claim or table. Each attempt rechecks the recorded Actor
UID and calls `ResumeActor` only while that Actor is `RESUMING` and the Session
has no lifecycle operation. Substrate refuses other operations on the Actor while
a resume runs, so an in-flight attempt checks every second and cancels to yield
to deletion or another lifecycle operation. Attempts have a 60s limit (matching
Substrate's router timeout), capped 15s backoff, a 2m budget from the first
attempt, and up to eight concurrent attempts. Once `RUNNING`, the idle timer
suspends it. Each replica tracks up to 1,024 sessions; queue drops and
exhausted budgets increment `kagent.session.resume.abandoned`. Restarts drop
pending work, and a later send still resumes the Actor. Because
`ResumeActor` has no UID/state precondition, a late retry can re-wake a
recently suspended Actor, which the idle timer then suspends again.

```mermaid
sequenceDiagram
    participant Client
    participant Gateway
    participant Actor as Agent runtime
    participant API as TaskStore API
    participant DB as PostgreSQL
    participant Worker as Session lifecycle worker
    Client->>Gateway: authorized send / continuation
    Gateway->>Actor: invoke
    Actor->>API: create and versioned updates
    API->>DB: stage final boundary
    API-->>Actor: committed version
    Actor->>API: settle after native cleanup
    API->>DB: publish task/history atomically
    API-->>Worker: nonblocking local wake-up
    Actor-->>Gateway: final event
    Gateway->>Actor: close observer connection
    Gateway->>DB: observe publication
    Gateway-->>Client: current public task
    Note over Worker,DB: Idle lifecycle runs independently of the client response
    Worker->>DB: claim idle boundary unless new execution superseded it
    Worker->>Actor: suspend with VOLUMES snapshot
    Actor-->>Worker: suspended Actor and durable VOLUMES snapshot
    Worker->>DB: record snapshot and finish idle claim
```

## Runtime boundaries

- Port `8083` serves native gRPC, gRPC-Web, A2A, authenticated MCP, and health.
- Actor A2A gRPC is private on port `80`.
- Runtime readiness is private HTTP `/readyz` on port `8081`.
- ate-api defaults to `dns:///api.ate-system.svc:443`.
- Actor ingress defaults to `https://atenet-router.ate-system.svc:443` and uses
  the same CA bundle and rotating controller client certificate as ate-api.
  Substrate's router must allow the controller's SPIFFE identity; the installer
  configures this for both A2A and sandbox guest access.
- Sandbox tunnels use the router's CONNECT listener, which defaults to
  `https://atenet-router.ate-system.svc:8444` with the same mTLS. It does not
  negotiate ALPN, so the gateway speaks HTTP/2 with prior knowledge over TLS.

Clients never receive Actor addresses. The gateway derives and dials them through
the private atenetwork router.

Every Actor mounts a Substrate `DurableDir` at `/data`. Harnesses keep private
state there—local framework state, workspaces, and downloaded assets that must
survive Actor replacement. This state is runtime-private; public task history
remains in PostgreSQL.

The ADK's built-in file and shell tools use `/data/workspace`, shared by the root
agent and subagents in one Actor. Workspace files survive VOLUMES snapshots, resume,
and checkpoint forks. Skills are discovered independently; the workspace has no
session-specific directories or mutable skills symlinks. The workspace is created
on first use, with no predefined upload or output directories. File tools accept
normal relative and absolute paths inside the sandbox; Substrate owns isolation.

Each bash invocation starts a fresh shell with the Actor environment. The working
directory and configured skills directory are added to `PYTHONPATH`. Commands use
a 60-second default timeout; `timeout_seconds` can select up to 600 seconds.
Stdout and stderr are combined, captured up to 64 KiB, and returned with an
explicit truncation marker. Large results should be redirected to workspace files.
Commands and their process groups are stopped when a call finishes, times out,
or is canceled. Background processes are not durable work and have no process
handle API in the bash tool. Suspending an Actor preserves files, not running
commands. Command payloads and output are not logged by the shell helpers.

Substrate v1.0.0 uses snapshot fidelity. Agent and standalone sandbox
templates use VOLUMES. Resume starts fresh containers
from the OCI image with the saved durable directories. Harnesses recover pending
approvals and user input from their durable state; sandbox guests start with a
fresh process registry. Agent checkpoints can be forked without carrying the
source session's process memory or runtime identity into the new session.

Kagent selects the highest snapshot generation and accepts its object-storage
URI only after its durable status is COMPLETED. A pending generation cannot
fall back to an older checkpoint. Suspension requires a durable VOLUMES snapshot;
ROOTFS and MEMORY snapshots are rejected because they restore additional runtime
state.

Codex and Claude record failed deferred continuations as `abandoned` in their
existing input journals. Admission rejects abandoned or restored unfinished
execution phases with an error requiring a new session, instead of restoring a
pending interaction for a failed task. Failures known to precede execution keep
the existing retry behavior. This rule is limited to durable deferred input;
general crash recovery and remote tool outcome reconciliation are follow-up work.

The Go ADK opens and migrates its SQLite session store before readiness, but
retains no idle database connections. MEMORY and golden restores preserve guest
memory while rematerializing `/data`, so a connection opened before the snapshot
can retain a stale file identity and reject writes with `SQLITE_READONLY_DBMOVED`.
Closing connections when returned to the pool keeps quiescent snapshots free of
database handles; each later operation opens the current backing file.

## Runtime revision cleanup metrics

GC uses the controller's shared OpenTelemetry provider and configured OTLP export.
Prometheus scraping is opt-in through `controller.metrics.enabled`.

| OTel metric | Instrument / unit | Prometheus name | Meaning |
| --- | --- | --- | --- |
| `kagent.runtime_revision.gc.pending` | Observable integer gauge / `{revision}` | `kagent_runtime_revision_gc_pending` | Eligible persisted revisions from the last successful discovery. No application attributes. |
| `kagent.runtime_revision.gc.duration` | Histogram / `s` | `kagent_runtime_revision_gc_duration_seconds` | Each discovery or collection attempt, including claim, Substrate read/delete, and finalization. `kagent.gc.stage=discovery\|collection`; `error.type` only on failure: a Substrate gRPC code name or `_OTHER`. Parent cancellation is excluded; operation deadlines count as failures. |

Pending is absent before successful discovery, on standby replicas, and after GC
stops. Do not fill absence with zero: zero means a successful empty discovery.
Discovery errors retain the last count. Scrapes only read the cache; restart
reconstructs pending from PostgreSQL and resets process-local histogram totals.

- **Growing pending:** compare attempt rates, failure ratios, and latency on the
  active controller before diagnosing churn versus slow or failing cleanup.
  Let GC retry; never bypass reference/UID protections or clear deletion markers.
- **Rising failure ratio or latency:** use reset-aware `rate` on histogram
  `_count` (failed attempts have `error_type`), grouped by `kagent_gc_stage`,
  and `_bucket` quantiles. Discovery errors point to the database; collection
  errors require checking the bounded error type and logs (`revision`,
  `actor_template_atespace`, `actor_template_name`, `error`) to identify the
  failing dependency and repeated same-object failures.

## Inventory pagination

Actor and worker lists filter by current authorization, watched namespaces, and
request scope before filling a public page. They look ahead for one more authorized
row, and issue a continuation only when it exists. Public cursors contain the last
returned identity and request scope, never an upstream cursor that could name a
filtered-out row.

The Substrate adapter translates that identity into the pinned v1.0.0 keyset
token format: actors use atespace/name globally or name within an atespace; workers
use globally unique names. The encoder is version-dependent and its contract tests
must be checked when upgrading Substrate. Continuations resume directly after the
boundary without requiring it to still exist. Authorization is evaluated anew;
cursors grant no access. Watched atespaces are traversed in sorted order.

Only the authorized page and an upstream batch are retained. Lookahead can be read
again on the next request, and sparse authorization can require many backend reads,
but previous public pages are not rescanned. Each public list request has a
10,000-row and 100-backend-page budget shared across atespaces
and a 10-second deadline (or the caller's earlier deadline). The first batch
requests `limit + 1` rows; later batches request up to 1,000 rows, capped by the
remaining row budget. This applies once per request, across atespaces. All fetched
rows count, including denied rows, lookahead, and unused rows within a batch. Exhaustion returns an explicit `ResourceExhausted` or
`DeadlineExceeded` inventory error. Summary scans retain their separate
10,000-page walk bound. Non-advancing token checks also bound failed scans.
Failed scans return no partial page
or continuation, and backend error details remain in server logs.
