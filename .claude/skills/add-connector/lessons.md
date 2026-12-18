# Lessons

What went wrong after a connector shipped, one line each, with the PR that fixed it. Add a
line when a connector teaches something new. Read it before you start.

| Connector | What went wrong | Fixed in |
|---|---|---|
| slack | Every consent failed: the manifest read the user id from the docs' example (`authed_user.id`), and the live answer has `user_id` at the top | #822, #823 |
| slack | Stream's Slack app could serve only Stream's own workspace: Slack lets only Marketplace and internal apps use its MCP server | #3285, #3344, #3419 |
| google_* | Stream's Google client was an internal app, so it took only Stream accounts | #3211 |
| hubspot, slack_bot | Every app signed in through Stream's own app, which was never meant to serve customers | #3420, #3343 |
| salesforce | The client credentials token went to the wrong host, and the MCP server refuses that token anyway. The docs had answered 403, so the values were `unverified` | #3396, #3409 |
| salesforce | The default server could write; the provider has a read-only one | #3413 |
| whatsapp, telnyx, linq, instacart | Any made-up token showed as connected | #3097, #3408 |
| hubspot, gong | A client put with no secret was stored, then every consent failed | #3343, #3346 |
| gong | The consent needs an admin step at Gong first; the check stopped at the authorize URL | #980, #3346 |
| github, google_docs | The consent asked for scopes no offered tool needs | #3345 |
| google_docs, google_drive, metabase | Write tools were offered with read-only scopes | #1226, #987 |
| gmail | The provider added send tools, and the manifest still said it only reads | #3345 |
| bigquery | A tool named read-only could send data out through a remote function | #1272 |
| shopify | An `unverified` endpoint shipped, and it was wrong | #905 |
| gmail, slack, salesforce | Connectors that read private data were not `sensitive` | #3345, #3359, #3409 |
| slack | The dashboard did not ask for the signing secret of the customer's own Slack app, because one reader still compared the old value | #3352 |
| linq, whatsapp | Photos and documents got no answer: only plain text was matched | #1351, #1730 |

After one connector fails, check every connector with the same setting: the same registration,
the same scheme, the same kind of token.
