# Persistence, Checkpoints, and Forks

## Durable interaction model

`Session` is a stable conversation identity. Its replaceable Substrate Actor
provides compute; PostgreSQL owns public task history. `Session.id` equals
its public A2A context ID. The private `history_id` selects durable history and a
composite foreign key ensures the context binding agrees with `a2a_context`.
Forks receive new session, context, and history IDs.

The core PostgreSQL records are:

| Record | Purpose |
| --- | --- |
| `runtime_revision` | Immutable compiled input and ate-api identity |
| `agent_definition` | Agent status and latest successful revision |
| `session` | Conversation identity, pinned revision, a pending upgrade's target revision, lifecycle phase, and Actor identity |
| `session_share` | A Session's share: its link, the copy of the history the link reads, and the checkpoint its holder may fork from |
| `a2a_context` | Durable history scope and its wire A2A context binding |
| `session_task` | Rebuildable current A2A task state and query indexes |
| `session_task_event` | Authoritative append-only task and message events, with creation and runtime-boundary metadata |
| `session_checkpoint` | Named immutable snapshot/history boundary |

Identity columns use PostgreSQL's native UUID type. Other framework-specific
tables are runtime implementation details, not part of this ownership model.

Session, checkpoint, and share request IDs are validated as UUIDs by the gRPC
Protovalidate interceptor before handlers run. Services also validate IDs from
MCP and direct callers. The store passes SQL parameters safely and returns errors
for malformed IDs rather than panicking.

Parameterized SQL lives beside its owning store operation. When production code
and tests need the same query, they share a private helper accepting the existing
pool/transaction executor. Tests can inspect stored payloads through those helpers
without duplicating SQL. Transaction boundaries remain with the owning operation.

```mermaid
flowchart TD
    AGENT[Agent definition] --> REV[runtime revision]
    REV --> SESSION[Session]
    SESSION --> CONTEXT[history scope + wire context]
    CONTEXT --> EVENT[immutable ordered task events]
    EVENT -->|replay| TASK[materialized task views]
    CONTEXT --> CHECKPOINT[checkpoint boundary]
    REV --> CHECKPOINT
    CHECKPOINT --> TAG[Substrate snapshot tag]
    CHECKPOINT --> FORK[forked Session]
    FORK --> NEWCTX[new history and public context]
    EVENT -->|copy through checkpoint cutoff| NEWCTX
```

## Checkpoint creation

A checkpoint names a durable terminal boundary with a matching native snapshot.
TaskStore publishes task completion after native cleanup; the independent
Session lifecycle worker records its snapshot later. Creating a checkpoint
returns FailedPrecondition until that snapshot is ready.
Input-required and auth-required tasks are durably suspended with VOLUMES snapshots
but are not checkpointable or forkable; callers must resolve the interaction first.
Creating a checkpoint does not suspend the Actor again:

1. Reserve the checkpoint in PostgreSQL.
2. Verify that the suspended Actor still holds the external snapshot URI and fidelity recorded on the boundary.
3. Create a Substrate `Tag`, which copies the Actor's current snapshot into independent storage, and verify the source did not change during the copy.
4. Atomically persist the Tag UID and copied snapshot URI and mark the checkpoint ready.

Kagent requests synchronous Substrate suspension before recording a checkpoint.
If an earlier attempt already suspended the Actor but left a pending durable
upload, the adapter waits within the request deadline for that same snapshot
generation. Actor replacement, state changes, and generation changes fail the
attempt; the existing durable workflow retains retry authority.

Substrate v1.0.0 records snapshot lineage in
`Actor.status.snapshots[].actor_template_uid`. Kagent selects the newest generation
and requires a COMPLETED durable copy. The Tag's template UID must
match that lineage, and the Actor UID must remain unchanged across the copy.

