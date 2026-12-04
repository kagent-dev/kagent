# Installation

`go/core/pkg/install` owns installation, prerequisite setup, bundled PostgreSQL, and uninstall orchestration. The CLI resolves configuration and credentials, reports progress, and checks API reachability.

The current implementation requires a `helm` binary on `PATH`.

Installation has two phases. Planning resolves chart inputs and the controller service account without changing the cluster. Applying executes the plan in dependency order and stops at the first error. Planning may read values files and fetch charts.

The plan installs CRDs before prerequisites, pod certificates, PostgreSQL, Substrate, and kagent. Chart settings and additional database setup are explicit inputs. Command execution and Kubernetes access are injected so tests can exercise the workflow without external services.

The kagent release creates the Substrate WorkerPool and enables the chart's default Harnesses (`kagent-default`, `codex-default`, `claude-default`) on that pool, so a fresh install can run Agents without a hand-written Harness. Operator values files and `--set` overrides can disable them. See [Default Harnesses](configuration-and-compilation.md#default-harnesses).

Model API keys reach Helm through temporary values files with `0600` permissions in private directories. The command runner removes them after each invocation and omits failed-command output that could contain credentials. These files override configured values files while caller `--set` overrides retain their priority. Custom runners must honor `Command.SecretValues` with the same protections. Credentials still become part of Helm release data and Kubernetes Secrets.

Uninstall removes resources in the order needed for controllers to finish cleanup. It preserves external databases and the kagent namespace, and it tolerates resources removed by an earlier attempt. A namespace mismatch stops cleanup before deletion.

## Upgrades and rollbacks

A controller starts against a database that is ahead of it, so replicas of two
adjacent releases can serve side by side during a rollout, and a release can be
rolled back. That compatibility covers what the earlier release already did.
RPCs, API fields, and lifecycle operations introduced by a release can leave
state an earlier controller cannot read, so do not use them until every
controller replica runs the new release and the upgrade will not be rolled back.
