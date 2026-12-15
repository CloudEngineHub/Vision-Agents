# Slack scopes: how Retell, Vercel Connect and ElevenLabs ask for them

Checked on 2026-12-09. Our code is cited at `cfb800084`, except [C1], which is cited at `4b419b4e2` (`slack.yaml` revision 8).

## Answer first

- Retell and ElevenLabs ask every customer for one fixed Slack scope list. The customer cannot change that list on the vendor's app.
- Vercel Connect lets each customer set the scopes on its own connector. Each token request can ask for fewer.
- All three vendors give the agent a bot token, so the agent posts as an app.
- None of them documents a Slack user token for an agent. Our `slack` connector is the only one here that acts as the person.
- ElevenLabs lets a customer bring its own Slack app.
- Vercel Connect lets a customer pick the name and scopes of the Slack app that Vercel creates for it.
- Retell takes no customer client for any OAuth provider.
- Slack supports what we need. The `scope` value on the authorize URL is the list we ask for.
- A later consent adds scopes to the same Slack token. Slack cannot remove a scope from a token without revoking it.
- Slack's MCP server page lists the user scopes for each of its tools. For an agent that only posts messages, that list is `chat:write`.
- We recommend that an app chooses a subset of the scopes in `slack.yaml`, and that we ask Slack for only that subset.
- Per-tool `needs_scopes` then hides the tools that the subset does not cover.
- We build "scopes from the agent's enabled tools" only when the trigger in the last section happens.

## Comparison

Each cell holds one short answer. The sections below give the details and the sources.

| Vendor | Fixed list or chosen scopes | Customer's own OAuth app | User or bot token | More scopes later | What the end user sees |
| --- | --- | --- | --- | --- | --- |
| **Stream today** (`slack`) | Fixed: all 29 user scopes on every consent [C1][C2] | Yes, since #3285 (revision 8) [C1] | User token: the agent acts as the person [C1] | Only through a new manifest revision [C1] | Slack's consent screen with all 29 scopes [C1] |
| **Retell AI** | Fixed, and the list is not published (`unverified`) [R1][R2] | No, for OAuth providers [R5] | Not stated (`unverified`) [R1] | Not documented [R1] | Slack's screen for the "Retell AI" app [R2] |
| **Vercel Connect** | Chosen by the customer per connector [V6] | Vercel creates the Slack app, and the customer names it [V5][V6] | A bot (app subject) in the Slack guides [V6][V9] | Yes, when the user authorizes again [V4] | Slack's install screen for the app the customer named [V5][V6] |
| **ElevenLabs** | Fixed on the shared app: 11 bot scopes [E1] | Yes: "Bring your own app" [E1] | Bot token (`xoxb-`) [E1] | Older connections had to reconnect [E1] | Slack's screen to approve "the requested scopes" [E1] |

## Stream today

- `slack.yaml` asks for 29 Slack user scopes in `scopes.list` [C1].
- The scheme joins the whole list into the authorize URL's `scope` value [C2].
- Since #3285 (revision 8), `client.registration: [operator, customer]` lets a customer use its own Slack app instead of Stream's [C1].
- `github.yaml` allows `[operator, customer]` too [C3].
- `slack_bot.yaml` allows `[operator, customer, managed]` registration [C4].
- `slack.yaml` has no `needs_scopes` on any tool [C1].
- The router already leaves a tool that needs a scope outside `scopes.list` out of the tool list [C5].
- `metabase.yaml` uses `needs_scopes` [C5].
- The scheme stores the scopes Slack actually granted, from the token response [C6].
- `slack_bot.yaml` asks for 3 bot scopes [C4].
- `slack_bot.yaml` revision 7 had no `tool_sources`, so an agent got no Slack tool from it. Revision 8 adds one tool, `post_message_as_bot`, which posts to a channel the bot is in [C4].
- A backend can call Slack's Web API through the `slack_bot` connection proxy [C4].
- Our 29 scopes are Slack's MCP scope table minus `reactions:read`, `todos:read` and `todos:write` [C1][S2].
- So the "Get reactions" and to-do tools cannot work on our connection today [C1][S2].

