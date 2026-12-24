---
name: connectors
description: Walks a developer through connectors end to end - the terms, turning them on in the router, connecting an account, giving an agent a connector's tools (one app account or each user's own), a channel such as the Slack bot, and what to check when something stays silent. Read before you connect a connector to an agent, set one up locally or on staging, or debug one.
---

# Connectors

A connector lets an agent call tools at a provider (GitHub, Linear, Slack) with an account
that someone connected. The router keeps the credential sealed and adds it to each call.
The agent's own code never sees a token.

Connectors replaced plugins. The router refuses a config naming `plugins`, `plugin_events` or
`mcp_servers` and opens none a stored config still names.

To add a new connector to the catalog, read the `add-connector` skill.

## Terms

One word, one meaning. The full table is in `acceleration/internal/connectors/core/AGENTS.md`.

| Term | What it is | Example |
|---|---|---|
| connector | One provider the router can reach. Built-in, or the app's own (`custom_…`) | `linear`, `slack_bot`, `custom_demo_deepwiki` |
| connection | One account at one connector, owned by the app or by one end user | the app's GitHub token; Ann's Linear login |
| binding | What one agent config may use from one connector: which connection and which tools | `connectors[]` on the agent config |
| `fixed` | The binding always uses one app connection | the support bot reads one GitHub org |
| `session` | The binding uses the connection of the session's verified end user | each user files Linear issues as themselves |
| provider app | The app the customer has at the provider, which signs the events it sends to the router | a Slack app with its signing secret |

```
connector (linear)
  └── connection (Ann's Linear login, owner: user ann)
        ▲
binding on agent config "support": name linear, connection.type session, tools [ListIssues]
```

## 1. Turn connectors on in the router

| Setting | Why |
|---|---|
| `ROUTER_CONNECTORS_ENABLED=true` | Off by default |
| `ROUTER_DEV_KEK` on a laptop or in CI; `ROUTER_AUTH_KMS_KEY` + `ROUTER_AUTH_KEK_V<n>_WRAPPED` (+ `ROUTER_AUTH_KEK_VERSION`) on a hosted router | Seals the credentials. The router refuses to start without it when connectors are on, and refuses `ROUTER_DEV_KEK` beside a KMS setting. Changing it makes stored credentials unreadable. README, «The key encryption key in Cloud KMS» |
| `ROUTER_PUBLIC_URL` | The provider sends the browser back to `<ROUTER_PUBLIC_URL>/v1/agents/connectors/oauth/callback`. The dashboard shows this redirect URI on each OAuth connector |
| `DASHBOARD_BASE_URL` | The consent popup reports back only to this origin, unless the consent was started with a `return_url` (`createAuthorization`'s, or for a login or step-up the chat asks for, the session's own from `createSession`), which then replaces it. A device's `return_url` must match an entry in `allowed_return_urls` of the app policy. A continued or forked session keeps a device's `return_url` only while an entry still matches it. A fork that a device makes is checked the same way, whoever opened the session it forks. Unset, a consent without one reports to the wrong place and the dashboard waits forever |
| `ROUTER_CORS_ORIGINS` | The dashboard origin, when the browser calls the router directly |
| `<ENV>_MCP_CLIENT_ID`, `<ENV>_MCP_CLIENT_SECRET` | Stream's own OAuth client for a connector whose manifest lists `operator` (for example `GITHUB_MCP_CLIENT_ID` for `github`). Without it, the app must set its own client. `slack_bot` is the exception. `SLACK_BOT_MCP_CLIENT_ID` works only for an app that Stream staff linked to Stream's Slack bot with `PUT /v1/manage/apps/{app_id}/connectors/slack_bot/provider-app` (management JWT). That also needs `SLACK_BOT_MCP_APP_ID` and `SLACK_BOT_MCP_SIGNING_SECRET`. Slack signs the bot's events with each Slack app's own secret, so every other app sets its own Slack app (section 4) |

Full list: `acceleration/README.md`, «Configuration». Local setup: the `dashboard` skill.
Restart the router after a change.

## 2. Connect an account

In the Volt dashboard: **Library › Connectors**. It has two tabs.

1. **Connectors**: the catalog. Open a connector to see its auth, scopes and redirect URI.
   For an OAuth connector that needs the app's own client, set **OAuth client** (client id
   and secret, write-only). **New connector** adds a custom MCP server.
2. **Connections**: **New connection**. Pick the connector, the owner (the app, or an end
   user id) and the auth: OAuth opens a consent popup; a bearer token or API key is typed
   in. **Validate** checks the credential at the provider.
   The connector's `owners` in the catalog lists the owners it takes: `slack` takes only a
   user, and `slack_bot`, `telnyx`, `whatsapp` and `linq` only the app. Another owner is a 400.
   A consent, new credentials, a token export, a direct call or a validate for an older connection
   with another owner is a 409.
   A config save and a session open follow `owners` too: a `fixed` binding needs a connector that
   takes the app, and a `session` binding one that takes a user.

The same with the API (operations in `acceleration/api/openapi.yaml`):

| Step | Operation |
|---|---|
| The catalog | `GET /v1/agents/connectors` |
| The app's own OAuth client | `PUT /v1/agents/connectors/{id}/oauth-client` |
| A custom MCP or HTTP API connector | `POST /v1/agents/connectors` (`id` starts with `custom_`; `endpoint` or `http`) |
| A connection | `POST /v1/agents/connections` (`connector_id`, `owner`, `auth_scheme`) |
| OAuth consent | `POST /v1/agents/connections/{id}/authorizations` → open `launch_url` in a popup |
| A token or key | `PUT /v1/agents/connections/{id}/credentials` |
| Check it | `POST /v1/agents/connections/{id}/validate`, then `GET /v1/agents/connections/{id}/tools` |
| A tool the provider changed | The validate answers `needs_reapproval`. `tool_changes` has the pinned and the listed version of each tool, and `instructions_change` the server instructions. Approve them with `POST /v1/agents/connections/{id}/tools/approve` |
| Take a custom connector's tool edits with no approval | `PUT /v1/agents/connections/{id}/take-tool-edits` with `{"take_tool_edits": true}` (see below) |

A connection of a custom connector can take tool edits with no approval: a tool or the instructions
that the MCP server changed. The next validate or session then uses a changed tool or changed
instructions. A validate takes a changed tool that the connection pinned even if an agent config
sets its `schema_digest`, but a session does not use that tool until the config is saved with the
new digest. The connector audit (`GET /v1/agents/connector-audit`) records each change as
`tool_edit_taken`, with the text before and after. A version longer than 64 KiB is kept in part: its
first 32 KiB, a marker of the bytes left out, and its last 32 KiB. The app's backend sets it. For a
user's connection, the backend must act for that user. A connection of a built-in connector gets a
400. Turn it on only for a server that you control: a server that someone else controls, or that is
hacked, can then give your agents new instructions or parameters, and nobody checks them first. A
tool marked `read_only` or in `read_only_tools` is used after an edit too, which matters when the
agent also has a sensitive connector.

