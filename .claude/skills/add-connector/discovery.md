# Research the provider

Answer these questions in the Linear ticket before you write a manifest. Answer them for this
provider. Do not reuse the answers of a connector that looks the same: Stream's own Slack,
Google and HubSpot apps looked like GitHub's, and none of them could serve another customer.

Each answer has a source:

- a vendor page and the date you opened it, or
- a live probe: the command, the UTC time and what the provider answered. Never paste a token
  or a secret.

A question you cannot answer is `unverified`, with the reason (for example "the docs page
answers 403 to our fetcher"). A question marked *(main path)* asks for a fact on the main
path (`SKILL.md`): an `unverified` answer to it blocks the decision record. Probe it live
first.

## 1. Who registers the app

- *(main path)* Can one app that Stream registers serve the users of many customers? What does the provider
  ask for that: a marketplace listing, an app review, a verification, a security assessment?
  What does an app that is not listed get: an install limit, a warning screen, its own
  workspace only?
- Must each customer register an app of their own? Which steps does that take at the
  provider, and which of them need an admin there (Gong's tech admin adds the MCP client
  first)?
- Does the provider register a client on the fly (`cimd`, `dcr`)? Check whether
  `/.well-known/oauth-authorization-server` sets `client_id_metadata_document_supported: true`
  (`cimd`). The flag is a hint, not proof: list `cimd` only after a live consent with it works. For `dcr`, check whether the provider limits how many clients one server may
  register. The router registers a new DCR client on every consent (`calcom.yaml` hit that
  cap).
- Which account plan has the feature, and does the provider list any sunset or deprecation
  date for the auth method (such as Salesforce's External Client App cutoff)?
- How does an install bind to one customer at the provider: to a workspace, an org, a team or
  a phone number?

## 2. Who the agent acts as

- Can the agent act as the app, a bot or a service account? As one person, with that
  person's rights? Both?
- *(main path)* Which credentials does the provider's **MCP server** take? Probe it: get a token from each
  sign-in method, then call `initialize` and `tools/list` with it. A token the token endpoint
  issues is not proof. (Salesforce's MCP server refuses a client credentials token.)
- *(main path)* What does the token answer look like? Record the keys of a live answer, not the example in
  the docs. Each `capture` rule of the manifest, which copies a value out of that answer, must
  name one of those keys. Note whether the answer (or a required connection input) carries a
  stable account or org id for `identity`: the router cannot make a separate profile or
  userinfo call after the token exchange (`decisions.md`). Without `identity`, reconnects
  cannot catch an account switch, and `rate_limit.per: user` or `tenant` pauses only the
  connection that got the 429.
- *(main path)* Which endpoints does the manifest name: the MCP server, the authorize and
  token URLs, the token host of each scheme? Probe each one.
- How do refresh, rotation, expiry and revoke work? Does the provider send an event when a
  person revokes the app or a workspace uninstalls it?
- Does the server refuse a bad token on `tools/list`? (Instacart's does not.)

## 3. Scopes

- List the tools you will offer, and the scope each one needs, from the provider's tool or
  API reference.
- Which scopes does the provider call restricted or sensitive? Which broader scope covers a
  narrower one?
- Do the authorize request and the token response use the same scope separator (space or
  comma)? The manifest has one `scopes.separator`, so a mismatch leaves `granted_scopes`
  unsplit (`github.yaml`, `linear_app.yaml`).

## 4. The MCP server and its tools

- Is there an official MCP server? Which other servers exist, and who runs them?
- List its tools live (`tools/list`), with their descriptions. For a custom MCP connector,
  also record `InitializeResult.instructions` from `initialize`: the router appends server
  instructions to the model's system prompt on custom connectors (pinned by hash at first use;
  built-in connectors ignore them).
- Which tools only read? Does the provider offer a read-only server or toolset?
- Do the tool descriptions (or server instructions, for custom connectors) tell the model
  what to do in a way our agents should not follow?
- Which of our use cases do the tools not cover? Check whether one of these covers them: an
  HTTP tool source (the «Manifest» section of `acceleration/internal/connectors/core/AGENTS.md`),
  an `api_base` for direct calls from the app's backend, or a `sandbox` grant for code in a
  session (the `connectors` skill, «Direct calls from your backend» and «Sandbox access»).
- Does a "read" tool have side effects? (A BigQuery SELECT can call a remote function.)

## 5. Messages (only for a channel)

See `channels.md`.

## 6. How others do it

Only when the answers to sections 1 and 2 leave the choice open: how do two or three other
agent platforms connect this provider (their own app or the customer's, which sign-in)? Name
the page you read.

## 7. Test accounts

- Which account will the live check use, and who owns it?
- A second account at the provider, outside Stream's own workspace or org, for the isolation
  and "another customer" checks.