## Retell AI

Retell has a Slack integration. A user who may install apps in the Slack workspace connects it in the dashboard. The user selects "Continue with Slack", picks the workspace and approves access [R1]. The agent gets one tool, Send Message, which posts to a channel [R3]. Every agent in the Retell workspace can use the connection [R4].

- Scopes: the docs do not list the scopes [R1][R2].
- Scopes: the docs do not offer a choice [R1][R2].
- Scopes: the list is `unverified`. Searched: `docs.retellai.com/integrations/slack.md`, `slack-marketplace.md`, `slack-functions.md`, `overview.md`, and a web search for "Retell AI Slack integration OAuth scopes".
- Own app: no. The Create App API says that OAuth providers "must omit auth_config" [R5].
- Own app: the only customer-registered client in the docs is Salesforce, which uses the client credentials flow [R6].
- Token: the docs do not say whether it is a bot or a user token (`unverified`) [R1].
- Token: the docs say to invite the Retell app to a private channel before posting there [R1].
- Step-up: not documented. The docs mention **Reconnect** only for expired or revoked credentials [R1].
- Consent screen: the Marketplace guide shows "Slack OAuth permission screen for Retell AI" [R2].
- Consent screen: whether the dashboard connection and the Marketplace "Retell AI" app are the same Slack app is `unverified` [R2].

Generic mechanism: Retell's MCP tools take only headers and query parameters [R7]. Retell "doesn't run an interactive OAuth authorization flow" [R7]. Its "Tool Access Scope" picks which MCP tools an agent gets. It is not an OAuth scope [R7].

## Vercel Connect

Vercel Connect is a token broker, not an agent platform. A team creates a connector, and its code asks for short-lived tokens with `getToken` [V1][V2].

- Scopes: the customer sets the bot scopes when it creates the Slack connector [V6].
- Scopes: each `getToken` call can pass `scopes`, and `['*']` asks for the connector's default scopes [V2].
- Scopes: Vercel says to "scope every token request" [V3].
- Scopes: a token can only carry permissions "supported by both Slack and the connector" [V7].
- Scopes: the error when code asks for a scope the connector lacks is `unverified`.
- Own app: the docs list Slack as a "Vercel Managed Connector" [V1].
- Own app: Vercel creates the Slack app, and the customer names it [V5][V6].
- Own app: the CLI help shows a "non-managed" Slack connector made from the customer's own credentials file [V8].
- Own app: no docs page describes that non-managed path (`unverified`) [V8].
- Token: the Slack guides use the `app` subject, so "the agent acts as the application itself" [V6][V9].
- Token: the `user` subject means "posting as the user" in general [V2].
- Token: for Slack users, Vercel says to link the account first [V9].
- Token: whether a Slack connector can hold user scopes is `unverified`.
- Step-up: changing a connector's permissions does not change tokens already granted [V4].
- Step-up: delegated scopes reach a user "only after they authorize again" [V4].
- Step-up: new application permissions need a new installation [V4].
- Consent screen: the user sees Slack's install screen for the app the customer named [V6].
- Consent screen: "Slack propagates the icon to the workspace" [V5].

## ElevenLabs

ElevenLabs Agents has a Slack integration. It is an inbound channel with two tools, `slack_add_reaction` and `slack_remove_reaction` [E1].

- Scopes: the shared ElevenLabs app asks for a fixed list of 11 bot scopes, from `app_mentions:read` to `reactions:write` [E1].
- Scopes: the docs offer no way to choose them on the shared app [E1].
- Scopes: with its own app, the customer adds the bot scopes in Slack itself [E1].
- Own app: yes. "Bring your own app" takes the bot token and signing secret [E1].
- Own app: ElevenLabs suggests it when the bot must "appear under your brand", or when an admin must install apps [E1].
- Token: a bot token, `xoxb-` [E1].
- Token: a turn from Slack also carries Slack's `action_token`, for Slack APIs that act for the person who wrote to the bot [E1].
- Step-up: when the shared app added `reactions:read`, older connections had to reconnect [E1].
- Step-up: with its own app, the customer reinstalls the app after it adds a scope [E1].
- Consent screen: the user picks a workspace and approves "the requested scopes" [E1].
- Consent screen: with its own app, the bot shows the customer's name and icon [E1].

