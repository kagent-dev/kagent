# Prepared repository workspaces

`Agent` and `SandboxTemplate` can select initial Git repositories. Kagent checks
them out under `/data/workspace` during golden preparation, before runtime
readiness. Substrate captures the checkouts in its VOLUMES snapshot;
new instances receive independent writable copies before their first turn or
guest operation.

Repository selection belongs to the concrete Agent. AgentTemplates contain
reusable behavior and have no workspace field, including when used inline.
Several Agents can reuse the same template with different repositories.
Shared subagents use the root Agent's disk.

Use a full commit SHA for reproducible source contents. A branch or tag is resolved
when the runtime is prepared; newly created Sessions and Sandboxes can therefore
start from an older commit even after the remote ref moves.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: repo-coder
spec:
  template:
    ref: {name: coding-agent}
  harnessRef: {name: codex}
  workspace:
    repositories:
      - url: https://github.com/org/repo.git
        ref: 0123456789abcdef0123456789abcdef01234567
        credentialRef: {name: github-git, key: authorization}
```

The same `spec.workspace.repositories` list applies to SandboxTemplates. A single
unnamed repository keeps the existing checkout at `/data/workspace`.
An omitted or empty list selects an empty initial workspace.

With multiple repositories, each checkout defaults to the last URL path segment
without the trailing `.git`. Set `name` to override it, for example to check
out `web-client.git` as `frontend`. Names must be unique lowercase DNS labels.
If two URLs end in `api.git`, give at least one a different name. Use an explicit
name for a repository like `My_API.git` whose default is invalid.

```yaml
workspace:
  workingDir: frontend
  repositories:
    - name: frontend
      url: https://github.com/org/web-client.git
      ref: 0123456789abcdef0123456789abcdef01234567
    - url: https://github.com/org/api.git
      ref: 89abcdef0123456789abcdef0123456789abcdef
```

`workingDir` is relative to `/data/workspace`. Omit it or use `.` to start at
the workspace root. For named checkouts, admission requires the first segment
of any other path to match a checkout name exactly. For example, `api/src`
selects a directory in `api`, while `api-v2/src` requires a checkout named
`api-v2`. A single unnamed checkout can use a path such as `src` directly.
Preparation checks that the directory exists and resolves inside the workspace.
Repository order never selects the starting directory. Each entry retains its
own ref and credential reference.

The **16-repository limit** keeps the name uniqueness rule within Kubernetes'
CEL admission cost budget. Preparation checks out repositories sequentially
under **one three-minute deadline**. Large repositories or slow transfers can
exhaust that budget with fewer than 16 entries. Kagent publishes the workspace
only after every checkout and the directory check succeed.

## Relative paths

With `workingDir: frontend`, commands start in `/data/workspace/frontend`.
Sandbox file transfers always use the workspace root so callers can address
every checkout by its name, even when commands start in a nested directory.

| Operation | Frontend README | API README |
| --- | --- | --- |
| Command or Go ADK file tool | `README.md` | `../api/README.md` |
| Sandbox file API, CLI upload/download or MCP file tool | `frontend/README.md` | `api/README.md` |

`kagent sandbox exec` uses the guest's starting directory unless you pass
`--cwd`. A process override affects only that command.

## Repository instructions

For named checkouts, Go ADK, Codex, and Claude append the same layout note to
the Agent's instructions. It gives the starting directory, each checkout's name
and absolute path, and a reminder that startup does not automatically load
instruction files from sibling checkouts. An Agent starting in `frontend` can
therefore discover `api` without assuming a particular checkout order.
Empty workspaces and unnamed checkouts leave the prompt unchanged. The
Sandbox guest has no model prompt.

The Agent author decides how to apply repository guidance and report results.
Kagent leaves the instruction files in place. Codex loads the instruction chain
leading to its starting directory, including applicable nested overrides.
Starting at the common parent loads neither checkout's instructions. Claude
keeps its native discovery rules. Go ADK provides file tools for reading
repository guidance.

## Commit selection

`ref` is a required full commit SHA, branch, or tag. Preparation fetches that ref and
checks out its commit with detached HEAD, retaining `.git`. New Sessions and
Sandboxes reuse the prepared commit even if the branch moves. There is no fetch
at Session creation, first turn, resume, or checkpoint fork.
Both SHA-1 and SHA-256 Git repositories are supported.

Each repository can set its own `depth`. It determines how much history
preparation fetches. Runtimes need their own repository access to fetch more.

```yaml
workspace:
  repositories:
    - url: https://github.com/org/repo.git
      ref: main
      depth: 0
