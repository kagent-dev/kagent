# Session summaries

Kagent gives each conversation a short title and, after a break, a recap. A
control-plane worker writes both, using a model the admin picks once. This note
describes how that service works.

## Goals

- Work for every harness: Go ADK, Codex, and Claude.
- Never hold an A2A turn open, and never add a model call to the agent's own
  model traffic.
- Use one model the admin chooses once, not each agent's model.
- Decide freshness from timestamps, so the UI and backend share no turn counting.

## Setting

One install-level value names an existing `ModelConfig`. Unset turns the feature
off: the UI keeps the first-message title and shows no recap.

```yaml
config:
  sessionSummaries:
    modelConfigRef: namespace/name # empty disables titles and recaps
```

## Flow

```text
first turn settles ─► enqueue title ─┐
UI asks for recap ──► enqueue recap ─┴─► worker claims ─► reads A2A history
                                          ─► calls summary model ─► stores result
UI refetches the session ◄────────────────────────────────────────────┘
```

| Summary | Trigger | Stored with |
| --- | --- | --- |
| Title | A turn of an unnamed session settles | `FinishSessionSummary`, only while the session has no name |
| Recap | The UI asks and the stored recap is stale | `FinishSessionSummary`, with `generated_at` |

The title request is written in the transaction that publishes the settled task,
the same place [`publishPushBoundary`](../../go/core/internal/database/push_delivery.go)
records push work. A crash cannot lose it, and nothing runs inside the turn.

The transcript is built from the latest published tasks: each task's history, status
message, and artifacts, labelled User or Agent in timeline order, as the MCP tools read
them. Replies can arrive in any of these forms; Go ADK agents stream theirs as artifacts.

A recap is stale when it is missing, or older than the newest published event of
a settled turn (`session_task_event.created_at`, the DB clock). A streaming turn
never makes it stale, so returning mid-turn shows the stored recap and queues
nothing. Sessions with fewer than two settled turns get no recap. `generated_at`
is when the worker claimed the job, so a turn that settles while the model runs
makes the new recap stale. The UI shows the stored recap until a newer settled turn makes it stale,
so it never disappears between fixed turn numbers.

The UI asks for a recap when it detects the person coming back, by setting
`request_recap` on the `GetSession` call it already makes. Other readers leave it
unset, so they never queue work. With `request_recap`, the response carries
`recap_pending` while the worker runs; the UI shows "Recapping…" from it and
refetches with the same flag.

## Worker

The worker follows the claim, lease, and retry pattern of push delivery. See
[A2A push notifications](a2a-push-notifications.md#delivery). It runs on every
replica without leader election, and PostgreSQL row claims keep one worker per
job.

- `ClaimDueSessionSummary` takes one due row with `FOR UPDATE SKIP LOCKED`, bumps
  its attempt count, and sets a claim token and lease.
- The model call runs outside the claim transaction.
- A finish call matches the claim token, so a stale worker cannot overwrite newer
  work. Failures back off like
  [`retryPushDelivery`](../../go/core/internal/database/push_delivery.go).
- Wake-ups come from a buffered, nonblocking channel after commit. A recovery scan
  finds lost hints.
- Metrics mirror
  [`worker_metrics.go`](../../go/core/internal/service/session/worker_metrics.go):
  one claim counter labeled by trigger, plus an operation name for logs.

## Data model

Names and recaps already live in the session's `data` blob (`Session.name`,
`Session.recap` in `sessions.proto`), so reads need no new fields. Work state goes in
a new side table, so the `session` table and the `session_record` view stay as
they are. Migration `000008_session_summary_work.sql` adds it.

| Column | Purpose |
| --- | --- |
| `session_id`, `kind` | One row per session and summary (`title`, `recap`) |
| `requested_at` | When the work was queued |
| `attempt_count`, `next_attempt_at` | Retry budget and backoff, as in push delivery |
| `claim_token`, `lease_until` | Fences expired and superseded workers |

Rows cascade with the session. A finished or exhausted job clears its row, and a
claim drops the work of deleted sessions.

## Model client

The worker needs a plain text call to the chosen `ModelConfig`.

The worker imports the provider clients in `go/adk/pkg/models`, which core
already uses in the translator. Each implements the ADK `LLM` interface, so one
`GenerateContent` call returns the text. The worker reads the `ModelConfig` and
its `apiKeySecret` with the Kubernetes client on each call, so edits apply
without a restart. It reuses the client until either object's resource version
changes.

`CreateLLM` in [`agent.go`](../../go/adk/pkg/agent/agent.go) reads provider keys
from the process environment, which suits an agent pod but not the controller.
So the worker builds the clients directly and passes the key. It supports only
OpenAI, Anthropic, Gemini, and Ollama; other providers and token passthrough
fail the job. For OpenAI it follows `apiFormat`: chat completions or the
Responses API. A failed OpenAI call logs the API's error message, cut to 300
characters, since the SDK's error text holds only the status. Custom CA files are mounted only in agent pods, so TLS settings are not applied.

**Alternative:** move the provider clients and their key handling to a shared
package. It would cover every provider, at the cost of a large move across the ADK.

The service sets its own limits, not the agent's: 600 output tokens, no thinking
settings, and a 30-second call timeout. OpenAI gets the cap as
`max_completion_tokens`, which current models require, or as `max_output_tokens`
on the Responses API. A ModelConfig that sets `maxTokens` gets `max_tokens`
instead, for endpoints that only accept it.

## Bounds

| Limit | Value |
| --- | --- |
| Minimum before a recap | Two turns |
| Transcript sent to the model | Latest 20,000 characters, thoughts excluded |
| Recap length | 2,000 characters |
| Title length | A few words, trimmed by the service |
| Attempts per job | 10, with backoff |
| Model call | Fixed timeout, set by the service |

## Security

- The "ask for a recap" read needs only read access to the session. It writes
  work state, never session content, so a share link can trigger a recap but not
  change anything else.
- Storing a title or recap needs a current claim on that session's job. The
  store matches the claim token in the transaction that writes the session.
- Each job reads one session's history. A transcript never mixes sessions.
- The summary model's credentials stay in the control plane. Agents never see
  them.

## Failure

If the setting is empty or the model is unreachable, nothing is stored. The UI
keeps the first-message title and shows no recap. Failed jobs retry within the
budget, then retire with a warning log. A later ask after retirement queues a new job.

## Public API

The service adds no RPC that sets a title or recap. Only the worker stores them,
through `FinishSessionSummary`. The "name only if empty" rule means a person's
own name always wins.

## Testing

- Unit tests cover claim, lease expiry, retry, stale-claim finish, and staleness.
- An e2e test sets `config.sessionSummaries.modelConfigRef` to its own mock
  `ModelConfig`, separate from the agent's. It checks the stored title after a
  first turn and the stored recap after an ask, and that the agent's mock model
  sees no extra request.
- An e2e test leaves the setting empty and checks that no title or recap appears.

## Open questions

1. **Recap trigger.** Generate when the UI asks (this note), or once the session
   goes idle? Asking spends tokens only on chats someone returns to, but the
   person waits a few seconds. Idle is instant on return but pays for every chat.
2. **Model client.** Import the existing clients (this note), or move them to a
   shared package first?

## Implementation steps

1. Add the migration and the claim, finish, and release store methods.
2. Add the worker, its wake-up, and metrics.
3. Add the model resolver and summary client, with the service's own limits.
4. Enqueue the title when a task settles. Enqueue the recap from the session read.
5. Return `recap_pending` and the freshness-based recap to the UI.
6. Add `config.sessionSummaries.modelConfigRef` to Helm and the configuration docs.
7. Add the e2e tests.