Generic mechanism: a workspace auth connection of type `api_integration_oauth2_custom_app` holds the customer's client id and a `scopes` list [E2]. The Salesforce guide says to leave scopes blank to use the app's defaults [E3]. Google Calendar asks for a fixed list of 3 scopes [E5]. MCP servers take a secret token and headers, and the MCP page describes no OAuth flow [E4].

## What Slack's docs say

What we ask for:

- An app puts the bot scopes it wants in `scope` and the user scopes in `user_scope` [S1].
- The user-token flow at `oauth/v2_user/authorize` takes them in `scope` [S1].
- Slack's own example asks for one scope only [S1].

A scope the app does not have:

- A scope that does not exist gives `invalid_scope` [S1].
- A published app whose scopes are not approved gives `unapproved_scope` [S1].
- In the enterprise-managed assertion grant, Slack answers `no_app_scopes_requested` when no requested scope is configured on the app [S6].
- What the browser flow does with a real scope that the app's settings lack is `unverified`. Searched: `installing-with-oauth`, `oauth.v2.user.access`, `reference/app-manifest`, `app-management/distribution`, and a web search on docs.slack.dev and api.slack.com.

Scopes add up:

- A second consent adds the new scopes to the token: "each scope you request is additive" [S1].
- Slack cannot remove a scope: "It is not possible to downgrade an access token's scopes" [S1].
- A removed scope stays on existing tokens until they are revoked [S5].
- The docs state this for the OAuth flow in general. Whether `v2_user` differs is `unverified` [S1].

Optional scopes:

- Since 2026-03-16, an app can mark scopes as optional [S3].
- Users then see those scopes apart and choose which to grant [S1][S3].
- Optional scopes must also be in the main `user` list [S4].
- Adding optional user scopes needs a reinstall [S5].

MCP scopes per tool:

- Slack's MCP server page has a table "OAuth scopes needed on user token for different tools" [S2].
- For example, "Send message" needs `chat:write` [S2].
- Only Marketplace apps and internal apps can use the Slack MCP server [S2].

## What this means for us

**Recommendation: let an app choose a subset of the scopes in `slack.yaml`, and send only that subset on the authorize URL.**

- This is Vercel Connect's model: the scopes belong to the customer's connector, not to the vendor [V6][V2].
- Retell and ElevenLabs keep a fixed list, but theirs are short bot lists [E1].
- Slack accepts a shorter `scope` list [S1].
- An app whose agent only posts messages would choose `chat:write`, the scope Slack gives for "Send message" [S2].
- We add `needs_scopes` to the tools in `slack.yaml`, taken from Slack's table [S2].
- The router already leaves out a tool whose scopes were not asked for [C5].
- For the subset to hide tools, the router's check must read the app's subset, not only `scopes.list` [C5].
- Growing the subset later works: Slack adds the new scopes when the user consents again [S1].
- Vercel and ElevenLabs also ask users to authorize again [V4][E1].
- Shrinking the subset does not shrink old tokens [S1][S5].
- After a shrink, the router must either revoke and ask for consent again, or keep calling the old token with fewer tools [S1][S5].
- If Stream's Slack app is a Marketplace app, any scope outside its approved set fails with `unapproved_scope` [S1].
- A subset of approved scopes is safe [S1].
- Whether Stream's app is a Marketplace app or an internal one is `unverified`.

**When to derive the scopes from the agent's enabled tools:** this is the more complex option. Build it when one app runs several agents with different Slack tools on the same user's connection, and a customer asks that each agent's consent show only its own tools. Until then, the app-level subset covers an app whose agent only posts messages with one setting.

