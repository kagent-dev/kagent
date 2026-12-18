---
name: gh-create-pr
description: Prepare and open GitHub pull requests with clear titles and descriptions.
---

# Create GitHub pull requests

Give reviewers a concise explanation of the problem, the resulting behavior, and why the change works, in the sections of the repository's PR template.

## Scope and authorization

- Before opening a GitHub PR, including a draft PR, show the user the final title, body, repository, base and head branches, and draft or ready status. Wait for explicit confirmation to open that version. A general request to open a PR starts preparation; it does not confirm content the user has not yet reviewed.
- Honor confirmation already given for the same content and destination; do not ask again. If the content, destination, or draft status changes materially after confirmation, present the revised version and obtain confirmation before opening it.
- A request to fix an issue or prepare work against upstream does not authorize opening a PR.
- Never include enterprise issue or PR links, repository-qualified references, or identifying numbers in upstream PR titles, bodies, comments, diagrams, or closing keywords. Describe the problem independently.

## Ground the description in the change

Read applicable repository instructions and PR templates. Establish the intended repository, base, and head; inspect the complete branch diff against the base, relevant code and callers, and actual validation results. Distinguish committed changes from uncommitted work so the description matches what the PR will contain.

Write the body in the sections of the PR template (`.github/pull_request_template.md`), keeping its headings and order:

- **Motivation**: the concrete problem and why it matters.
- **Changes**: the resulting behavior and the mechanism or tradeoff a reviewer needs to understand, as concise bullets. A before/after example helps when the trigger is not obvious.
- **Release notes**: user-facing or breaking changes and upgrade steps, as concise bullets, or `None`.
- **Testing**: new or changed tests and manual verification that actually ran. Do not list CI checks that run anyway.
- **Review notes**: from the `pr-review` author-mode review described below.

Use the available `eitan-voice` skill when writing on Eitan's behalf. Keep the writing direct and conversational. Do not invent testing or narrate every changed file.

In PR descriptions and completion messages, omit lists or caveats about verification that was skipped, unavailable, or blocked by the local environment. Do not imply those checks passed. Report concrete defects, meaningful failed checks, or blockers that require action; avoid routine accounts of verification attempts.

Follow repository title conventions and required templates. Otherwise use a concrete action in the title and only enough structure to help the reader. When scope changes, rewrite the title and body around the final implementation.

## Self-review before opening

Before opening a PR, review the branch with the `pr-review` skill in author mode. Reuse an author-mode review from this session instead of repeating it:

- If HEAD is the reviewed commit and the working tree was clean then and is clean now, skip the review.
- If the reviewed commit is an ancestor of HEAD (`git merge-base --is-ancestor <reviewed-sha> HEAD`) and the merge base with the base branch is unchanged, review only `git diff <reviewed-sha>` plus untracked files.
- Otherwise, for example after a rebase or amend, or with no earlier review, review the full branch diff against its base.

Fix `P0` findings before opening the PR. Fix each `P1` finding or record it under "Intentional trade-offs". Fill the template's "Review notes" from the review: tick the self-review box with your agent and model, list where reviewers should focus, and record deliberate choices under "Intentional trade-offs".

## Explain complex flows with collapsed Mermaid

Add a Mermaid diagram if needed to show complex flows, collapsed at the end of "Changes". Trace the actual flow before drawing it.

- Show the smallest relevant set of components and boundaries. Label arrows with the operation or data they carry; a list of modified files connected by arrows is not an explanation.
- Use a flowchart for relationships or data flow, a sequence diagram when ordering or calls and responses matter, and a state diagram when transitions are the point. Include retries, failures, or before/after views when they explain this change.
- Represent the final implementation accurately, including relevant unchanged context. Distinguish proposed behavior from implemented behavior. Do not invent edges, transaction boundaries, or ownership.
- Keep the problem, resulting behavior, essential caveats, and validation visible outside the collapsed block. The PR must make sense without opening the diagram.
- Wrap each diagram in `<details>` with a descriptive `<summary>`. Omit the `open` attribute so it starts collapsed. Preserve blank lines around the fenced `mermaid` block and before `</details>`; keep the fence unindented. Use ordinary Mermaid syntax supported by GitHub, simple node IDs, and quoted flowchart labels containing punctuation.
- Prefer readable labels and a small diagram over custom colors, themes, or styling. Do not rely on color alone to explain the change.

Illustrative formatting; replace these components and edges with the actual flow:

````markdown
<details>
<summary>How a request reaches the runtime</summary>

```mermaid
flowchart LR
    client["Client"] -->|request| handler["API handler"]
    handler -->|invoke| workflow["Workflow"]
    workflow -->|persist operation| store["Store"]
    workflow -->|launch| adapter["Runtime adapter"]
    adapter -->|create| runtime["Runtime"]
```

</details>
````

Check syntax and every edge against the code. Use an available Mermaid preview or renderer when useful; do not claim GitHub rendering was verified from a raw Markdown check. Do not create a test PR just to preview formatting.

GitHub documents [collapsed sections](https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/organizing-information-with-collapsed-sections) and [Mermaid diagrams in PRs](https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/creating-diagrams).

## Prepare and open

When only drafting or preparing, return the proposed title and body or a local Markdown file. Do not publish it.

When asked to open a PR:

1. Check whether a PR already exists for the intended head and base before creating one. Reuse it within the requested scope instead of creating a duplicate.
2. Ensure the intended changes and relevant checks are ready. Preserve unrelated local work. If a commit is needed within the authorized task, sign it off with `git commit -s`. Push the intended branch as needed; do not force-push or broaden the change just to open the PR.
3. Save the exact body as UTF-8 Markdown under `$TMPDIR`. Present the completed PR for confirmation as described above. Keep it local until the user confirms; silence or elapsed time is not confirmation.
4. Create only the confirmed version. Use a structured API body or `gh pr create --body-file` so backticks, newlines, and Mermaid fences survive unchanged. With `gh`, specify the repository, base, head, and title explicitly; respect the confirmed draft or ready status.
5. If creation returns an ambiguous failure, check whether the PR was created before retrying. Stop and report an unresolved failure rather than repeatedly attempting mutations.
6. Read back the created PR and verify its title, body, target branches, and draft status. Return its URL.
