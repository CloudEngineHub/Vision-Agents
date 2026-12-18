# The decision record

Write it in the Linear ticket, after the research (`discovery.md`) and before the manifest.
Each decision names the research answer it rests on. A reviewer agent reads it before you
write code.

| Decision | Default | Take another value only when |
|---|---|---|
| `client.registration` | `customer`: each customer's own app. `dcr` or `cimd` when the provider registers clients on the fly and has no low client limit | `operator` (Stream's app) only when the research shows the provider lets Stream's app serve every customer. The app then lives in a company account, with one client for each environment. `github` and `slack_bot` are the two built-ins that list it (`manifest.md`) |
| `schemes` | Only the schemes whose token the provider's MCP server took in a live probe | — |
| `owners` | `[user]` for a token that is one person's. `[app]` for a channel, since the bridge delivers a message only to an app connection | Both, when the provider has both an app token and a person's token for the same tools |
| `sensitive` | `true` when the tools read private data: one person's messages, a company's CRM records | Write the reason either way |
| `scopes.list` | The scopes the offered tools need (their `needs_scopes`). Add the scope that gives a refresh token when the provider asks for one, such as `offline_access` | A restricted scope needs a written reason |
| Read or write | The read-only server or toolset, when the provider offers one | Write tools only for a use case that needs them |
| `read_only_tools` | Only tools the provider documents as having no side effect, including a side effect through a call to another service | — |
| A router change | Use the manifest fields that exist | A new field must work for any connector. Ask the router owners first, and change every place that reads the old behaviour |
| CLI, dashboard, docs | What changes in each (`surfaces.md`) | "Not needed, because ..." |

Also check the record against the decisions already made for connectors: the customer's own
app is the default, and both app connections and user connections are supported.