**Not chosen: Slack's optional scopes.** They move the choice to each end user [S3]. They are also one setting on Stream's app for every customer [S4].

**A related point, not decided here.** All three vendors post as a bot [V6][E1][R1]. Our `slack` connector posts "as you" because it holds a user token [C1]. An agent that only posts updates may fit the `slack_bot` connector better, and its revision 8 has a tool to post first, `post_message_as_bot` [C4]. That is a separate design question.

## Claims marked unverified

- Retell: its Slack scope list, whether its token is a bot or a user token, and whether the dashboard connection and the Marketplace "Retell AI" app are the same Slack app. Searched: the Retell Slack pages in Sources, `docs.retellai.com/llms.txt`, and web searches for the Retell Slack app's scopes and Marketplace listing.
- Retell: any step-up consent for Slack. The docs mention only **Reconnect** for expired or revoked credentials.
- Vercel Connect: whether a Slack connector can hold user scopes or serve a `user` subject. Searched: `vercel docs search "Slack connector user scopes act as user"` and `"slack connector bot scopes advanced settings"`.
- Vercel Connect: the error when `getToken` asks for a scope the connector lacks.
- Vercel Connect: a customer's own Slack app. Only the CLI help shows it; no docs page describes it.
- ElevenLabs: any way to choose scopes on the shared Slack app, and the text of the consent screen.
- ElevenLabs: OAuth for MCP servers. The MCP page lists only a secret token and headers.
- Slack: what the browser authorize flow does with a real scope that the app's settings lack.
- Slack: whether additive scopes work the same in the `v2_user` flow. The docs say it for the OAuth flow in general.
- Stream: whether Stream's Slack app is a Marketplace app or an internal app.

## Sources

All pages were opened on 2026-12-09.

Retell AI

| ID | URL | Quote |
| --- | --- | --- |
| [R1] | https://docs.retellai.com/integrations/slack.md | "invite the Retell app to that channel in Slack first"; "select **Reconnect** in the connection settings" |
| [R2] | https://docs.retellai.com/integrations/slack-marketplace.md | "Review the Slack permissions, then select **Allow** to finish installing the app." |
| [R3] | https://docs.retellai.com/integrations/slack-functions.md | "Send Message lets your voice or chat agent post to a channel" |
| [R4] | https://docs.retellai.com/integrations/overview.md | "every agent in your workspace can use the connection" |
| [R5] | https://docs.retellai.com/api-references/create-app.md | "Providers using OAuth must omit auth_config and be authorized through connect-app." |
| [R6] | https://docs.retellai.com/integrations/salesforce.md | "Retell authenticates with the **OAuth 2.0 client credentials flow**." |
| [R7] | https://docs.retellai.com/build/single-multi-prompt/mcp.md | "it doesn't run an interactive OAuth authorization flow" |

Vercel Connect

| ID | URL | Quote |
| --- | --- | --- |
| [V1] | https://vercel.com/docs/connect ("Connector ownership models") | "Slack, GitHub, Linear, Microsoft, Snowflake, and Salesforce use this model." |
| [V2] | https://vercel.com/docs/connect/concepts/tokens ("Scoping a token", "Subject types") | "Pass `['*']` to request the connector's default scopes"; "posting as the user" |
| [V3] | https://vercel.com/docs/connect/concepts/authentication ("Recommendations") | "Scope every token request." |
| [V4] | https://vercel.com/docs/connect/concepts/installations | "New delegated scopes reach a user only after they authorize again." |
| [V5] | https://vercel.com/docs/connect/concepts/connectors ("Branding", "Deleting a connector") | "Slack propagates the icon to the workspace."; "such as a Slack app or a Microsoft Entra app, stay at the provider" |
| [V6] | https://vercel.com/kb/guide/build-a-slack-bot-with-vercel-connect | "set its scopes and events there"; "Select your Slack workspace and name the app"; "the agent acts as the application itself" |
| [V7] | https://vercel.com/kb/guide/python-and-vercel-connect | "You can only request permissions supported by both Slack and the connector." |
| [V8] | `npx vercel@latest connect create slack --help`, run 2026-12-09; also https://vercel.com/docs/cli/connect | "Create a non-managed connector, reading credentials from a file" |
| [V9] | https://vercel.com/docs/chat-sdk/integrations/connect | "The Slack helper authenticates the bot as an app." |