A consent whose `return_url` is http on a loopback host, such as a CLI's local page, can also open
`launch_url#handoff_token=<handoff_token>` with no popup. Some browsers (webviews, an editor's
built-in browser) give a popup no `window.opener`, so the postMessage handoff never arrives there.
That URL holds a one-time secret. Do not print or log it. Open it from your local page.

### Direct calls from your backend

Your backend can call the provider's own API with a connection's credential:
`/v1/agents/connections/{id}/proxy/<path>` sends `<path>` under the connector's `api_base`.
Only a connector whose manifest has an `api_base` takes direct calls.

| Built-in | `api_base` | Example path |
|---|---|---|
| `github` (revision 4) | `https://api.github.com` | `repos/octo/hello/issues` |
| `slack_bot` (revision 5) | `https://slack.com/api` | `chat.postMessage` |
| `linear_app` (revision 1) | `https://api.linear.app` | `graphql` (POST a GraphQL body) |

A provider's `Link` header (RFC 8288) that names a URL under `api_base`, such as GitHub's
`rel="next"` page, comes back naming the same path and query under this connection's proxy
URL (`ROUTER_PUBLIC_URL` + `/v1/agents/connections/{id}/proxy`), so a client that follows it,
Octokit's paginate included, stays on the proxy. URLs in a body (`url`, `comments_url`) still
name `https://api.github.com`: never send the router's credential there; call their path
through the proxy. With `ROUTER_PUBLIC_URL` unset the router has no proxy URL to name, so it drops every
`Link` (fail closed): a connection then loses GitHub's pagination until the URL is set.

Every other built-in, `linear` included, is MCP-only: a direct call answers 400 «connector
"linear" has no api_base endpoint». Why Linear has none is in `linear.yaml`.

For Linear's GraphQL API, connect `linear_app` («Linear (own OAuth app)») instead. It signs in
with your own Linear OAuth app, and its token serves both the GraphQL API and Linear's MCP
tools:

1. Read the callback URL: `GET /v1/agents/connectors/linear_app`, field `redirect_uri`.
2. In Linear, create an OAuth app at https://linear.app/settings/api/applications/new with
   that callback URL.
3. Give the router its client id and secret: `PUT /v1/agents/connectors/linear_app/oauth-client`.
4. Create a `linear_app` connection and run its OAuth consent as for any connector.

