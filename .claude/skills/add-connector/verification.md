# Check it live

Unit tests and the consent test run against `fakeprovider`. They prove the router reads the
manifest. They do not prove the provider works as the manifest says. Several lessons in
`lessons.md` (#822, #980, #987) were found in a live run after the merge.

Run the rows below on staging. On prod, with the test app, run V14. For a change to a built-in
that exists, run only the rows the change can affect, and say in the ticket which ones and
why. Record each row in the ticket: `pass`, `fail`, `n/a` with the reason, or `unverified`
with the reason. A mock result never counts as a live one. A row you could not run (no
account, no access) stays `unverified`. The ticket closes as done only when that row checks
no fact on the main path and the router owners accepted it.

Evidence for a row: the command or the dashboard steps, the UTC time, the session or
connection id, and what you saw. No token, secret or handoff URL.

| # | Check | When |
|---|---|---|
| V1 | A real consent with an account outside Stream's own workspace or org. The consent screen shows the right app name | Every OAuth connector |
| V2 | An agent on a real model calls a tool, and the provider shows the result. The connection's invocations and audit have the call. The provider acted as the expected app or person | Always |
| V3 | V2 again for each scheme in `schemes` | More than one scheme |
| V4 | A wrong or made-up credential does not show as connected. When the connector takes a host input or custom URL, a bad host answers 4xx with a clear error, not 500 (#3089, #3210) | Always |
| V5 | With no OAuth client of the app's own, the consent answers `no_oauth_client`, and the CLI and the dashboard say what to do | `customer` in `client.registration` |
| V6 | A `fixed` binding works for an app connection and a `session` binding for a user connection. An owner the connector does not take gets a 400 | As `owners` says |
| V7 | User B does not get user A's tools or data | `user` in `owners` |
| V8 | An expired access token renews with no action. A grant revoked at the provider makes the connection ask for a reconnect, and the reconnect works | The provider has refresh or revoke |
| V9 | A tool whose scope the grant lacks asks for a step-up or fails with a clear message | Tools need different scopes |
| V10 | A config that grants a write tool with no `require_approval` is refused | `sensitive: true` |
| V11 | The grant is revoked at the provider on connection delete, user delete, app OAuth client delete, forced connector delete, and `account_mismatch` consent failure. On OAuth reconnect or `PUT .../credentials`, the old grant is revoked when neither the access nor refresh token is reused | `revoke_on_delete: true` |
| V12 | Each message type, the signature check and the uninstall event (`channels.md`) | A channel |
| V13 | Run a connection's full lifecycle through the CLI in a normal browser: create, consent, list tools, bind, call, update or replace (OAuth reconnect in the CLI currently replaces the connection via delete and create), and delete. Repeat those steps in the dashboard, including in-place Reconnect. Cross-check both ways: create a connection in one interface, then inspect, bind, and delete it in the other. Deleting a bound connection answers 409 until you unbind it or pass `--force`; deleting a bound custom connector answers 409 naming the connection or agent config | Always |
| V14 | V1, V2 and V4 on prod with the test app | Every built-in |

Start the router locally first if you need to debug (`dashboard` skill), then move to
staging. A new revision reaches a test connection only after its next consent or token save:
connect again before you check it.

**DCR test budget:** every `dcr` consent registers a new client at the provider (`calcom` hit
its cap in #3438). Keep test consents minimal on `dcr`-only connectors, and list `cimd`
ahead of `dcr` once a live consent with CIMD works on an HTTPS deployment.
