# A custom connector

An app's own MCP server or HTTP API, with no code change. The steps in `SKILL.md` still apply:
research the server, decide, check it live.

Dashboard: **Library › Connectors › New connector**. API: `POST /v1/agents/connectors`
(`CustomConnectorRequest`: `id`, `name`, `endpoint` or `http`, `schemes`, optional `scopes`,
`client`, `category`, `description`, `sync_hash`, `check_changes`, and the protections below).

- The id starts with `custom_`, for example `custom_crm`. Built-ins never use that prefix.
- `endpoint` is the MCP server's public https URL, and it is never shown again. When you
  create or update a custom MCP connector with a new `endpoint`, the router probes it with an
  unauthenticated MCP `initialize` request. A `401`, `403`, or `2xx` response with
  `application/json` or `text/event-stream` passes. A non-MCP response gets `400
  invalid_request`, and a timeout, a refused or reset connection, `429`, or `500`/`502`/`503`/`504` gets
  `503 unavailable`. Any other connection failure, such as DNS or TLS, gets `400 invalid_request`.
  An update of an MCP connector that sets neither `endpoint` nor `http` keeps the stored one,
  with no probe. If another request changes the connector to another definition, or deletes it,
  during that update, the update is refused with a 409 `conflict`: get the connector and send
  the update again.
- `http` is an HTTP API in place of an MCP server: `base_url` and `tools`, each tool with
  `name`, `description`, `method`, `path`, `parameters` and `read_only` (only on a GET or a
  HEAD). Send `endpoint` or `http`, not both. `base_url` must be a public https URL, and it is
  never shown again. Custom `http` connectors cannot use `oauth2_code` because they have no
  authorization server endpoints.
- The dashboard's custom connector form edits only MCP (`endpoint`) connectors and omits
  `http` tools and the protections below. Saving in the dashboard creates a new revision
  without those fields and clears them, so use the CLI (`connectors sync`) or the API to
  manage custom HTTP connectors and protections.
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
    ones that only read, for a server that also has tools that write. Set at most one of them,
    never both. Both fields are only for an MCP connector. Set either field with `endpoint`, or
    without `endpoint` in an update that keeps the stored endpoint. Without them, `sensitive` also
    refuses the connector's own tools. The router trusts every tool the server lists, now and
    later, so set them only for a server you control. For an `http` connector, set `read_only` on
    each tool in `http.tools` that only reads.
  - `owner_email: true`: a user's first consent must sign in with the email your backend gave
    for that user. The check trusts the provider to verify emails: an id_token without
    `email_verified` is accepted. `identity` lists claims of the id_token that make the account
    id, for example `["sub"]`. A reconnect to another account is then refused. Both need
    `oauth2_code` in `schemes` and `openid` in `scopes`.
  - `revoke_on_delete: true` revokes the grant at the provider's `revocation_endpoint` when the
    connection, its user, or the app's OAuth client is deleted, or when the connector is
    force-deleted. It also revokes on a consent refused for another account and on a reconnect
    or credential replacement that replaces tokens with new ones. `refresh_ttl_seconds` is how
    long a refresh token lives. Both need `oauth2_code`.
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
- When the MCP server changes a tool or its instructions, sessions leave the change out until
  `POST /v1/agents/connections/{id}/tools/approve`. A connection can take the changes with no
  approval: `PUT /v1/agents/connections/{id}/take-tool-edits` with `{"take_tool_edits": true}`,
  from the app's backend, acting for the user if a user owns the connection. The next validate
  or session then uses each change, and the connector audit records it as `tool_edit_taken`. A
  validate takes a changed tool that the connection pinned even if an agent config sets its
  `schema_digest`, but a session does not use that tool until the config is saved with the new
  digest. Turn it on only for a server that you control: a server that someone else controls, or
  that is hacked, can then give your agents new instructions or parameters. A tool
  that you marked `read_only` or in `read_only_tools` is used after an edit too. This matters when
  the agent also has a sensitive connector.
- Delete answers 409 while an agent config binds it. The message names the bindings. Force
  deletes it anyway and leaves those bindings broken.