The `CREATING` reservation blocks task writes and idle or explicit lifecycle changes until the
copy completes or cleanup finishes. A lost response can reuse a completed Tag;
an incomplete copy is deleted before the failed reservation is released. A
failed database finalization leaves the reservation and completed Tag for retry.
Idle lifecycle work records snapshots without retaining every turn: only explicit
checkpoints survive subsequent suspends or source deletion.

The checkpoint retains source-session provenance, source history, prepared
revision, name, head task, and history sequence. Reservation saves an event
cutoff in the same transaction as the runtime boundary reference. Later replies
append events beyond that cutoff and cannot change the saved task state.
The head identifies the task whose snapshot
covers the latest history event, including when an older paused task resumes. The source Session may be
deleted while its context and checkpoint remain.

Deletion first hides the checkpoint, then deletes its snapshot tag, then removes
the row. Substrate deletes the Tag's copied snapshot with the Tag.

A fork starts from its checkpoint's Tag for as long as the fork exists, so a
checkpoint a fork starts from keeps its Tag and row. Deleting it still succeeds:
the checkpoint is hidden at once, takes no new forks, and stops being the fork
point of any share. A leader-elected cleanup worker in the checkpoint service
removes the Tag and row once no fork starts from the checkpoint. Each sweep visits
every checkpoint in `DELETING` that no fork starts from, and so also finishes a
deletion whose Tag removal failed and was not retried.

The worker sweeps at startup and then every `sessions.checkpointCleanupInterval`,
one minute by default, and does not query PostgreSQL between sweeps. A longer
interval lets a serverless database pause, but delays removing a deleted
checkpoint's snapshot. A Session whose share save was interrupted by its
controller stopping also refuses turns until the next sweep. Each sweep applies the
same Tag identity checks as a delete request. `kagent.checkpoint.gc.duration`
records its discovery and removal time, and `kagent.checkpoint.gc.pending` counts
checkpoints its last pass could not remove.

A controller older than this behavior has no cleanup worker. After a rollback to
one, checkpoints deleted while a fork started from them stay hidden and their
snapshots are kept until the controller is upgraded again. Such a controller also
loads a fork's checkpoint as the fork's owner, so it cannot finish creating a fork
made through a share: during a rolling upgrade or after a rollback, a retry of
that fork that reaches an older replica fails the fork.

Failed checkpoints can also be deleted by their owner. Creation marks a checkpoint
failed only after snapshot-tag cleanup succeeds or confirms that no tag exists.
Deletion verifies that absence before removing the row; it never deletes an
unexpected tag without a retained UID. Backend errors leave the checkpoint in
`DELETING` for a later delete request to retry. Its history and runtime revision
references remain retained until deletion completes. Checkpoints still in
`CREATING` cannot be deleted through this path.

Checkpoint deletion passes the retained tag UID as a Substrate delete precondition,
so a tag replaced after lookup cannot have its snapshot deleted. A rejected delete
keeps the checkpoint record and its references for retry.

## Forking

Templates use VOLUMES snapshots for suspension. `ForkSession`
accepts only VOLUMES checkpoints, which cold-boot with fresh session identities;
MEMORY and ROOTFS checkpoints return `FAILED_PRECONDITION`.
The rest of this section describes forks of VOLUMES checkpoints.

Forking creates a new Session and context ID. It copies events through the
saved cutoff and reconstructs task views without reading the source's current task
views. During that copy, the store assigns fresh task IDs and rewrites typed A2A
context/task references, including message `referenceTaskIds`. Message and artifact
IDs, opaque metadata, and protobuf unknown fields remain intact. Task IDs are
globally unique, so a task-only request at the Agent endpoint is unambiguous. There
is no permanent public/native task translation table.

A separate Actor starts from the checkpoint's snapshot Tag. Go and Python ADK
Actor-local session stores use private conversation keys independent of public IDs
and share callers; Codex and Claude retain their native session IDs. New requests
carry the fork's public context ID while native history remains available. All tasks
must be terminal before a checkpoint can be captured, so pending native tool calls
cannot retain obsolete public task identities. Remote-agent IDs in opaque metadata
still name those remote conversations and are not rewritten.

