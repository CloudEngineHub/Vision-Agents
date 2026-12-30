---
name: pr
description: Create a draft pull request for the Vision-Agents repo using gh CLI.
---

# Pull Request (Vision-Agents)

## Before creating

- Run `git log main..HEAD --oneline`. If the branch contains more than one independent logical change, STOP and ask the user whether to split it before proceeding.
- Run `uv run --no-sync dev.py check`. Skip if the diff does not touch Python code (`*.py`) or `pyproject.toml` — e.g. docs-only, `.gitignore`, `.github/`, or `.claude/` changes.
- Do not run integration tests locally, CI handles them.
- Do not edit the root `CHANGELOG.md`: it is written once per release (Changelog in `AGENTS.md`). The one exception is a line under `# Unreleased` → **Breaking Changes** for a PR that breaks a published SDK's API. Put what users need to know in the PR body.

## Docs

A PR that changes what a developer sees ships its docs. Here that means `acceleration/api/openapi.yaml` (an operation, a field, an error code), a built-in connector manifest in `acceleration/internal/connectors/providers/*.yaml`, or a provider or model in `acceleration/internal/routing/router.yaml`. Tests and test data do not count. The CLI and the SDKs live in their own repos; the CLI has the same rule and check (in review there).

- Write the docs change in getstream.io with the `docs` skill and open it as its own PR, at the same time as this one. Its description links back to this PR.
- The docs PR merges only once the release that carries this change is out, its snippets ran against that release, and it passed getstream.io's `docs-quality` skill.
- Put one line in this PR's description, outside `## Why`:
  - `Docs: GetStream/getstream.io#1234`: the paired docs PR.
  - `Docs: AI-1234 <why the docs come later>`: a docs ticket, when the page waits on something else.
  - `Docs: not needed, <why>`, with a reason of at least 10 characters: no page shows what changed, such as a reworded description or an error code no page quotes. `content/docs/agents/api/errors.md` is generated from each release's spec, so a new error code does not need a hand-written page.
- This repo is public: the line carries the PR number or the ticket id, never a Linear URL or internal detail.
- The `Docs link` check fails a PR that changes those files and has no valid line.

## Creating

- Always `gh pr create --draft`. Push the branch first.
- A draft runs no CI workflow; CodeQL and CodeRabbit still run. `gh pr ready` starts the workflows whose paths the PR touches, and every push after it runs them again, so mark it ready once the branch is done, not before.
- Follow `.github/pull_request_template.md`. Read every commit on the branch, do not summarise from the latest commit alone.

## Title

- Aim for 50 characters, never more than 65. The repo only squash-merges and uses the PR title as the commit subject on `main` once a PR has two or more commits, and GitHub appends ` (#NNN)`. 65 plus that suffix stays within the 72 GitHub's docs give as the commit title maximum; 50 is what `git help commit` and Pro Git recommend.
- Say what changes, not how. The ticket id (`AI-833`) counts toward the limit; details go in the body.
- Bad, 85 characters: `feat(connectors): connector definitions table seeded from built-in manifests (AI-833)`. Good, 44: `AI-833: connector definitions with revisions`.

## Body

- `## Why` is at most three plain sentences: what was wrong or missing, what the PR changes, and the result. A reader who stops after them knows what the PR does. No file paths or decision history there, and no PR numbers; a link to a public issue is the one exception. Context a reviewer needs beyond them (background, a decision and the option it beat) goes after `## How it works`, under a heading that states the point.
- Explain with pictures, not paragraphs. Near the top, a `## How it works` section shows the idea with a chart. Give small tables for "change → result → test that proves it" and for before/after.
  - **ASCII, in a fenced code block,** for branching logic (a tree) and data flow (boxes and arrows). Mermaid stacks these as tall columns of boxes; ASCII is shorter and reads the same in `gh pr view`. Draw with `├─ └─ │ ->` and keep each line within 80 columns, the default terminal width.
  - **A mermaid `sequenceDiagram`** for a protocol or concurrency. It spreads across, not down, so ASCII saves no height, and the actor columns leave too little width for the messages. No `;` inside a message (it splits statements).
  - Name each actor in full, or by a short form readers already know (`PG` for Postgres). No one-letter keys: the reader should not look anything up.
  - After creating the PR, open it and check that each chart renders and lines up.
- Keep prose short: one or two sentences per point, and nothing a diagram or table already shows. A reviewer should get the idea in a minute without a wall of text.
- Cite evidence: `file:line`, test names, commits. Mark anything not checked as unverified. Detail a reader checks only when in doubt (the commands run, mutation lists, review rounds) goes in one `<details>` block that closes `## Validation`; a query plan keeps its own block (see SQL changes).
- `## Changes`, if included, is high-level; never per-bullet justifications, those belong in the context section after the chart.
- Link public GitHub issues inline within `## Why` (e.g. "users reported X (#478)"), not as a trailing `Fixes #N`.
- Do not paste CI, lint, or tool output in the body.
- Do not hard-wrap paragraphs. GitHub renders each newline inside a paragraph as a visible line break, so a 72-column-wrapped paragraph becomes a staircase. Write each paragraph or bullet as one unbroken line; rely on the browser to soft-wrap. Only use newlines to separate paragraphs, list items, or block elements.

## SQL changes

When a PR changes the shape of a query, for performance or any other reason, the body shows the evidence. Query plans are the one tool output the body carries.

- **Query, before and after, side by side.** Use an HTML table with one column per version. A markdown table cannot hold a code block.
- **Plans, before and after, collapsed.** Run `EXPLAIN (ANALYZE, BUFFERS)` on both versions against the same data, and put each in a `<details>` block. Compare buffers (`shared hit`, `read`), not only time: a warm cache can make a slow plan look fast. Say where you ran them and on how many rows.
- **The outcome, in one line or a small table.** Show what got better and by how much, both for the query (buffers, rows scanned, time) and for whoever uses it (the endpoint, the page, the job).

````markdown
<table>
<tr><th>Before</th><th>After</th></tr>
<tr><td>

```sql
SELECT ... ORDER BY revision DESC LIMIT 1
```

</td><td>

```sql
SELECT DISTINCT ON (customer_id, id) ...
```

</td></tr>
</table>

<details><summary>Plan before: <code>EXPLAIN (ANALYZE, BUFFERS)</code>, staging, 1.2M rows</summary>

```
Seq Scan on connector_definitions ... Buffers: shared hit=120 read=8410
```

</details>

<details><summary>Plan after</summary>

```
Index Scan using connector_definitions_pkey ... Buffers: shared hit=4
```

</details>

| | Before | After |
| --- | --- | --- |
| Buffers (hit + read) | 8,530 | 4 |
| Execution time | 412 ms | 0.08 ms |
| `GET /v1/agents/connectors` p95 | 450 ms | 15 ms |
````

The numbers in the example are made up, to show the shape. A real PR uses only numbers from plans it ran.
