---
name: release
description: Cut a release of the whole repo - write its section of the root CHANGELOG.md, tag `vX.Y.Z` on main and publish the GitHub release, which publishes the in-repo SDKs. Read before tagging a release, or when asked to update CHANGELOG.md. Not for router deploy tags (`accelerate-v*`, the `deploy` skill) or SDK tags (each `sdk-<lang>` skill).
---

# Release

A release is one version of the whole repo: the router, the in-repo SDKs, and the apps. It is a
tag `vX.Y.Z` on a `main` commit and a GitHub release for that tag. The GitHub release starts
`.github/workflows/release-sdks.yml`, which runs the release workflow of the .NET
and Dart SDKs (the `release-sdks` skill). The Android (Kotlin), Swift, JavaScript/TypeScript,
Python, PHP, Rust, and Ruby SDKs are not released from here: they are released, with their own versions, from
[GetStream/stream-agents-android](https://github.com/GetStream/stream-agents-android),
[GetStream/stream-agents-swift](https://github.com/GetStream/stream-agents-swift),
[GetStream/stream-agents-js](https://github.com/GetStream/stream-agents-js),
[GetStream/stream-agents-python](https://github.com/GetStream/stream-agents-python),
[GetStream/stream-agents-php](https://github.com/GetStream/stream-agents-php),
[GetStream/stream-agents-rust](https://github.com/GetStream/stream-agents-rust),
[GetStream/stream-agents-go](https://github.com/GetStream/stream-agents-go), and
[GetStream/stream-agents-ruby](https://github.com/GetStream/stream-agents-ruby).
Router deploy tags (`accelerate-v*`) and SDK tags (`sdk-dotnet-v*`, `sdk-dart-v*`) are not
releases here and get no CHANGELOG section.

Ask the human before step 4.

## 1. Find the previous release and choose the version

```bash
gh release list -R GetStream/Agents --limit 50 --json tagName,publishedAt \
  --jq '[.[] | select(.tagName | test("^v?[0-9]+\\.[0-9]+\\.[0-9]+$"))] | sort_by(.publishedAt) | last | .tagName'
```

This prints the newest release whose tag is a bare version. Tags are `vX.Y.Z`; `0.7.0` is the
one exception, with no `v`. While the version is 0.x, a breaking change bumps the minor and
anything else bumps the patch.

## 2. Write the CHANGELOG section in a PR

On a branch from `origin/main`, list what merged since the previous release:

```bash
git log <previous tag>..origin/main --oneline | grep -E '\(#[0-9]+\)$|Merge pull request #[0-9]+ '
```

Do not add `--first-parent`: a PR that reached `main` inside a merge commit (the #2030 accelerate
merge) is not on the first-parent chain, and the list would miss it (#2053). The second pattern
lists a PR merged by a `Merge pull request #N` commit (#2088).

In the root `CHANGELOG.md`:

- Rename `# Unreleased` to `# vX.Y.Z`, and add a new, empty `# Unreleased` above it.
- Keep three sections, in this order: `## Breaking Changes`, `## New Features`, `## Bug Fixes`.
  Merge sections that appear twice or under another name (`## Features`).
- Add an entry for each user-facing PR that has none: a `###` title and one or two sentences,
  ending with the PR number, e.g. `(#2207)`. Since AI-3557, PRs add only breaking-change lines,
  so most of the entries are written here. Skip docs-only, CI-only, test-only and skill-only PRs.

For the release to publish the Dart SDK too, set `version` in
`sdks/dart/stream_agents_core/pubspec.yaml`, `sdks/dart/stream_agents_ui/pubspec.yaml`, and
`sdks/dart/stream_agents_voice/pubspec.yaml` (along with their inter-package constraints) and
`sdkVersion` in `sdks/dart/stream_agents_core/lib/src/backend.dart` to `X.Y.Z`, and add the
entries to their `CHANGELOG.md` files: Dart is published at the version its pubspecs name. Before
tagging, run "Release all SDKs" as a dry run with `version` `X.Y.Z` (the `release-sdks` skill).

Open the PR with the title `Release vX.Y.Z: CHANGELOG`. It needs one approving review. Merge it
before you tag.

## 3. Tag the merge commit

```bash
set -euo pipefail
git fetch origin --tags
SHA=<merge commit of the CHANGELOG PR>
git merge-base --is-ancestor "$SHA" origin/main
test -z "$(git tag --points-at "$SHA")"
git tag vX.Y.Z "$SHA"
git push origin vX.Y.Z
```

## 4. Publish the GitHub release (ask first)

```bash
gh release create vX.Y.Z -R GetStream/Agents --verify-tag --title vX.Y.Z \
  --generate-notes --notes-start-tag <previous tag> \
  --notes "Changelog: https://github.com/GetStream/Agents/blob/vX.Y.Z/CHANGELOG.md (section \`# vX.Y.Z\`)"
```

The body is GitHub's generated list of merged PRs, with the `--notes` line before it
(`gh release create --help`: "Additional release notes can be prepended to automatically
generated notes by using the `--notes` flag"). The CHANGELOG section is not copied into the body.

## 5. Check what was published

- `gh run list -R GetStream/Agents --workflow release-sdks.yml --event release --limit 1` must
  show `success`. Its summary has one row per SDK; a failed one is released again alone (the
  `release-sdks` skill).