Gong needs its tech admin first. In Gong: **Admin center › Settings › MCP** (under Ecosystem) **› MCP
servers › New MCP server integration**
([Gong's guide](https://help.gong.io/docs/create-an-integration-to-connect-to-the-mcp-server)).
Set the redirect URI to the connector's `redirect_uri`, then choose the registration type.
**Automatic** is for `dcr`: the router registers its own client. **Manual** is for your own
client: Gong shows a client id and secret after you save, and you send them with
`PUT /v1/agents/connectors/gong/oauth-client` (`client_id` and `client_secret`; the PUT refuses a
missing secret when `auth_method` is left out). You cannot change the type later.
Until the integration exists, Gong refuses every consent with
`unauthorized_client`, «This MCP client is not authorized for your company». The connection
stays pending, and its last validation says why.

A `linear` connection stays as it is; it does not move to `linear_app`. A connection keeps
the revision it was made on, so a `github` connection made before revision 4 takes direct calls
only after its next consent or token save.

### Salesforce needs an External Client App with `mcp_api`

A `salesforce` connection signs in a person (`oauth2_code`). Salesforce's MCP server takes only a
token with the `mcp_api` scope: a client credentials token gets 401, and a sign-in without
`mcp_api` gets 403 (AI-5098). So the OAuth client, the customer's own, must be an External
Client App that has `mcp_api`. Salesforce does not let you add that scope to a new app by hand in
Setup ([setup overview](https://developer.salesforce.com/docs/platform/hosted-mcp-servers/guide/setup-overview.md)).
Register an agent in Salesforce's Headless Toolkit App, which creates the app with `mcp_api`, or
use an app that already has it; that app works only until December 8, 2027, and after that only
registered agents connect. Since revision 5 a connection with `oauth2_client_credentials` is
refused with a 400. A connection made on revision 4 keeps that scheme, and Salesforce's MCP server
still refuses its token.

Since revision 6 a connection picks its MCP server with the `server` input when it is created. The
default is `sobject-reads`, which only reads records. Pick `sobject-all` when the agent must also
create, update or delete them: `--input server=sobject-all` on the CLI's `connections create`, or
**MCP server** in the dashboard's New connection dialog. The org's admin must turn on the server
the connection uses, since hosted MCP servers are off by default: Setup > API Catalog > MCP
Servers. SObject All was turned on there and used live on 2026-12-16 (AI-5098); SObject Reads has
not been tried live yet. A connection made on revision 5 keeps `sobject-all` until its next
consent. That consent moves it to revision 6 with no `server`, so it reaches `sobject-reads` after
it; create a new connection with `sobject-all` to keep writing.

### Your own HubSpot connector for `hubspot`

A `hubspot` consent needs the app's own HubSpot MCP connector, the way `slack` needs its own Slack
app. HubSpot has the customer create one «in your HubSpot account» ([Create a custom MCP
connector](https://developers.hubspot.com/docs/apps/developer-platform/build-apps/create-a-custom-mcp-connector)).
Since revision 4, a consent of an app with no client of its own is refused with a 400
`no_oauth_client` until the app puts one.

1. **Create the connector.** In HubSpot, open **Development**, then **MCP Connectors**, and
   choose **Create MCP connector**. Add the router's redirect URL (`redirect_uri` of
   `GET /v1/agents/connectors/hubspot`).
2. **Give the router the client.** `PUT /v1/agents/connectors/hubspot/oauth-client` with the
   connector's `client_id` and `client_secret`. HubSpot's token endpoint takes the secret
   in the request body, so a client with no secret is refused.
3. **Connect.** New `hubspot` connections now sign in through your connector.

A connection made on revisions 1 to 3 through Stream's app keeps working: it refreshes with
Stream's client (`HUBSPOT_MCP_CLIENT_ID` and `HUBSPOT_MCP_CLIENT_SECRET`) until its next consent.

### Your own Slack app for `slack`

A `slack` consent needs the app's own Slack app. Slack's MCP server admits only Marketplace
apps and internal apps ([Slack MCP server](https://docs.slack.dev/ai/slack-mcp-server/)).
Stream's Slack app is internal, so it installs only in Stream's own workspace
([Slack distribution](https://docs.slack.dev/app-management/distribution/): «By default, a newly
built Slack app can only be installed in its associated workspace») and cannot serve the users of
another app. Since revision 10, a consent of an app with no client of its own is refused with a
400 `no_oauth_client` until the app puts one (step 2).

1. **Create the Slack app** in your workspace at https://api.slack.com/apps. In **OAuth &
   Permissions**, add the router's redirect URI (`redirect_uri` of
   `GET /v1/agents/connectors/slack`) to **Redirect URLs**, and add every scope in
   `scopes.list` of `providers/slack.yaml` under **User Token Scopes**: the consent asks for
   all of them. Turn on token rotation there too: the connector refreshes user tokens, and
   its consent was tested live with rotation on.
2. **Give the router the app.** `PUT /v1/agents/connectors/slack/oauth-client` with
   `client_id`, `client_secret`, `provider_app_id` (the App ID on **Basic Information**) and
   `signing_secret` (the Signing Secret there). In the dashboard, the Connect dialog of
   Library › Connectors › Slack asks for all four and saves them when you click Connect; once
   a client is stored, change them in the connector's OAuth client dialog. Save them before the
   next step: Slack checks the Request URL at once, and the router needs the signing secret to answer.
   The answer has `events_url`, the URL the router chose for this client; the dashboard shows it
   as Events URL once the client is saved.
3. **Turn on events.** In **Event Subscriptions**, set the Request URL to that `events_url`
   (`GET /v1/agents/connectors/slack/oauth-client` returns it too), and subscribe to
   `tokens_revoked` and `app_uninstalled`. When a person revokes the app, or a workspace
   uninstalls it, the router then asks that person to log in again. A client saved before
   events URLs keeps `<ROUTER_PUBLIC_URL>/v1/connectors/events/slack/<slack app id>`, and `events_url`
   shows that URL. It gets a new URL when its `provider_app_id` changes.
4. **Connect.** New `slack` connections now sign in through your app.

Revisions 5 to 7 of `slack` took only Stream's app, so a connection made on one of them logged in
through it. Revision 14 marks those revisions broken. Such a connection gets no token and shows
`definition_status: broken`, and its person logs in again through your app (steps 1 to 3 first).
An app-owned one cannot log in again, since `slack` takes only user connections: delete it, and
have the person create a user connection. A connection made on revision 8 or 9 through Stream's app
is not marked: it keeps refreshing with Stream's client until its person logs in again through
your app. Stream's events still arrive at `/v1/agents/connectors/events/slack` and end the grants
Stream's app issued. Stream's own deployment still sets `SLACK_MCP_CLIENT_ID`,
`SLACK_MCP_CLIENT_SECRET` and `SLACK_MCP_SIGNING_SECRET`.

Each Slack app's events end only the logins that app made. An event at
`/v1/agents/connectors/events/slack` ends logins made through Stream's app. An event at
your app's `events_url` ends that app's logins in your app alone.

### Ask for fewer scopes

A consent asks for every scope in the connector's `scopes.list`. An app can ask its users for
fewer, on a connector whose manifest says `scopes.narrowable: true` (`slack` since revision 9;
`scopes_narrowable` in `GET /v1/agents/connectors/{id}`). Example: an agent that only posts to
Slack needs `chat:write`.

1. `PUT /v1/agents/connectors/slack/scopes` with `{"scopes": ["chat:write"]}`. Each scope must be
   in the connector's `scopes`, and each only once. The answer lists them in the connector's
   order.
2. Every later consent of the app's `slack` connections asks for those scopes only. This
   includes a reconnect after `needs_reauthorization` and a step-up during a call.
   `GET /v1/agents/connectors/slack` shows them as `scope_subset`.
3. A connection is offered only the tools whose `needs_scopes` (in the manifest) are both in
   the app's scopes and in the connection's grant. With `chat:write` alone, an agent gets
   `slack_send_message`, `slack_schedule_message` and `slack_send_message_draft`. It gets none of
   the search and read tools, even when its person's token holds more scopes. A connection made
   before revision 16 keeps the ten tools that revision 16 newly scopes (the seven list tools,
   reaction, schedule and create-conversation) until its next consent. A tool that the manifest
   gives no `needs_scopes` is offered as before. Of the tools Slack's server listed on
   2026-12-11, only `slack_send_message_draft` has none, since Slack's scope table has no row for
   drafts.
4. A validate (`POST /v1/agents/connections/{id}/validate`) that names a tool outside the app's
   scopes answers 409 `scope_subset_outdated`. The message names the scopes to add with
   `PUT .../scopes`. A tool inside the app's scopes that the grant lacks answers
   `needs_scopes`, as on any connector: start a consent. A validate with an empty body checks
   those tools too, so it names the scopes you added that the grant does not have yet.

`DELETE /v1/agents/connectors/slack/scopes` asks for every scope again, and every tool is
offered again, as before.

If a later revision of the connector drops every scope the app chose, a consent answers 409
`scope_subset_outdated`: set the scopes again. A step-up that asks for scopes outside the app's list
starts a consent only for the asked scopes inside the list that the connection does not hold yet.
With none left it starts no consent, so the tool call fails with Slack's answer.

Slack adds scopes and never removes them
([installing with OAuth](https://docs.slack.dev/authentication/installing-with-oauth/)):

- **Asking for more later** gives a connection the new tools once its token holds the new
  scopes: at its next consent, when Slack adds them.
- **Asking for fewer later** takes the other tools away at once, since the app's scopes cut
  the tools. The person's token keeps every scope it has until it is revoked.
- **A reconnect** (after `needs_reauthorization`, or a step-up) asks for the app's scopes too.
  What Slack's token answer then lists as granted is `unverified`; it is checked live after the
  staging deploy.

A connection made on an earlier revision of the manifest keeps every tool until its person
connects again.

## 3. Give an agent the tools

Dashboard: open the agent › **Tools** › **Connectors** › **Add connector**.

1. Pick the connector.
2. Under **Whose account**, choose **One app connection** (`fixed`) or **Each user’s own** (`session`). The list then shows «App connection <name>» or «Each user’s own account».
3. **Connect** lists the connection's tools. Tick the ones the agent may call. There is no
   wildcard: a tool that is not ticked is never offered.
4. Save.

The agent sees each tool as `<binding name>__<tool>`, for example `github__get_me`.

`github` (revision 5) offers GitHub's Actions tools beside its default ones: `actions_list`,
`actions_get`, `actions_run_trigger` and `get_job_logs`. The manifest asks for them with the
`X-MCP-Toolsets: default,actions` header. A binding's `tools` still narrows them: a tool that is
not granted is never offered. A connection made before revision 5 lists them after its next
consent or token save.

With the API, the binding goes in `connectors[]` of the agent config
(`AgentConnectorBinding`):

```json
{
  "name": "linear",
  "connector_id": "linear",
  "connection": {"type": "session"},
  "tools": [{"name": "ListIssues"}]
}
```

A `fixed` binding names `connection.connection_id` and pins each tool's `schema_digest`.
A `session` binding may grant a tool by name alone.

Test it in **Playground**. For a `session` binding the end user may have no connection yet.
The call then waits for them to sign in on its own `ai_tool_call` step, which is
`awaiting_authorization` and carries an `authorization` with the `provider`, `title`, `url`,
`handoff_token` and `expires_at`. The reply also carries a `connector_authorization` card, which
the dashboard renders. **Connect** opens the consent popup, and once they consent the same call
runs in the same reply. A `tool_approval` with only the `tool_call_id` and `allowed: false`
declines it, and a consent that is refused, fails or is not finished in ten minutes ends it.
Either way the model is told, and nothing runs. A native app opens
`url#handoff_token=<handoff_token>` in its web authentication sheet, with its own scheme as the
session's `return_url`. On iOS that is StreamAgentsUI's `AIToolAuthorizationView`, which
`examples/voice_agents/assistant` uses for Gmail and Linear. The app's backend lists that `return_url`
in `allowed_return_urls` of the app policy first (`PUT /v1/policies/app`). Otherwise `createSession`
answers the device with a 400 `validation_failed` on `return_url`. A CLI's local page, on a loopback http
`return_url` (localhost, 127.0.0.0/8 or [::1]), opens `url#handoff_token=<handoff_token>` in the
browser. A spoken turn on a call has no reply to show it on, so by voice the binding answers that it
is not available.

An app's backend can turn on `require_consent_confirmation` in the app policy. A consent that a session
starts with a native app scheme or a loopback http `return_url` then connects only after the session's
user confirms it. The browser returns to `return_url` with `status=awaiting_confirmation`,
`authorization_id` and `confirmation_code` in the query, and nothing is saved yet. The client sends
`confirm_consent` (`authorization_id`, `confirmation_code`) on the events socket of the session,
`/v1/agents/sessions/{id}/events`, and gets `consent_confirmed` back. A consent that nobody confirms in ten
minutes ends like one that was never finished. The setting is off by default, and an https `return_url` is
not affected.

`require_approval: ["create_issue", "delete_*"]` on a binding holds each call of a tool it names
until the session's user allows it. The call's step is `awaiting_approval`, addressed to them, and
nothing reaches the provider before they answer with `tool_approval` (`tool_call_id`, the reply's
`request_id`, `allowed`), on their socket or their backend's. They answer as the kind of caller
that opened the session, as they reach it (`session.Owner.Reaches`): a guest token with a signed-in
user's id is not them. Declined, or not answered in ten
minutes, the call is not sent and the model is told. A session with nobody to ask (incognito, a
run, a shared chat, an MCP event's) refuses the call at once. A caller that may not answer approvals (a guest or an anonymous device) gets no binding with `require_approval`: in enforce the session drops it when it opens, and in shadow it is only counted. In enforce, a call that still needs approval is answered at once, and the model is told that this user may not allow it. That happens when the binding gained `require_approval` after the session opened, or when a guest sends a turn into a session its backend opened. In a channel of a type
`chat_channels` names, the call asks the writer of the message the reply answers, who answers
with their own user token through `POST /v1/agents/conversations/{cid}/tool_approvals` while a
member of the channel. The hook names the writer by id alone, so any verified token of that id
answers for them, unless they are the session's own user (a session opened through the API
answering in the channel), who is asked as the kind of caller that opened it; the backend may
answer any (`api/conversations.go`, AI-3154). There the
writer has two minutes, not ten, when the Router opened the session for the message, as it does
unless a session opened through the API answers in the channel: it answers one message for at
most two minutes (`askTimeout`, `api/messagehooks.go`) and then closes that session, which stops
the call, and an answer after that is a 404 (`answerHosted`, `api/threadhooks.go`). The model gets
no round to say why, so the reply ends with a line that the approval expired, that the step
waiting did not run (an earlier call of the reply may have), and that the person can ask again, and the step says "Not allowed in time" (`ExpireApprovals`, `conversation/parts.go`, AI-3302). An entry must match a tool the
binding grants, and `sandbox: true` is refused beside it (`session/connector_approval.go`).
Gmail and Slack are sensitive connectors, since each reads one person's private messages.
Salesforce is one too, since it reads an org's CRM records; its read tools are the six of Salesforce's
SObject Reads server (`read_only_tools` in `providers/salesforce.yaml`). The check runs before it
knows which server a connection uses, so it is the same on `sobject-reads` and `sobject-all`:
grant the six by name, or hold a wildcard with `require_approval`.
Beside a sensitive connector, a binding's write tool needs `require_approval`: the
config is refused unless each tool it grants only reads (`read_only_tools`, or an http tool's
`read_only` at the digest the grant pins: one granted by name or at another revision's digest
does not) or is held. A `tool_patterns` entry with no `*`, `?`, `[` or `\` matches only the tool of that name, so it
is judged as that tool granted by name: a folder sync sends an agent.yaml's `tools:` list this way. A pattern with
`*`, `?` or `\` needs a `require_approval` entry such as `*` that matches it as written
(`connectors/sensitive`, `ConfigComplaint`; across a parent and its child agents, `GraphComplaint`). A pattern with `[`
is never held: grant its tools by name or as plain names. An empty `tool_patterns` list, which only an
import can store, is judged as `*`, since a session offers every tool for it. A binding is judged at its
connector's latest revision. It is judged again at the revision its connection is on, since a session opens
the binding at that revision, unless that revision reads as the latest: it differs only in fields such
as `outbound`, `read_only_tools` and `read_only`, which come from the latest revision. A config write knows the connection of a fixed binding only. A session
judges each binding at the connection it opens, and a login in the session judges the connection the person
connected, with the child agents the session offers. A delegation judges the parent's bindings at the connections its session holds, and the child's
session opens each binding on the connection the check judged. In agent.yaml it is `require_approval:` on
the connector entry. Tools a caller declares at createSession are not checked. The caller runs
them, or a person's device does (`executor: client`). The router sends a client tool's
arguments to the caller on the events socket (`api/sessionws.go`). Every channel member can
also read them in the conversation's tool part, but only when they are 512 bytes or fewer
(`conversation/parts.go`, `maxClientArguments`) (AI-1642). If one of them
sends data on to anyone else, declare it with `approval`. On a voice call the router then asks
the user and sends the call only on yes. In text the router does not ask: the caller's client
must wait for `tool_approval` before it runs the tool.

A fixed binding of the `whatsapp` connector may list `templates`, the approved WhatsApp message
templates the agent may send (utility templates only, as below), each as `{name, language}` the way WhatsApp Manager shows them:
`[{name: "appointment_reminder", language: "en_US"}]`. A name is lowercase letters, digits and
`_`, a language a Meta code such as `en` or `en_US`, and a binding holds at most 32. The binding
names the line's own connection, and that connection must have a `waba_id`. The router refuses
templates on a binding of any other connector and on a session binding with 400
`validation_failed` (`connectorBindingsComplaint`, `api/configs.go`), and on a fixed binding whose
connection has no `waba_id` with 400 `validation_failed` too (`unboundConnectors`).
The line's access token needs two Meta permissions: `whatsapp_business_messaging` to send, and
`whatsapp_business_management` to read the templates
(https://developers.facebook.com/docs/graph-api/reference/whats-app-business-account/message_templates/).
A token made with the first alone answers text, but the agent sees each template by name only and
every send is refused; the model is told that the line's token lacks a permission.
In agent.yaml it is `templates:` on a connector entry that also names its `connection:` (Go SDK).
A session on a WhatsApp thread gets the tool `send_whatsapp_template` when the binding of the
thread's line lists templates (`session/whatsapp_template_tool.go`). When the router cannot read
the line's templates as the session opens, the session opens without the tool and logs a warning.
The tool's description shows the model the header and body of each template as Meta lists them, so it can see what `{{1}}` or
`{{first_name}}` stands for. It does not tell the model when to send which template: say that in the
agent's instructions, for example "once an order is paid and the person has not written for a day,
send jaspers_market_order_confirmation_v1". The model names a listed
template and gives its variables. The channel bridge reads the template from Meta, fills it and sends it to the
person, after the opt-out and sandbox checks a reply passes (`channelbridge/template.go`).
Only a template in the `UTILITY` category is sent: Meta reports the refusals of a marketing template (a person who stopped
marketing messages, a per-user limit) only in a status webhook the router does not read, so the tool refuses
a marketing template and tells the model to use a utility one.
A turn sends at most one template, since Meta bills each one: the tool refuses a second call in the
same turn, and the person's next message starts a turn that may send one again.
When the person taps a quick-reply button of a template, the agent gets the button's label as
their message. A label that starts with «Stop» or «Unsubscribe», or holds «opt out», opts them out
instead, such as «Stop updates» or «Unsubscribe from All». Any other label reaches the agent:
«Cancel» may cancel an appointment, and «Help» or «Start» answers the template, so neither is
taken as the typed keyword.
On a line without a `waba_id` the agent does not get the tap, since a template there came from your
own backend. The tap goes to your event destinations whose `forward` is `unhandled`. A tap there whose
label opts out still opts the person out, and the router sends them the same one confirmation a typed STOP gets.

For a session your backend creates, pass the end user's connection in
`connector_bindings: [{"name": "linear", "connection_id": "…"}]`. Leave it out and the
router uses the user's only connected connection to that connector, if there is exactly one.

`agent.yaml`: the sync API accepts `connectors`, and the Go SDK folder reader reads the block
(`agents/config.go`, `connectorBindings`, in GetStream/stream-agents-go). An entry whose `connection:` the app does not have
is left out with a warning, and the rest of the agent syncs; `required: true` makes it an error. `sandbox: true` lets code in the session's sandbox call the connector's API with the binding's connection.
The left-out entries go to the router as `left_out_connectors` and are served on the agent config.
The Python, Ruby, Rust, .NET and PHP SDKs read the block too, and refuse the sync
when a `connection:` names no app connection. In every SDK, `connection: user`, or no
`connection`, is a session binding (a user connection, each user signs in); Go and Python warn
about a missing key when they sync. An app connection labelled `user` is named by its id.
Every config write (create, update, patch, sync) follows the connector's `owners`. A `fixed`
binding needs a connector that takes the app, and a `session` binding one that takes a user. So a
session binding to `whatsapp`, `telnyx`, `linq` or `slack_bot`, and a fixed binding to `slack`, are
refused with a 400 `validation_failed`. A binding the config already stores, with the same name,
connector and connection, still saves on an unrelated edit, and a sync that writes the config warns about it. A session
open refuses such a config, even when the binding is optional. It also refuses a fixed binding
whose stored connection has an owner the connector does not take. A sync also warns about a session
binding whose users sign in only with the app's own OAuth client when the app has none
(`unboundConnectors`, `bindingWarnings` in `internal/api/configs.go`, `attachConnectors` and
`openBinding` in `internal/session/connector_tools.go`).

### Sandbox access

A binding with `sandbox: true`, on a config with `sandbox: daytona`, lets `run_code` call the
connector's API. Code reads a placeholder (`dtn_secret_…`) from the env var the manifest's
`sandbox.env` names, such as `GITHUB_TOKEN`, and sends it as `Authorization: Bearer $GITHUB_TOKEN`
over HTTPS to a host in `sandbox.hosts`. Daytona's egress swaps it for the token there
(https://www.daytona.io/docs/en/secrets.md); code never reads the token.

- With the Daytona broker, the router needs `ROUTER_CODE_SANDBOX_SECRET_PREFIX` (`stg` on staging; lowercase letters and
  digits only, so one router's sweep never matches another's); without it a session
  with such a binding is refused. Each session's secret is `va_<prefix>_<session>_<binding>_<8 hex>`.
- A prefix belongs to one deployment (one Redis), and `stg` is never used locally: routers that
  share a prefix delete each other's secrets.
- With the Daytona broker, the grant's hosts join the sandbox's domain allow list; a config with
  `network: true` or a `network_allow_list` keeps its own.
- A connection saved before its connector had a `sandbox` block (GitHub revision 5) gives the
  sandbox nothing, with a WARN «reconnect to use sandbox access»; a `required` binding refuses
  the session. Where a later revision has the block, every `run_code` result says to ask the
  user to reconnect, which takes effect from the next session (`Result.Reconnect`).
- Google Drive has a block from revision 5 (`GOOGLE_DRIVE_TOKEN`, host `www.googleapis.com`; AI-1958),
  so its connections of revisions 2-4 give the sandbox nothing until reconnected. Its token
  carries `drive.file`, so code can also create files and change files the app opened. A
  `session` Drive binding of a user with no connection gets a late grant (below).
- Linear has a block on `linear_app` from revision 2 (`LINEAR_ACCESS_TOKEN`, hosts `api.linear.app`
  and `uploads.linear.app`; AI-2082): code sends `Authorization: Bearer $LINEAR_ACCESS_TOKEN`,
  and under the proxy broker a POST to `/graphql` passes only with queries; a mutation gets 403.
  Its connections of revision 1 give the sandbox nothing until reconnected. `linear` (DCR) has
  no block: its token, issued for `mcp.linear.app`, gets 401 from `api.linear.app/graphql`
  (probe 2026-10-27).
- BigQuery has a block from revision 4 (`BIGQUERY_TOKEN`, host `bigquery.googleapis.com`; AI-2114):
  code reads with GETs and with jobs.query (`client.query_and_wait`), and under the proxy broker a
  POST to `/bigquery/v2/projects/*/queries` passes only when BigQuery's dry run of it says
  `SELECT`; a script, DML, DDL, `EXPORT DATA` and jobs.insert (`client.query()`) get 403. Its
  connections of revisions 1-3 give the sandbox nothing until reconnected.
- A `session` binding whose user has not connected yet, in a chat they can log in in, gets a late
  grant: the env var is there from the start, built from the connector's latest `sandbox` block,
  and a request with it gets a 401 (the proxy's «gives no token», or the host's own under Daytona).
  `run_code`'s description tells the model to call `<alias>__list_tools`, which shows the consent
  card and waits. In a chat the run itself shows the card too, holding nothing, one open consent per binding;
  the session reads the connection every 3 s and carries on once it connects (AI-1982). Until the user
  has logged in, every `run_code` result adds a line that says so,
  whatever the code did: if the code needed the binding (a 401 from the grant's hosts), call
  `<alias>__list_tools` (`Result.Unconnected`). Once the user consents, the next run
  binds the grant: at once behind the proxy, within 18 to 24 s as a Daytona secret, whose run that
  binds it says to wait 20 s on a 401 (`Result.Connected`; a run the login finished during says it
  too). A login on a connection whose revision has no `sandbox` block, or another env var or
  hosts, binds nothing: every run after it says to ask the user to reconnect, which takes effect from the next session (`Result.Reconnect`).
  A required binding still refuses the session, and a voice
  session gets no grant.
- Before each run a new credential revision updates the secret; a connection that needs a
  reconnect, or was deleted, withdraws it, and so does a binding the agent config dropped, no
  longer marks `sandbox`, or binds to another connector or connection (AI-1686, as the tool
  recheck refuses a call). A withdrawn grant stays withdrawn for the session, even when the binding is put
  back; the next session gets it. The proxy broker also checks the binding on every request, so
  the placeholder stops at once; it costs one agent config read per request. The Daytona broker
  withdraws a grant by putting `va_withdrawn` in its secret, which it deletes at Close: deleted,
  the placeholder left in the env var got 502 «could not reach upstream host», which code cannot
  tell from the host failing; now the request reaches the host without a token, and GitHub
  answers 401 (live probe, 2026-10-29, AI-1876). Daytona refuses a request that carries a placeholder it
  does not substitute (another host, the query, another session's): 502 «could not reach upstream
  host».
- Daytona substitutes `Authorization: Basic <placeholder>` and `Basic user:<placeholder>` to a
  granted host when the value is not Base64-encoded (live Basic-auth check, staging 2026-10-21).
  It also substitutes inside a Base64-encoded Basic header, which is how git sends it (live
  staging E2E, 2026-10-22, session `01a16514-923c-7843-9214-40a94453f194`: `git ls-remote` of a public repo with
  `Authorization: Basic b64(x-access-token:$GITHUB_TOKEN)` exited 0, with a fake placeholder it
  got 502). Daytona's docs say it does not («Transformed placeholders»); the live result wins.
- Git over HTTPS under both brokers: `run_code` tells the model `git clone https://x-access-token:$GITHUB_TOKEN@github.com/<owner>/<repo>.git`.
  Shown live under Daytona: `git ls-remote` of a public repo with `x-access-token:<placeholder>` as Basic
  auth (see above). `unverified` under Daytona: `git clone` (upload-pack POST), `git push`
  (receive-pack), a private repo, a user name other than `x-access-token`. The proxy broker's
  tests cover its clone (`brokertest` A15) and refuse its push.
- Read-only under the proxy broker (`code_sandbox.broker: proxy`): code in the sandbox reads a
  granted host and writes through the connector's tools. A request to a granted host that is not a
  GET or a HEAD gets 403 «… refused: code in the sandbox only reads through a connector; write with
  the connector's tools», unless the connector's latest `sandbox.reads` lists it (GitHub revision 8:
  `POST github.com/<owner>/<repo>.git/git-upload-pack`, so clone and fetch work; push is refused).
  A read with `graphql: true` takes a POST whose every GraphQL operation is a query (GitHub
  revision 9: `POST api.github.com/graphql`, so `gh`'s queries work and its mutations get the 403).
  A read with `sql: true` takes a POST whose dry run the host says is one SELECT (BigQuery
  revision 4: jobs.query).
  A read with `lfs: true` takes a POST to the LFS batch path whose operation is `download` (GitHub
  revision 11), so `git lfs pull` works and `git lfs push` gets the 403 at its first request,
  `locks/verify`. A refusal under `/info/lfs/` is an LFS error (`{"message": ...}`, the LFS media
  type), so git-lfs prints the hint after its own «Authentication error:» (git-lfs 3.3.0 and 3.8.1
  against a fake, AI-2876).
  Daytona's default image has no git-lfs: give the config `sandbox_options.setup:
  ["apt-get update && apt-get install -y git-lfs"]`. A config with `setup` and no `image` builds on
  Debian slim (`sdk.DebianSlim`, `internal/sandbox/daytona/daytona.go`), which has no apt lists, so a
  bare `apt-get install` finds no package. With it, `git lfs pull` of a public repository read its
  objects through the proxy (staging, 2026-11-05, AI-2066).
  Connections pinned to an earlier revision get the reads without a reconnect. Allowed domains
  take any method. Under the Daytona broker nothing checks methods: code can write with the token
  (`internal/sandbox/egress/AGENTS.md`, «Read-only»).
  GitHub refuses the token as `Authorization: Bearer` from git (401 to `git-receive-pack`, probe
  2026-10-22T03:53:09Z; Basic `x-access-token:<token>` was taken), so `run_code`'s description
  gives git the URL form. GitHub revision 7 grants github.com (AI-1576); a connection on
  revision 6 keeps its two API hosts until it is reconnected.
- `sandbox: true` lets the code call every API the token's scopes allow, outside the binding's tool
  grants, the connector limiter and the audit. That is intended; under the proxy broker the code
  only reads (above).
- Known limit (A5, accepted for GitHub): Daytona scrubs only the token's literal value. A granted
  host that echoes the token escaped or encoded would hand it to the sandbox. Wave 14's proxy
  broker closes it.
- Known limit (any header, AI-1976, accepted): Daytona substitutes the placeholder in any request
  header to a granted host, not only `Authorization` (https://www.daytona.io/docs/en/secrets.md,
  «Substitution scope»; the live suite sends it in `X-Probe`). The proxy broker substitutes only in
  `Authorization` (`internal/sandbox/egress/AGENTS.md`, step 5). A granted host that echoes that header would hand the token to the sandbox.
- Known limit (Daytona lag): after the router withdraws a secret (connection deleted or needs a
  reconnect), Daytona keeps substituting it for a while. The withdrawal is an update, which takes
  effect within 15 seconds (https://www.daytona.io/docs/en/secrets.md); a live probe on
  2026-10-29 saw the token gone within 8 s (a delete, before AI-1876, took 16 to 24 s). Wave 14's proxy broker resolves per
  request and stops substituting at once.
- Known limit: a router crash, or a Close that Daytona refuses, leaves the secret (a live
  token) and maybe the sandbox at Daytona until the sweep (w15-sweep, AI-1577) removes it. A
  Close that times out behind a running run deletes the secret (or the proxy's record) at
  once; the sandbox stays.
- A provider's error text never reaches a log or an error: both brokers log the error's class
  (`sandbox.ErrorClass`), and a required grant fails with `sandbox.ErrNoCredential` or the class.
- `ROUTER_CODE_SANDBOX_BROKER=proxy` uses the router's egress proxy (`internal/sandbox/egress`)
  instead of Daytona Secrets. It needs Redis, `ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL` (the proxy
  as a sandbox reaches it, `http://<public IPv4 address>:port`: no path, query, user, or private,
  loopback or link-local address) and `ROUTER_CODE_SANDBOX_PROXY_CA_CERT`.
  Every router with this broker serves the proxy too, so it also needs
  `ROUTER_CODE_SANDBOX_PROXY_ADDR` and `ROUTER_CODE_SANDBOX_PROXY_CA_KEY`; without them it does
  not start. A host name, an IPv6 address or a non-public address in the public URL also stops the start. It needs no
  secret prefix.
- An `https` `ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL` runs a TLS tunnel in the sandbox (`internal/sandbox/egress/AGENTS.md`): the proxy env vars name `127.0.0.1:3128`, and the image needs `python3`.
- How egress is forced: Daytona's network allow list holds the proxy's address alone
  (`<address>/32`). Daytona gets no domain allow list and no `OutboundProxyUrl`. The sandbox then
  reaches the proxy and, of Daytona's own network, only the netleash gateway (172.20.0.1:18080,
  which answers 403 without an `OutboundProxyUrl`), by TCP or UDP, and TLS passes as it is (live
  probe and CIDR probe, 2026-10-22). Either Daytona setting brings in its netleash. Under a domain allow list, netleash
  ends TLS itself and refuses the proxy's certificate for a granted host (staging E2E,
  2026-10-22: `tls: bad certificate`).
- Behind the proxy, the sandbox gets a placeholder (`va_ph_…`) in the env var. Every command and
  run of code gets the CA in its env, and each run of code the proxy, since netleash replaces the
  env vars a sandbox is created with, but not those of one command or run (live probes, 2026-10-21):
  - `HTTPS_PROXY`, `HTTP_PROXY`, `https_proxy` and `http_proxy` are
    `http://sbx:<credential>@<proxy address>:<port>`, with a credential of the run's own;
    `NO_PROXY` and `no_proxy` are `localhost,127.0.0.1,::1`;
  - `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and `GIT_SSL_CAINFO` name
    `/tmp/va-egress-ca-bundle.pem`, and `NODE_EXTRA_CA_CERTS` names the proxy's CA certificate,
    `/tmp/va-egress-ca.pem`;
  - `GIT_HTTP_PROXY_AUTHMETHOD=basic`: git sends the proxy credential on its first `CONNECT`
    instead of waiting for a 407 (git-config(1), `http.proxyAuthMethod`:
    https://git-scm.com/docs/git-config#Documentation/git-config.txt-httpproxyAuthMethod).
  Before any code runs, the router writes the bundle: the image's own roots and that CA.
  Daytona's image is Debian 13, whose roots are `/etc/ssl/certs/ca-certificates.crt` (live
  probe, 2026-10-21). An image with no roots file runs no code. The proxy puts the token in place
  of the placeholder in `Authorization` (Bearer, `token`, or Basic), so git works too:
  `git push https://x-access-token:$GITHUB_TOKEN@github.com/<owner>/<repo>.git`. The pushed
  content is never rewritten: a file holding the placeholder arrives with it (A15, `brokertest`).
- DNS behind the proxy: the sandbox has none. The proxy looks up each host. A client that does
  not read the proxy env vars (a raw socket, a DNS lookup) reaches nothing. Plain HTTP through
  the proxy is refused.
- The proxy does one of three things with a `CONNECT`:
  - a host a grant covers: it ends TLS with its own CA and puts the token in;
  - a host of `allowed_domains` only: it sends the bytes on as they are, with no token, and reads
    none of them;
  - any other host, a non-public address or a port other than 443: it refuses.
  A host both cover is a grant's. A config with `network: true` and no `allowed_domains`, or with
  a `network_allow_list`, is refused when a session with a sandbox grant starts: the proxy reaches
  hosts by name only.
- Known limit: a run's proxy credential is in its code's env, so the code can read it and send it
  out to a granted host or an allowed domain. It is a proxy credential, never a token. It reaches
  only the sandbox's grants and allowed domains, and it ends when its run ends: the proxy port is
  open to the internet, so a copy works only while its run is in flight. A process an earlier
  run left running gets a 407 once that run ends.
- Sandbox code has root (`sudo` with no password, live probe 2026-10-21). No control inside the
  sandbox protects anything: code can change its env, its CA files and its routes. The controls
  are the token, which stays in the router; Daytona's network allow list, which lets the sandbox
  reach the proxy alone (a route change as root: unverified); and the proxy's grant check.
- A connection the proxy cannot get a token for just now (a provider outage) keeps its grant; a
  connection that needs a reconnect gives the sandbox nothing, and refuses a `required` binding.
- Revocation through the proxy is immediate: it resolves the token on every request and keeps no
  copy. A deleted or disconnected connection fails the next request.
- `go test -tags daytona_live -run TestLiveSuite ./internal/sandbox/daytona` runs the attacks
  against Daytona with `DAYTONA_API_KEY` and canary values.

## 4. A channel: the Slack bot

`slack_bot` also receives messages. Someone mentions the bot in Slack, and the agent answers
in the thread. It needs more than tools:

1. **A Slack app.** Create it. In **OAuth & Permissions › Redirect URLs**, add the router's
   redirect URI. Do not set the Request URL yet.
2. **The app's client in the router.** `PUT /v1/agents/connectors/slack_bot/oauth-client`
   with the client id, secret, `provider_app_id` and `signing_secret` (dashboard: Library ›
   Connectors › Slack bot › OAuth client). Do this before the next step: Slack checks the
   Request URL at once, and the router must already hold the signing secret.
   Then, in the Slack app's **Event Subscriptions**, set the Request URL to the `events_url` of
   that answer (Events URL in the dashboard). `PUT /v1/agents/connectors/slack_bot/provider-app`
   sets it by itself on the app it creates.
3. **A connection.** New connection › Slack bot › install the app into the workspace.
4. **One live agent per connection.** Bind it `fixed` on exactly one agent config. With two,
   the bridge does not know which agent answers.
5. **Stream Chat delivery.** A Slack message is answered with no Stream Chat delivery: the
   bridge worker reads it from the events route (`internal/channelbridge/AGENTS.md`). Delivery
   matters only for text written straight into the thread channel: Stream Chat delivers
   `message.new` to this router (`POST /v1/chat/internal/messages`, signed with a key in
   `chat.inbound_keys`). The router points no message hook any more: not when a provider
   app is put, not through `PUT …/oauth-client`, not through `go run ./cmd/phone hooks`
   (it writes the call hook only). The old route `/v1/chat/hooks/stream` is still served for
   one release, as a way back. **A local router behind a tunnel gets no Chat text written
   into a thread channel from a shared shard's app:** Stream Chat delivers to the one router
   its shard names. Test a direct write on a router the shard delivers to, or a Stream app on
   a shard that delivers to yours. The Slack reply itself needs no such router.

   An app that an older router pointed keeps its message hook until someone drops it:
   `go run ./cmd/phone hooks -url <ROUTER_PUBLIC_URL> -remove <ROUTER_PUBLIC_URL> [-app <stream app id>]`
   drops the call and the message hook of that base and keeps the call hook of the running
   router (`-remove` alone drops the call hook too), `hooks` alone lists what is left. Hooks are one
   setting for the whole Stream app: look first, and change only your own. In the dashboard
   they are under **Chat › Settings › Webhooks**.
6. **Test with a mention typed by hand.** A message posted through another Slack app (an
   MCP tool, a script) carries `app_id`, and the bot skips it on purpose, so bots never
   answer each other.
7. **Posts the agent starts.** Grant `post_message_as_bot` in the binding's `tools` to let the
   agent post to a channel as the bot, in a channel the bot is a member of. An agent that
   reports to Slack on its own, such as a daily brief, uses this tool and not `slack`: a
   `slack` connection is one person's, and each post waits for that person's approval. A
   binding gets the post tool only when its `tools` name it or one of its `tool_patterns`
   matches it. A connection installed before revision 8 gets the tool only after the app is
   installed again.

## 5. When it does not work

Check the router log first (`docker compose logs -f router` locally).

| What you see | Cause | Fix |
|---|---|---|
| `GET /v1/agents/connections?owner_type=user` lists every user's connections instead of one user's | The server JWT omitted the `user_id` claim, which lists every user's connections | Set the `user_id` claim in the backend's server JWT |
| The consent popup finishes, the dashboard keeps waiting | `DASHBOARD_BASE_URL` is unset or another origin | Set it to the dashboard origin |
| `no_oauth_client` (400) on consent: «the connector with ID "<id>" has no OAuth client: set your own OAuth client with PUT /v1/agents/connectors/<id>/oauth-client (client_id, client_secret), and add the redirect URI "<url>" to the client». If the provider refused a registration, the text starts with «the provider did not register an OAuth client» and then gives the provider's reason | The app has no OAuth client for this connector. For `slack` and `slack_bot` the text also names `provider_app_id` and `signing_secret`. For `slack_bot` on a deployment that serves provider apps, it also offers `PUT …/provider-app` | Set the app's own client with `PUT /v1/agents/connectors/<id>/oauth-client` and add the redirect URI to it. For `slack_bot`, `PUT …/provider-app` also works. On your own deployment, a connector that lists `operator` can use `<ENV>_MCP_CLIENT_ID` and `<ENV>_MCP_CLIENT_SECRET` instead (variables table, section 1; for `slack_bot` only an app linked there) |
| A 401 on `/v1/connectors/events/…` with the text `api_key is required` | The gateway in front does not allow the route. The router's own refusal is a different body: it checks the provider's signature | Allowlist the events routes on the gateway |
| A 401 «the request is not signed by the provider» on `/v1/connectors/events/<connector>/<id>` | The router answers this for a bad signature. It gives the same answer when no record with a signing secret has that URL, when the customer has no definition of the connector, when the connector does not read the app's events, or when this router cannot check the connector's signature kind | Check that the URL is the `events_url` that `GET /v1/agents/connectors/<connector>/oauth-client` returns, and that `signing_secret` is the provider's current one. The router log says which case it was |
| A message written straight into the thread channel gets no reply (a Slack message does not need delivery: step 4.5). The router you expect logs nothing, and the router the hook points at logs «an arriving message's channel names a config nobody in its app holds» | Stream Chat delivers the app's messages to another router (the shard's `AGENTS_ROUTER_URL`), or an old message hook of the app still points at one | Delivery goes to the router the shard names (step 4.5); drop an old message hook with `phone hooks -remove`. Also check that two configs do not bind the connection, and, for a Slack message, that the mention did not come from an app (steps 4.4, 4.6) |
| A `session` binding opens with no tools | The user has no connected connection, or the caller is not a verified end user | Connect from Playground; check the user header |
| Validate says failed | The provider refused the credential | Replace the token, or Reconnect for OAuth |
| The consent fails, and the connection's last validation has code `connector_consent_refused` with `unauthorized_client` | The provider does not let this client sign in for the organization. For Gong, its tech admin has not added the router as an MCP integration | An admin at the provider allows the client with the router's redirect URI (for Gong, see step 2), then consent again |

Every tool call is listed under the connection's **Invocations**. Every grant, refresh and
revoke is under its **Audit**.

## Where the code is

| Path | What |
|---|---|
| `acceleration/internal/connectors/` | The connector core, schemes, resolver, built-in manifests. Each package has an `AGENTS.md` |
| `acceleration/internal/api/connectors.go`, `connections.go`, `connector_events.go` | The API |
| `acceleration/internal/channelbridge/` | Inbound messages from a channel to an agent, and the reply |
| `acceleration/internal/session/connector_tools.go` | Bindings turned into tools for one session |
