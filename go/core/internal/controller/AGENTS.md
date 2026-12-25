# Controller reconciliation

- Each Kubernetes source has one KRT reconciliation state and one preparation
  queue keyed by that source. Add new per-source behavior as a field on that state
  and include it in `Equals`. Do not add a parallel KRT collection or reconciler
  that resolves the same inputs.
- The preparation queue is the only writer of its source's durable state. Other
  components read persisted state or are notified through an enqueue hook; they
  never recompute or write it.
- Add a separate queue only for work that would block preparation, such as
  applying persisted state to many Actors. That queue applies persisted state; it
  does not compute or persist it.
- KRT events and startup recovery repair missed work. Poll only for incomplete
  external work, never to recompute state that a reconciler owns.
