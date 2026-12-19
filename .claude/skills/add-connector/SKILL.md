---
name: add-connector
description: How to add a connector - research the provider, decide how apps and people sign in, write a custom connector or a built-in manifest, check it live on staging and prod, and update the CLI, the dashboard and the docs. Read before you add a provider, change a built-in manifest, or bump its revision.
---

# Add a connector

A connector is done when an agent calls its tools for a real account outside Stream, and a
person can set it up through the CLI and the dashboard. A merged manifest is not done.

Most fixes after a connector shipped came from wrong facts about the provider, not from bugs
in the code. Stream's own Slack app could serve only Stream's workspace. Salesforce's MCP
server refused the token of one sign-in method. Slack's token answer did not match its docs.
So most of the steps below come before and after the code. `lessons.md` lists those cases.

**The main path** is what a connection cannot work without: who may register the app, which
credential the provider's MCP server takes, the shape of the token answer, and the endpoints
and token host the manifest names. A fact on the main path that is `unverified` stops the work
at step 1 and blocks the merge at step 4. Probe it live instead.

Connecting an existing connector to an agent is in the `connectors` skill.

## The steps

| Step | What you do | Go on when | Read |
|---|---|---|---|
| 0. Pick the kind | Custom or built-in, channel or not, new or a change | — | below |
| 1. Research | Answer the questions about the provider, each with a source | No answer on the main path is `unverified` | `discovery.md` |
| 2. Decide | Write the decision record | A reviewer has read it | `decisions.md` |
| 3. Build | The manifest and its tests, or the custom connector | The tests pass | `manifest.md`, `custom.md`, `channels.md` |
| 4. Review | A main reviewer and a security reviewer | Both say GO | below |
| 5. Check it live | The checks on staging, then on prod | Every required check passes, with evidence | `verification.md` |
| 6. CLI, dashboard, docs | The PRs in the other repositories | Each is merged, or "not needed, because ..." | `surfaces.md` |

The research and the decision record go in the Linear ticket, not in this repository: they can
name test accounts.

## 0. Pick the kind

| You want | Kind | Code change |
|---|---|---|
| One app uses its own MCP server or HTTP API | custom connector | none: the CLI, the dashboard or the API (`custom.md`) |
| Every app can pick the provider from the catalog | built-in | a manifest in `acceleration/internal/connectors/providers/` (`manifest.md`) |

- The provider sends messages to the agent (a channel): also read `channels.md`.
- You change a built-in that exists: read «Change a built-in» in `manifest.md`. The research,
  the decision and the live checks cover only what the change touches.

## 1. Research the provider

Answer the questions of `discovery.md` in the ticket. Each answer cites a vendor page with the
date you opened it, or a live probe with its UTC time. Do not reuse the answers of a
connector that looks the same. Answer the questions for this provider.

Go on when no answer on the main path is `unverified`. Probe it live when the docs do not say.

## 2. Decide

Write the decision record (`decisions.md`) in the ticket. Each decision names the research
answer it rests on. By default each customer brings their own app, the consent asks only for
the scopes the offered tools need, and a connector that reads private data is `sensitive`.
A reviewer agent reads the record before you write the manifest.

## 3. Build

A built-in: `manifest.md`. A custom connector: `custom.md`. A channel: also `channels.md`.

When the router itself must change (a new manifest field, a hook), ask the router owners
first. Do not add a field for one connector. Only Slack uses `scopes.narrowable`, and
`scheme_endpoints` was removed from `salesforce.yaml` a day after it was added.

## 4. Review

Open the PR as a draft on the `main` branch. Every connector PR gets a main reviewer and a security reviewer, including a revision that
changes only the manifest. The reviewer compares the manifest with the research in the ticket,
not only with the code. Several lessons in `lessons.md` (#822, #980, #987) were found in a
live run after the merge.

The PR body lists the sources, every `# unverified` value, and what the change reaches:
connections and configs on staging and prod (`manifest.md`, «Change a built-in»).

## 5. Check it live

Run the checks in `verification.md` on staging, then the prod ones with the test app. Record
each one in the ticket with its evidence. A check you could not run stays `unverified`. It
does not count as passed.

## 6. The CLI, the dashboard and the docs

Follow `surfaces.md`. A new built-in always needs a small CLI PR that adds its id, and a logo
in the dashboard. The docs merge only after the live checks, and show only what they proved.

## Done

- The research and the decision record are in the ticket.
- The router PR is merged after both reviews and is deployed to staging.
- The live checks passed on staging and on prod. A check left `unverified` is in the ticket
  with its reason. It checks no fact on the main path, and the router owners accepted it.
- A person can set the connector up through the CLI and through the dashboard. A difference
  between the two is written down with its reason.
- The docs are published.
- Stream's own app, if the connector uses one, is in a company account, with a client and a
  callback for each environment.
- A new lesson, if there is one, is a line in `lessons.md`. The ticket is closed with a comment
  that links the evidence.

## Before you ask

| Question | Answer |
|---|---|
| Which scheme? | What the provider supports for an agent acting for someone: OAuth with PKCE (`oauth2_code`) when it has it, otherwise a token (`bearer`, `api_key`). Machine-to-machine OAuth is `oauth2_client_credentials`, but only when the provider's MCP server takes its token. Salesforce's refuses it, so `salesforce.yaml` takes only `oauth2_code` since revision 5. Probe each scheme before you list it |
| Who registers the OAuth client? | The customer (`customer`), or the provider on the fly (`cimd` ahead of `dcr` when supported). Use Stream's own app (`operator`) only when research shows the provider lets it serve every customer (`decisions.md`). Only `slack_bot` uses `managed` (a provider app the router creates) |
| Do I need Go code? | Usually not for a tool connector. A new messaging channel needs Go wiring in the channel bridge (`channels.md`). A sign-in model the router lacks needs a router change first (`decisions.md`). Talk to the router owners before adding a field or a hook, and do not add a field for one connector (step 3) |
| Where does the redirect URI come from? | `<ROUTER_PUBLIC_URL>/v1/agents/connectors/oauth/callback`. Register it at the provider for each environment |