```

- Omitted: only the selected commit.
- `0`: the full history of `ref`.
- `1` or more: a shallow history of that depth. A depth of 2 includes every
  immediate parent, so a merge can yield more commits than the depth.

Other branches and tags are not fetched. The fetch must finish within the
three-minute checkout timeout, so prefer a bounded depth for large repositories.

Upgrade the CRDs, controller, Agent runtime images, and Sandbox guest image before
setting `depth`, including runtime images pinned by a Harness. Agent runtimes that
predate the field ignore it and fetch only the selected commit; an older Sandbox
guest fails preparation. Remove `depth` before rolling back to a release without it.

For example, if `main` points to commit A during preparation and later advances
to B, new instances may continue to receive A. A configuration change that causes
another preparation, such as a runtime image update, can resolve `main` to B.
Branch and tag names therefore do not guarantee either the latest commit on every
Session or the same commit across preparations. Pin a full SHA when the exact
source version matters, and update `ref` to a new SHA to select a new version.

Wait for the desired revision to become Ready before creating instances that
require the updated source. A preparation failure leaves the previous successful
revision available. Existing instances, create retries, and forks retain their
pinned revision and saved files.

Failed workspace preparations use the shared Agent/Sandbox golden retry
controller. Failed template identity, failure time, and retry count survive
controller restarts. Retries wait 15 seconds, 1 minute, 4 minutes, then 10 minutes,
with up to 20% jitter; deletion is fenced to the failed template's UID.
`ActorTemplateRetrying` reports this state. Correcting a credential can recover a
failed preparation without changing the source specification. A successful
snapshot is retained when credentials rotate.

## Ownership and lifecycle

```mermaid
flowchart LR
    S[Resolve effective source] --> C[Compile configuration and preparation access]
    C --> G[Golden actor checks out repository]
    G --> R[Runtime readiness]
    R --> V[VOLUMES golden snapshot]
    V --> P[Publish successful revision]
    P --> I[New instance restores private files]
