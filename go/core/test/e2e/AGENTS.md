# End-to-end tests

These tests run against a live cluster and dominate CI time. [README.md](README.md)
describes the environment and the reasoning behind these rules.

## Choose the shard

Every top-level test is concurrent or exclusive. CI runs each shard on its own
cluster and selects by name, so a test in the wrong shard either slows every
pull request or breaks its neighbors.

- Default to concurrent: make `t.Parallel()` the first statement, before any
  setup.
- Make a test exclusive only when it cannot share the cluster or the test
  process: it restarts, scales, or reconfigures the controller; deletes worker
  pods; rotates a shared Secret; walks cluster-wide inventory; asserts latency
  without retries; or changes process globals (`t.Setenv`, the global tracer
  provider). Name it `TestExclusive…`, put it in an `exclusive_<feature>_test.go`
  file, never call `t.Parallel()` on it, and begin its comment with
  `// Exclusive:` and the reason.
- Slowness, flakiness under load, and "it was sequential before" are not reasons.
  Fix the shared state instead; exclusive tests run one at a time and each one
  lengthens that job.
- `TestSuitePartition` enforces the name, the first statement, and the file. Do
  not add an allowlist or weaken it to land a test.

## Keep concurrent tests independent

- Own everything the test mutates: start its own mocks, create resources with
  `GenerateName` or a unique suffix, and register cleanup with `t.Cleanup`.
- Treat installed Harnesses, the controller Deployment, controller config, and
  shared Secrets as read-only. Needing to change one makes the test exclusive.
- Do not assert on cluster-wide counts or lists; select by the names, labels, or
  trace IDs the test created.
- If a concurrent test needs a fixed namespace or name, make sure no other test
  uses it.
- Retry only where the helpers already do (`KAGENT_SEND_NOT_ACCEPTED`). Do not
  add sleeps or blanket retries to hide interference.

## Organize

- Put a test in its feature's file. Exclusive tests go in the matching
  `exclusive_<feature>_test.go`, which holds no concurrent tests. Helpers shared
  with concurrent tests stay in the feature file.
- Cover every harness with `forEachHarness` when the behavior is harness-specific.
  Harness subtests may call `t.Parallel()` when each owns its Session and mocks,
  including inside an exclusive test.
- Keep steps that share one Session sequential within their subtest.
- Follow the [`given-when-assert-that`](../../../../.agents/skills/given-when-assert-that/SKILL.md)
  skill for names and structure.

## Keep the suite fast

- Wait on observable state with `require.Eventually`; never sleep for a fixed
  duration.
- When several cases need the same slow event (a controller restart, an idle
  period), start them all, trigger the event once, then assert in parallel.
- Exercise a slow failure path in one harness and keep the others on the fast
  path.
- Prefer an in-process test or a unit test in the owning package when the
  behavior does not need a cluster.
- Pull requests run with `-short`; the merge queue and pushes run everything.
  Guard only a multi-minute wait with `testing.Short()`, keep the rest of the test
  running, and list it under "Short mode" in the README. Do not use short mode
  to hide a flaky or broken test.
- Do not raise `-parallel` or timeouts to make a test pass.

## Validate

From `go/`:

```bash
gofmt -l core/test/e2e
go vet ./core/test/e2e
go test ./core/test/e2e -run '^TestSuitePartition$' -count=1
```

The partition guard needs no cluster. With a Kind cluster, run one shard with
`make -C go e2e E2E_FLAGS='-skip=^TestExclusive'` or `E2E_FLAGS='-run=^TestExclusive'`.
Update the README when a test's name, shard, or short-mode behavior changes.
