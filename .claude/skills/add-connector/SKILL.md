---
name: add-connector
description: How to add a connector - a custom MCP server for one app (no code), or a new built-in in the router's catalog (a manifest YAML with tool_sources, a consent test and a PR). Read before you add a provider, change a built-in manifest, or bump its revision.
---

# Add a connector

First decide which kind you need. Connecting an existing connector to an agent is in the
`connectors` skill.

| You want | Kind | Code change |
|---|---|---|
| One app uses its own MCP server | custom connector | none: the API or the dashboard |
| Every app can pick the provider from the catalog | built-in | a manifest in `acceleration/internal/connectors/providers/` |

## A custom connector

Dashboard: **Library › Connectors › New connector**. API: `POST /v1/agents/connectors`
(`CustomConnectorRequest`: `id`, `name`, `endpoint` or `http`, `schemes`, optional `scopes`,
`client`, `category`, `description`, `sync_hash`, `check_changes`, and the protections below).

- The id starts with `custom_`, for example `custom_crm`. Built-ins never use that prefix.
- `endpoint` is the MCP server's https URL.
- `http` is an HTTP API in place of an MCP server: `base_url` and `tools`, each tool with
  `name`, `description`, `method`, `path`, `parameters` and `read_only` (only on a GET or a
  HEAD). Send `endpoint` or `http`, not both. `base_url` must be a public https URL, and it is
  never shown again. `oauth2_code` is not available for one.
- `sync_hash` is the fingerprint of the file the CLI synced the connector from. The connector
  returns it until a create without one, from the dashboard or the API, clears it.
- `check_changes: true` refuses the create (409 `unsynced_changes`) when the newest revision has no
  `sync_hash` and says something else: a sync would write over a dashboard or API edit.
- `schemes` is how a connection signs in: `oauth2_code`, `bearer`, `api_key`, or `none`.
- A public server that needs no credential takes `schemes: ["none"]`. Create the connection,
  then connect it with `PUT /v1/agents/connections/{id}/credentials` and the body
  `{"expected_revision": <its revision>}`, with no `values`. The same empty write moves it to
  the connector's latest revision later, as a token saved again moves a `bearer` connection.
- A custom connector can turn on the protections a built-in manifest has. The catalog read
  returns them: `read_only` and `read_only_tools` on its tool source, the others at the top
  level.
  - `sensitive: true`: its tools read private data. A config that binds it cannot grant a tool
    that may send data out, unless that binding has `require_approval`. The check runs when a
    config is saved and when a session opens. A config saved before you turn it on is kept, but
    no session opens with it until you change it.
  - `read_only: true` says every tool of the MCP server only reads. `read_only_tools` names the
    ones that only read, for a server that also has tools that write. Send one of them, and only
    with `endpoint`. Without them, `sensitive` also refuses the connector's own tools. The router
    trusts every tool the server lists, now and later, so set them only for a server you control.
  - `owner_email: true`: a user's first consent must sign in with the email your backend gave
    for that user. The check trusts the provider to verify emails: an id_token without
    `email_verified` is accepted. `identity` lists claims of the id_token that make the account
    id, for example `["sub"]`. A reconnect to another account is then refused. Both need
    `oauth2_code` in `schemes` and `openid` in `scopes`.
  - `revoke_on_delete: true` revokes the grant at the provider's `revocation_endpoint` when the
    connection, its user, the app's OAuth client or the connector is deleted. `refresh_ttl_seconds`
    is how long a refresh token lives. Both need `oauth2_code`.
  - `rate_limit_per` says which calls pause after the provider answers 429: `app` pauses every
    connection of the app, `tenant` every connection with the same first `identity` claim, and
    `user` every connection to the same account, which `identity` names. Without `identity`, a
    consent finds no account, so `tenant` and `user` pause only the connection that got the 429.
    Calls stay paused until the `Retry-After` time passes.
  - A protection added in a later revision reaches an existing connection only once the
    connection moves to that revision, at its next consent or credentials write: until then it
    reads the revision it connected on. `sensitive`, `read_only` and `read_only_tools` are the
    exceptions: the check that a sensitive connector's data cannot be sent out reads them from
    the newest revision, when a config is saved and when a session opens.
- Then add a connection to it and bind it to an agent, as for any connector.
- Delete answers 409 while an agent config binds it. The message names the bindings. Force
  deletes it anyway and leaves those bindings broken.

## A built-in

A built-in is one YAML file, `acceleration/internal/connectors/providers/<id>.yaml`. The router
embeds it and stores it in `connector_definitions` at every start. Read
`acceleration/internal/connectors/providers/AGENTS.md` (rules) and the «Manifest» section of
`acceleration/internal/connectors/core/AGENTS.md` (fields) before you write one.

Start from the closest existing file:

| Your provider | Copy |
|---|---|
| A hosted MCP server with OAuth and dynamic client registration | `linear.yaml` |
| OAuth with an app the operator or customer registers, plus a token option | `github.yaml` |
| Receives messages (a channel) | `slack_bot.yaml`, `whatsapp.yaml` |
| A bearer token only | `linq.yaml` |

### Steps

