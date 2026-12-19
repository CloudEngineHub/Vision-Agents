# The decision record

Write it in the Linear ticket, after the research (`discovery.md`) and before the manifest.
Each decision names the research answer it rests on. A reviewer agent reads it before you
write code.

| Decision | Default | Take another value only when |
|---|---|---|
| `client.registration` | `customer`: each customer's own app. List `cimd` beside `dcr` (`[cimd, dcr]`, as in `calcom.yaml`) when the server advertises `client_id_metadata_document_supported: true` and a live consent with CIMD works (`oauth2_code` tries `cimd` before `dcr` when `ROUTER_PUBLIC_URL` is `https://`). The flag alone is not enough: `notion.yaml` and `sentry.yaml` see it and keep `[dcr]`, because their moved grants hold DCR clients. Use `dcr` alone only when the server does not support CIMD and has no low client limit; otherwise stick with `customer` | `operator` (Stream's app) only when the research shows the provider lets Stream's app serve every customer. The app then lives in a company account, with one client for each environment. `github` and `slack_bot` are the two built-ins that list it (`manifest.md`) |
| `schemes` | Only the schemes whose token the provider's MCP server took in a live probe | — |
| `owners` | `[user]` for a token that is one person's. `[app]` for a channel, since the bridge delivers a message only to an app connection | Both, when the provider has both an app token and a person's token for the same tools |
| `sensitive` | `true` when the tools read private data: one person's messages or email, CRM or customer records, internal company documents, code, tickets, or queryable data stores | Write the reason either way. Turning it on later breaks existing configs that grant write tools without `require_approval` |
| `scopes.list` | The scopes the offered tools need (their `needs_scopes`). Add the scope that gives a refresh token when the provider asks for one, such as `offline_access` | A restricted scope needs a written reason |
| `identity` and `rate_limit` | Build `identity` from a stable account or org id in the token response or required inputs whenever one is available | If the provider gives no id in either, note that `identity` stays unset. Without `identity`, `rate_limit.per: user` or `tenant` pauses only the connection that got the 429 |
| `revoke_on_delete` | Leave unset on built-ins for now (enforced by provider tests) | Enable only with router-owner approval once built-in revocation rolls out |
| Read or write | The read-only server or toolset, when the provider offers one | Write tools only for a use case that needs them |
| `read_only_tools` | Only tools the provider documents as having no side effect, including a side effect through a call to another service | — |
| A router change | Use the manifest fields that exist | A new field must work for any connector. Ask the router owners first, and change every place that reads the old behaviour |
| CLI, dashboard, docs | What changes in each (`surfaces.md`) | "Not needed, because ..." |

Also check the record against the decisions already made for connectors: the customer's own
app is the default, and both app connections and user connections are supported.

## What the manifest can say about sign-in

Three fields describe sign-in, and each is chosen on its own:

| Field | Says | Values |
|---|---|---|
| `client.registration` | Who registers the OAuth client | `operator`, `customer`, `managed`, `dcr`, `cimd` |
| `schemes` | How a connection signs in | `oauth2_code`, `oauth2_client_credentials`, `bearer`, `api_key`, `none` |
| `owners` | Who owns a connection | `app`, `user` |

`slack.yaml` uses only these values (`registration: [customer]`, `owners: [user]`). It needs no new Go code for them.

The router has no way yet to say these:

- **An install token.** A GitHub App works this way: one app, installed by each organization,
  gets a token for each install.
- **A service account grant** (JWT bearer, RFC 7523), as a Google service account uses.
  `private_key_jwt` is built but offered to no connection: `supportedMethods` leaves it out.
  A provider that needs it is a router change too.
- **One sign-in that gives both a bot token and a person's token.** They are two connectors,
  as `slack_bot` and `slack` are.
- **A profile call to learn the account id.** Token exchange reads only the token response,
  never a `/user` or GraphQL `viewer` query.
- **Different OAuth endpoints for different registration methods.** Discovery runs before
  client selection, so a DCR MCP server and a customer OAuth app with different issuers are
  two connectors, as `linear` and `linear_app` are.
- **Different scope separators in the authorize request and the token response.** A manifest
  has one `scopes.separator`, so a mismatch leaves `granted_scopes` unsplit (`github.yaml`,
  `linear_app.yaml`).

If the research shows that the provider needs one of these, the router must change first. That
change is for any connector, and it gets its own ticket before the connector. Do not make the
provider fit an OAuth token of one person.