New work appends only to the fork's history. Source history and the checkpoint remain
immutable. The copied head boundary uses the retained Tag URI, allowing a fresh fork
to be checkpointed before its first turn. Fork creation verifies the Tag UID and URI
as well as the Actor's source Tag, suspended state, template, and external snapshot.

### Sharing a Session

A Session has at most one share. Its link shows the conversation as it stood when
it was shared, never what was said since: creating the share copies the Session's
task history into a history scope the share owns, and a caller holding the link
reads that copy. The copy has its own task IDs. Streaming, cancellation, and push
notification reads are refused through a link, because nothing in the copy changes.

The controller keeps the link's token, so the owner can copy the link again.
`ListSessionShares` reports whether the conversation has moved past the copy.
`UpdateSessionShare` with `refresh` replaces the copy with the conversation as it
now stands, under the same link. `DeleteSessionShare` removes the share and its
copy; the link then resolves to nothing.

A Session is shared only at rest and with at least one finished turn. A share
request made while the Agent is replying, or on a conversation nobody has spoken
in, is refused.

A share expires only when the caller or the configured maximum lifetime gives it
an expiry. An expired share is treated as absent: its link opens nothing, it is
not listed, and sharing the Session again replaces it with a new link.

A caller holding the link learns the Session's ID, name, Agent, and creation time
from `GetSession` and `ListSessions`. Its runtime state and later activity are
not returned.

Shares made by releases before the copy existed showed the live conversation.
The upgrade removes them, so their links open nothing and their owners share
again for a new link. A controller of such a release cannot create a share once
the database is upgraded, and does not recognize the links made since: a share
stores a digest of its link that such a release does not compute, so it cannot
serve a new share as the live conversation during an upgrade or a rollback.

### Forking through a share

A share created or updated with `allow_fork` lets its holder continue the
conversation in a Session of their own. The controller then saves the Session's
state as a checkpoint at the same point as the copy. That checkpoint belongs to
the share: it is hidden from the owner's checkpoints from the moment it is
reserved, replaced when the share is refreshed, and left for the cleanup worker
when the share is removed or stops allowing forks. The cleanup worker also
removes one that no share came to name, which is what a controller stopping
between saving the checkpoint and storing the share leaves behind.

A Session accepts no turn while a checkpoint of it is being saved. The owner
retries their own checkpoint, but nothing retries one saved for a share, so the
controller records how its save ended even when the request is cancelled, and
the cleanup worker records as failed one still being saved after a minute, which
is what a controller stopping mid-save leaves behind.

Saving the checkpoint waits for the Agent's snapshot of its last turn, so a
share that allows forking can take up to 30 seconds to create or refresh.
Allowing forks on an existing share requires the share to be up to date, so the
checkpoint and the copy describe the same point.

`ForkSession` is the only mutation a share token reaches. A caller with a token
sends no checkpoint ID and forks from the share's checkpoint. The share stands in
for ownership of that checkpoint and its source Session, and for nothing else:

- The share must allow forking. It is re-read and locked in the fork's
  transaction, after the checkpoint, so a removed or expired share cannot start a
  new fork.
- The caller, not the owner, must be allowed to read the shared Session, create a
  Session in the Agent's namespace, and read the Agent. The fork belongs to the
  caller. The owner cannot read it, and nothing in it reaches the source Session.
- Actor credentials cannot use a share.

A fork that loses its checkpoint to a change the owner made meanwhile says which
change: a removed or expired share is refused as an invalid link, a share that no
longer allows forking as that, and a refreshed share asks the reader to try
again, which forks from the new state.

A reader learns whether a link allows forking from the output-only `share` field
of `GetSessionResponse`, because a share does not open the checkpoint API.

A fork copies the Agent's durable directories and full history, not only what the
transcript shows. That can include credentials that tools saved in the Agent's home
directory or workspace. Removing the share stops new forks and removes none
already made.