1. **Write `<id>.yaml`.** The id is the file name and never starts with `custom_`. Set
   `revision: 1`. Fill `name`, `category`, `description`, `endpoints`, `schemes`, `client`
   (`registration`: `operator`, `customer`, `managed`, `dcr`, `cimd`), `scopes`, `refresh`,
   `rate_limit` and `tool_sources`. Add a `channel` block only if the provider sends messages.
   An entry in `inputs` is a value a connection is created with, such as a region, and has an
   `enum` or a `pattern`. It is required unless it has a `default` or `optional: true`. An
   optional input cannot be named in a template, `identity` or `vars`, since a connection may
   not have it (`whatsapp.yaml`'s `waba_id`). The exception is `scheme_endpoints`, the endpoints
   of one scheme only: an optional input named there is required for that scheme
   (`my_domain` of `salesforce.yaml` revision 4).
   Set `sensitive: true` if the connector reads private data, and `outbound: false` on a
   source whose tools only read (`providers/AGENTS.md`), or list the tools that only read in
   its `read_only_tools` when others write (`google_drive.yaml`); left out, a tool counts as
   writing.
   Set `owners` when a connection works for only one owner: `[user]` for a token that is one
   person's (`slack.yaml`), `[app]` for a channel (`telnyx.yaml`). When it is left out, both are allowed.
   A tool's `needs_scopes` is the scope the consent asks for; when the provider documents a
   broader scope that gives all it gives, list it under `scopes.covered_by`
   (`google_drive.yaml`), so a grant holding the broader one is not told to consent again.
   A source's `headers` are fixed request headers sent on every request, such as GitHub's
   `X-MCP-Toolsets` (`github.yaml`); a header the credential, the connection or MCP writes
   is refused.
   What a dashboard shows a person: `setup` (a provider page and the steps taken there), each
   input's `label` and `description`, and, for a channel that reads events from the customer's
   own app (`channel.verifier.secret: provider_app`, or `operator` with `customer` in
   `client.registration`), `provider_app` with `id_label`, `id_description`, `secret_label` and
   `secret_description` (`whatsapp.yaml` revision 7, `slack.yaml` revision 11).
2. **Cite every vendor fact.** Put a comment beside each value with the vendor page and the
   date you opened it. A value with no source gets `# unverified`, and the PR lists it.
3. **Stream's own OAuth client** (only if `client.registration` lists `operator`): set
   `client.env: <ENV>`. The deployment reads `<ENV>_MCP_CLIENT_ID` and
   `<ENV>_MCP_CLIENT_SECRET`. Add both to `acceleration/README.md`, «Configuration».
4. **A consent test.** Every OAuth built-in has one in `providers/consent_test.go`. It runs
   `oauth2_code` against `internal/connectors/fakeprovider`, with the manifest's own endpoints
   pointed at the fake. New fake behaviour belongs in `fakeprovider`, not in the test.
5. **Run the checks** from `acceleration/`:

   ```bash
   go test ./internal/store ./internal/connectors/...     # parses every manifest, runs consents
   go test ./internal/connectors/core -run TestCoreNamesNoProvider
   ```

   The store tests need Postgres (see `providers/AGENTS.md`, «Tests»). A test DB of your own:
   the `go-testing` and `parallel-agents` skills.
6. **Try it live.** Start the router locally (`dashboard` skill), connect an account, bind
   one tool and call it in Playground. Then follow the `connectors` skill.
7. **Open the PR** on the `main` branch. Its body lists the sources and every
   `# unverified` value.

### Changing a built-in

- **Any change to what the manifest says needs a new `revision`.** An edit without one stops
  the router from starting. A comment, spacing or key order is not a change.
- **Existing connections keep their pinned revision.** They move to the new one at their next
  consent (OAuth) or token save. So a new field, such as `api_base`, reaches old connections
  only then. The API shows them `outdated` only when the new revision changes what they read
  (`core.Manifest.ReadsAsConnection`): a revision that changes only `sensitive`, `outbound`,
  `read_only_tools` or `owners` leaves them `current`, since the checks that use them read the latest,
  as does one that changes only what the catalog shows (`category`, `description`, `setup`,
  `provider_app`, an input's `label` and `description`).
  `channel.reply.flags` reaches every connection at once: a reply reads it from the latest
  revision, and a revision that changes only it leaves them `current`.
  Each connection is compared by its own scheme (`core.Manifest.ReadsAsSchemeConnection`): a
  revision that drops another scheme, its `scheme_endpoints` and an input nothing else names
  leaves a connection of the remaining scheme `current`. A stored value of a dropped input is
  left out when the connection is read, so its next consent works.
- **To retire a broken revision**, the new revision lists it in `broken_revisions` with a
  reason. Connections on it are asked to sign in again.
- **Never delete a file to remove a connector.** Its revisions stay for the connections that
  pinned them.
- **Never revert by editing.** A revert is a new revision with the old content.

## Before you ask

| Question | Answer |
|---|---|
| Which scheme? | What the provider supports for an agent acting for someone: OAuth with PKCE (`oauth2_code`) when it has it, otherwise a token (`bearer`, `api_key`). Machine-to-machine OAuth is `oauth2_client_credentials`, but only when the provider's MCP server takes its token. Salesforce's refuses it, so `salesforce.yaml` takes only `oauth2_code` since revision 5 |
| Who registers the OAuth client? | The provider's docs decide. An MCP server with dynamic registration: `dcr`. Otherwise `operator` (Stream's app), `customer` (the app's own), or both |
| Do I need Go code? | No, unless the provider needs a hook. Then talk to the router owners first |
| Where does the redirect URI come from? | `<ROUTER_PUBLIC_URL>/v1/agents/connectors/oauth/callback`. Register it at the provider |
