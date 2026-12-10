# Dependency patches

Temporary dependency patches must identify their upstream base, exact source and removal condition.

| Dependency | Upstream base | Pinned correction | Upstream tracking | Removal condition |
|---|---|---|---|---|
| `github.com/modelcontextprotocol/go-sdk` | `v1.9.1` | [91fdcc41b5e9b359a99c839e52220440c16b9a1d](https://github.com/QuentinBisson/go-sdk/commit/91fdcc41b5e9b359a99c839e52220440c16b9a1d) | [Issue 1586](https://github.com/modelcontextprotocol/go-sdk/issues/1586), [PR 1587](https://github.com/modelcontextprotocol/go-sdk/pull/1587) | Select an upstream release whose allocator keeps MRTR retry IDs distinct across client recreation, remove the replacement, and retain the passing harness regression. |

The SDK correction uses its existing JSON-RPC allocator to generate random string IDs. It adds no public allocator API, persistent counter or transport translation. The source is upstream `v1.9.1` plus that correction and its tests.

The replacement's canonical Go pseudo-version is `v1.8.1-0.20261210110107-91fdcc41b5e9`, derived from tags available in the fork. This is not the upstream source version: `go.mod` requires upstream `v1.9.1`, and the replacement points at the exact backport commit above.

`TestMRTRRetryAcrossFreshCallersUsesANewRequestID` makes real HTTP calls through the shared harness MCP client, echoes the opaque server continuation and verifies that a fresh caller's retry has a different JSON-RPC ID. It must remain passing when the replacement is removed.