### Retrying a fork

`ForkSession` first looks for a fork the caller already reserved under the same
request ID. If one exists, the call continues creating it and checks only what
creating a Session checks. The checkpoint may have been deleted since, and the
share revoked; neither undoes a fork that exists. A request ID belongs to the
caller who used it, so one caller cannot continue another's fork.

A caller who sends no share token is first asked, as for any fork, whether policy
lets them read the checkpoint; a refusal ends the call before anything is read.

A client retries with the same request and the same share token. A token that
names no usable share is rejected before any handler runs, so a fork through a
share cannot be retried once the share is removed or has expired.

The workflow lives in
[`go/core/internal/service/checkpoint`](../../go/core/internal/service/checkpoint).

Tasks have an immutable `position` independent of their opaque IDs and mutable
status timestamps. Forks preserve this position. Lists across conversations order by `(position, task ID)`
to distinguish source/fork copies at the same position.
New tasks append after inherited tasks, including through repeated forks.

Task creation records a full A2A Task event and its position. Later events carry
task snapshots or incremental status/artifact changes;
message-only replies also record their explicit status transition. Live persistence
and replay use the same protobuf reducer, preserving opaque fields in unchanged
subtrees. Event writes and task-view updates commit atomically. Runtime boundaries
are retained on their final task events so the task's snapshot index is rebuildable.

A streamed artifact update saved without its task (see
`sessions.incrementalArtifactSaves`) is the exception to rewriting the task view:
the controller stores only its event, so a chunk costs its own size rather than the
size of the task so far. `session_task` records the event sequence its stored
task is current through and the artifact IDs of the task including the updates
since, which is enough to reject an append to an artifact the task lacks. Every
read applies the updates saved since to the stored task with the same reducer,
and the next save of the task — any status change — writes the result and clears
the marker. A release that predates the marker reads the stored task alone, which
is why the setting is disabled, and running turns left to finish, before a
rollback.

Forks rewrite public identities while copying event payloads. Private mutation
receipts, settlement acknowledgements, and idle lifecycle claims are not inherited.
Fork task versions belong to the fork's new event sequence. The new actor's projected identity and JWT
select its own history authority on every request.
 Their final boundary references the retained
snapshot Tag, and event sequence references are rebound to the fork's event rows.
Checkpoint creation does not copy task views. Fork reconstruction costs a traversal
of the saved event history; malformed or incomplete history fails the fork transaction.

Authority-scoped snapshot cloning is a kagent contract; A2A does not specify
snapshot forks. The Agent endpoint and globally unique task ID identify a task.
Reads, writes, cancellation, subscriptions, authorization, and dispatch remain
scoped to the resolved session. Forks have independent public identities.

## Schema changes

Merged migrations are immutable. Each schema change is a new numbered migration
with an Up and a Down section.

Deploy the controller and clients together: clients must use `Session.context_id`
or omit the context and let the routed gateway resolve it.

## Malformed scheduling records

Cron reservation removes schedules with undecodable payloads or invalid scheduling
configuration from the due queue by clearing `next_execution_time`. Their bytes
remain intact, and an error log identifies each affected schedule. Repair requires
correcting the persisted payload and restoring its next execution time. Clearing
the queue entry prevents even a full batch of malformed rows from starving healthy
schedules; database write failures still roll back the transaction.

Execution leasing reports and skips individual malformed payloads, returning the
healthy leases from the same batch. The malformed records retain their existing
30-second lease delay and become eligible again after repair. Their runtime state
is not changed: a decoding error does not establish whether an actor has stopped.

Get and List continue to reject malformed payloads. An owner can still delete a
malformed schedule by ID: ownership and tombstoning use database columns, and the
response contains only ID, creator, creation/update timestamps, and deletion time.
It does not synthesize configuration or an etag from damaged bytes. Deletion retries
return the same tombstone, the original payload remains stored, and execution
history is retained. Valid schedules keep their existing full deletion response.