ElevenLabs

| ID | URL | Quote |
| --- | --- | --- |
| [E1] | https://elevenlabs.io/docs/eleven-agents/customization/integrations/slack.md | "The ElevenLabs Slack app requests the following scopes:"; "connect using a Slack app you create and own"; "Copy the **Bot User OAuth Token** (starts with `xoxb-`)"; "If your connection was created before, reconnect it." |
| [E2] | https://elevenlabs.io/docs/api-reference/workspace/auth-connections/create.md | `api_integration_oauth2_custom_app` ... "`scopes` (list of string, optional)" |
| [E3] | https://elevenlabs.io/docs/eleven-agents/customization/integrations/salesforce.md | "Leave blank to use default scopes from your External Client App" |
| [E4] | https://elevenlabs.io/docs/eleven-agents/customization/tools/mcp.md | "**Secret Token** (optional): Authorization header value" |
| [E5] | https://elevenlabs.io/docs/eleven-agents/customization/integrations/google_calendar.md | "The integration requests the following Google OAuth 2.0 scopes:" |

Slack

| ID | URL | Quote |
| --- | --- | --- |
| [S1] | https://docs.slack.dev/authentication/installing-with-oauth/ | "each scope you request is additive to the scopes you've already been awarded"; "It is not possible to downgrade an access token's scopes."; "`invalid_scope` : Occurs if requesting a non-existent scope"; "requested scopes aren't approved either because they're still in review" |
| [S2] | https://docs.slack.dev/ai/slack-mcp-server/ | "OAuth scopes needed on user token for different tools"; "Only Marketplace apps and internal apps can use the Slack MCP server." |
| [S3] | https://docs.slack.dev/changelog/2026/03/16/optional-scopes/ | "Users now see optional scopes presented separately during installation" |
| [S4] | https://docs.slack.dev/reference/app-manifest/ | "Optional scopes must also be listed in the corresponding user fields." |
| [S5] | https://docs.slack.dev/app-management/distribution/ ("When is a reinstall required?") | "existing tokens retain the removed scope until the token is revoked" |
| [S6] | https://docs.slack.dev/reference/methods/oauth.v2.user.access/ | "None of the scopes requested in the identity assertion are configured on the app." |

Code (this repo at `cfb800084`, except [C1] at `4b419b4e2`; paths under `acceleration/`)

| ID | Where | What it shows |
| --- | --- | --- |
| [C1] | `internal/connectors/providers/slack.yaml:39`, `:59`, `:68-97` | `authorize: https://slack.com/oauth/v2_user/authorize`; `registration: [operator, customer]`; 29 user scopes in `scopes.list` |
| [C2] | `internal/connectors/schemes/oauth2code/scheme.go:295-297` | `query.Set("scope", strings.Join(scopes, separator(m)))` over the whole `m.Scopes.List` |
| [C3] | `internal/connectors/providers/github.yaml:110` | `registration: [operator, customer]` |
| [C4] | `internal/connectors/providers/slack_bot.yaml:31`, `:43`, `:49`, `:60` | `api_base`, `registration: [operator, customer, managed]`, `list: [chat:write, channels:history, im:history]`; no `tool_sources` block. Revision 7 (at `91d234f6e`) has none either; revision 8 adds one with `post_message_as_bot` |
| [C5] | `internal/connectors/core/manifest.go:373-379`, `:404-414`; `internal/connectors/providers/metabase.yaml:92` | `NeedsScopes`; `UnaskedScopes` leaves out a tool whose scopes `scopes.list` lacks; a manifest that uses `needs_scopes` |
| [C6] | `internal/connectors/schemes/oauth2code/exchange.go:209-220` | `scopes()` keeps the scopes in the token response, else the requested ones |
