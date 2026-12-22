# A built-in manifest

A built-in is one YAML file, `acceleration/internal/connectors/providers/<id>.yaml`. The router
embeds it and stores it in `connector_definitions` at every start. Read
`acceleration/internal/connectors/providers/AGENTS.md` (rules) and the «Manifest» section of
`acceleration/internal/connectors/core/AGENTS.md` (fields) before you write one.

Write it from your decision record (`decisions.md`). Start from the closest existing file:

| Your provider | Copy |
|---|---|
| A hosted MCP server with OAuth and CIMD or dynamic client registration | `calcom.yaml`, `linear.yaml` |
| OAuth with the customer's own app, registered by hand | `hubspot.yaml`, `google_drive.yaml` |
| Receives messages (a channel) | `whatsapp.yaml` |
| A bearer token only | `linq.yaml` |

Two built-ins list `operator`, Stream's own app. `github.yaml` uses Stream's GitHub app, which
was a separate decision for GitHub only. `slack_bot.yaml` uses Stream's own Slack bot, only for
apps that Stream staff link to it (`connectors` skill, section 1). Do not copy their
`client.registration`.

## Fields

1. **Write `<id>.yaml`.** The id is the file name and never starts with `custom_`. Set
   `revision: 1`. Fill `name`, `category`, `description`, `endpoints`, `schemes`, `client`
   (`registration`: `operator`, `customer`, `managed`, `dcr`, `cimd`), `scopes`, `refresh`,
   `rate_limit` and `tool_sources`. Add a `channel` block only if the provider sends messages
   (`channels.md`).
   An entry in `inputs` is a value a connection is created with, such as a region, and has an
   `enum` or a `pattern`. It is required unless it has a `default` or `optional: true`. An
   optional input cannot be named in a template, `identity` or `vars`, since a connection may
   not have it (`whatsapp.yaml`'s `waba_id`). The exception is `scheme_endpoints`, the endpoints
   of one scheme only: an optional input named there is required for that scheme. No shipped
   manifest uses it now; `providers/testdata/salesforce_revision4.yaml` shows one.
   Set `sensitive`, `outbound`, `read_only_tools`, `owners` and the scopes as the decision
   record says (`decisions.md`). `outbound: false` goes on a source whose tools only read
   (`providers/AGENTS.md`). `read_only_tools` lists the tools that only read when others write
   (`google_drive.yaml`). Left out, a tool counts as writing.
   `owners` is `[user]` for a token that is one person's (`slack.yaml`), `[app]` for a channel
   (`telnyx.yaml`). When it is left out, both are allowed.
   A tool's `needs_scopes` is the scope the consent asks for; when the provider documents a
   broader scope that gives all it gives, list it under `scopes.covered_by`
   (`google_drive.yaml`), so a grant holding the broader one is not told to consent again.
   A source's `headers` are fixed request headers sent on every request, such as GitHub's
   `X-MCP-Toolsets` (`github.yaml`); a header the credential, the connection or MCP writes
   is refused.
2. **The OAuth client.** For `customer` or `operator`, set `client.auth_method` from the
   provider's `token_endpoint_auth_methods_supported`. Then a client put with no secret is
   refused at once, not at every consent (`hubspot.yaml`, `gong.yaml`).
3. **A credential check.** A `bearer` or `api_key` connector whose MCP server does not refuse
   a bad token on `tools/list`, or that has no tool source (a channel), needs
   `endpoints.credential_check`: a provider URL that refuses a bad token (`whatsapp.yaml`).
   Without it, any token shows as connected.
4. **What a person sees.** The dashboard and the CLI draw a connector from the catalog, so
   these fields replace UI code:
   - `setup`: the provider page and every step taken there, admin steps included. Give one
     to a new manifest that lists `customer` in `client.registration`. No test checks it, and
     some older manifests (`slack.yaml`, `salesforce.yaml`) have none.
   - each input's `label` and `description`.
   - for a channel that reads events from the customer's own app
     (`channel.verifier.secret: provider_app`, or `operator` with `customer` in
     `client.registration`): `provider_app` with `id_label`, `id_description`, `secret_label`
     and `secret_description` (`whatsapp.yaml` revision 7, `slack.yaml` revision 11).
5. **Cite every vendor fact.** Put a comment beside each value with the vendor page and the
   date you opened it, or the live probe (UTC time and what it answered). A value with no
   source gets `# unverified`, and the PR lists it. An `unverified` value on the main path
   (`SKILL.md`) blocks the merge: probe it.
6. **Stream's own OAuth client** (only if `client.registration` lists `operator`): set
   `client.env: <ENV>`. The deployment reads `<ENV>_MCP_CLIENT_ID` and
   `<ENV>_MCP_CLIENT_SECRET` Operator events also need `<ENV>_MCP_SIGNING_SECRET`, and
   provider-app links also need `<ENV>_MCP_APP_ID`. Add them to `acceleration/README.md`,
   «Configuration». The app lives in a company account, not a person's, with one client for
   each environment. Register `<ROUTER_PUBLIC_URL>/v1/agents/connectors/oauth/callback` for
   each environment in that app. Provision the secrets in every deployed environment, and
   write a rotation runbook if the provider expires client secrets.
7. **A consent test.** Every OAuth built-in has a passing consent test in
   `providers/consent_test.go` for its main sign-in path (not only a refusal test). It runs
   `oauth2_code` against `internal/connectors/fakeprovider`, with the manifest's own endpoints
   pointed at the fake. New fake behaviour belongs in `fakeprovider`, not in the test. The
   fake answers in the shape of the provider's live answer, not of the example in its docs:
   Slack's docs show `authed_user.id`, and the live answer has `user_id` at the top.
8. **Run the checks** from `acceleration/`:

   ```bash
   go test ./internal/store ./internal/connectors/...     # parses every manifest, runs consents
   go test ./internal/connectors/core -run TestCoreNamesNoProvider
   ```

   The store tests need Postgres (see `providers/AGENTS.md`, «Tests»). A test DB of your own:
   the `go-testing` and `parallel-agents` skills.

## Change a built-in

- **Any change to what the manifest says needs a new `revision`.** An edit without one stops
  the router from starting. A comment, spacing or key order is not a change.
- **Take a free number.** Git merges two PRs that took the same revision with no conflict, and
  the router then refuses to start. Before you take one, check the open PRs that change the
  same file:

  ```bash
  gh pr list --state open --limit 200 --json number,files \
    --jq '[.[] | select(any(.files[]; .path | endswith("/<id>.yaml"))) | .number]'
  ```
- **Find every place that names the old value.** `git grep` it across the repository: skills,
  docs, SDK notes and the tests that loop over `providers.FS`.
- **Find every reader of the field.** A change to a field the code compares (such as
  `channel.verifier.secret`) needs every reader of the old comparison changed, including the
  catalog reader (`toConnector` in `internal/api/connectors.go`) and OAuth client validation
  (`internal/api/oauth_clients.go`; see #3343, #3352, #3407). A change to `schemes` also
  affects `internal/session/connector_login.go`, which starts an in-conversation consent
  (#3432).
- **Count what the change reaches.** A change to `client.registration`, `sensitive` or `owners`
  can stop existing connections or configs. Count them read-only on staging and prod before the
  merge, and list them in the PR. When a revision drops `operator`, the `<ENV>_MCP_*` variables
  stay until no connection on an older revision uses them.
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
- **To approve a provider's edit of a tool**, add its new digest to the tool's `approved_digests`
  under `tool_sources[].tools[]`, in a new revision. Such a rule needs no `needs_scopes`. Only a
  tool of the first `mcp` source can be approved: `Validate` refuses a name that an `http` source of
  the manifest defines, and `approved_digests` or `masked_captures` on any other source. Take the digest from `schema_digest` in `listConnectionTools`
  (`GET /v1/agents/connections/{id}/tools`) of a connection that validated after the change.
  A tool whose description holds a value that `masked_captures` names (Slack's `user_id`) is
  different, since that `schema_digest` holds the user's id. The router logs the digest to approve,
  with the id replaced, when a session leaves a pinned tool out: the line says `masked_digests`,
  as `name=digest`. Copy it from there, and never compute it by hand.
- **An approval reaches every connection, and only the pins.** Every connection reads the latest
  revision, so none needs a reconnect and none shows `outdated`. A session that pinned the tool
  uses it, unless the pin is a tool that a source of the connection lists: then the session offers
  that tool, and an approval of an mcp tool never offers an http tool of the same name. A session whose agent config fixes the tool's digest still leaves it out, until its
  admin saves the config again. To withdraw the approval, remove the digest in a new revision: a
  session opened after it leaves the tool out again, and a session already open keeps the tool
  (`providers/AGENTS.md`).
- **Ship the first approval only after every router runs this build.** A build from before
  `approved_digests` reads a revision that only adds a rule with `approved_digests` and no
  `needs_scopes` as a change, so every connection shows `outdated`. The sensitive rule then also
  judges the revision each connection is on (`internal/connectors/sensitive/sensitive.go:164`),
  which can refuse a config that the latest revision alone allows. A rollback below this build
  while such a revision is stored does the same.
- **To retire a broken revision**, the new revision lists it in `broken_revisions` with a
  reason. Connections on it are asked to sign in again.
- **Never delete a file to remove a connector.** Its revisions stay for the connections that
  pinned them.
- **Never revert by editing.** A revert is a new revision with the old content.