```

The compiler resolves source references; it never clones repositories. Agent
workspace configuration travels in the existing immutable bootstrap bundle with
the harness configuration and Agent Card. The runtime verifies and saves that
bundle under `/data/kagent/bootstrap`, then initializes the workspace before
readiness. Restores reuse both the bundle and the checkout. Standalone Sandbox
uses its managed guest's compiled startup configuration and has no Agent bundle.

The shared Go runtime stages all checkouts on the durable filesystem and
publishes them together before readiness. The receipt at
`/data/.kagent-workspace/complete.json` records a SHA-256 digest of the
deterministically encoded workspace configuration. A single unnamed checkout
keeps the flat `url` and `ref` fields and its version 1 receipt with one commit.
Converting that configuration to a list would change the digest and cause
restored workspaces to reject their existing receipts. Named checkouts use a
list sorted by name and a version 2 receipt mapping each name to its original
commit. Both formats fit within 4 KiB. Interrupted publication can resume.
Unexpected nonempty files without a receipt cause initialization to fail.

The receipt sits outside the checkout. Restarts preserve changed HEAD, edited and
untracked files, and deliberate removal of `.git` or the checkout. If a Session
renames or removes its configured `workingDir`, the next wake or checkpoint fork
starts in `/data/workspace` without recreating the directory or fetching from Git.
The same fallback applies to a restored Sandbox. A path that points outside the
workspace or names a regular file still fails. Removing the private initialization
metadata corrupts the workspace state.

Substrate owns golden actors, outbound access before readiness, snapshotting,
and cleanup. Kagent publishes only prepared revisions. Normal Actor creation uses
Substrate's default, which freezes the template's current golden snapshot at
creation. Checkpoint forks select their checkpoint tag explicitly. Session creation
remains suspended/lazy: disk restoration occurs when the Actor wakes.
No new Session phase, database schema, or activation RPC is needed.

## Credentials and runtime support

HTTPS is the supported transport. `credentialRef` is an optional same-namespace
Secret key containing the complete Authorization header value, for example
`Basic <base64(user:token)>`. The golden sends an inert header which Substrate
replaces at its egress gateway. The real value never enters runtime configuration,
Git remotes, environment variables, or the durable snapshot. Redirects, interactive
credential prompts, inherited Git configuration, and checkout hooks are disabled.

`credentialProvider` is the alternative to `credentialRef`, for a credential
that does not live in a Secret, such as a short-lived token; set at most one:

```yaml
workspace:
  repositories:
    - url: https://github.com/org/repo.git
      ref: main
      credentialProvider:
        name: github-app.example.com
        path: my-org/git-authorization
```

It follows the rules of an
[EgressPolicy credential provider](egress-policies.md#use-an-external-credential-provider):
the provider must be registered with the egress gateway,
reserved names are refused, and the credential is always requested under the
namespace of the Agent or SandboxTemplate. There is no prefix: like the Secret,
the provider must return the complete Authorization header value. The provider
sees the identity of the golden actor that prepares the workspace, not of a
later instance, and must authorize that identity.

The immutable Agent golden policy combines source access with controller
bootstrap access using the dedicated `kagent-bootstrap` Actor JWT audience.
The gateway selects the Git Authorization header by HTTPS origin (host and
port). Two private repositories on `github.com` must therefore use the same
Secret key or the same provider and path. Different repository paths cannot
select different credentials. The compiler names the affected checkouts if
their references conflict.

General runtime grants and live `egressPolicyRefs` are excluded from preparation.
The source grant is never added to an instance's runtime policy. Grant ongoing
Git access separately when an agent needs to fetch or push after preparation.

Go ADK, Codex, Claude, and the managed Sandbox guest initialize the source
before serving traffic. Python ADK and BYO runtimes reject configured sources.

Claude and Codex set private permissions on the workspace root. They preserve
permissions on nested working directories, including the targets of symlinks
that stay within the workspace.

Before each turn, the Codex adapter rejects `.codex/config.toml` in the
starting directory or any ancestor up to the workspace root. The check also
covers the resolved path through a symlink. Configuration in an unrelated
sibling checkout does not block the turn.

All managed Claude agents load workspace instructions through explicit
additional-directory support, including agents without a Git source and
instruction files written during a Session. Project settings and hooks
remain disabled.

Sandbox tools images must contain Git. The managed guest is mounted as an
executable volume, so Git in the guest image is not available to a different
tools image. Missing Git fails preparation. Submodules, LFS downloads, dependency
installation, setup scripts, and SSH are not implemented.

The kagent installer enables the `GoldenEgressPolicy` and
`PerTemplateSnapshotLocation` previews in Substrate. Substrate installs golden
egress before resume. Ordinary Actors receive their own policies.

The four-minute workspace wakeup probe includes bootstrap and harness startup
around the three-minute checkout budget. Substrate's actor workflow deadline
also covers image downloads and boot time; operators need to account for those
costs when configuring it. The current workers can still wait for the full probe
window after an early application exit. Shared retries do not shorten that
failure-detection interval.
The original commit can be read from the receipt; no public resolved-commit
status is synthesized from a mutable ref.
