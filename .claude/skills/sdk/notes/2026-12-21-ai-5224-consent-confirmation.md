# A native app confirms a consent before its grant is saved

The app policy has a new field, `require_consent_confirmation` (`Policy` in the spec): a boolean,
off by default. Only the app policy takes it. The organization policy and a user policy refuse it
with a 400 `validation_failed`.

With it on, a login or a step-up that a session starts with a `return_url` of a native app scheme
or a loopback http URL does not connect when the person signs in. The browser goes back to the
`return_url` with `status=awaiting_confirmation`, `authorization_id` and `confirmation_code` in the
query, and nothing is saved yet. The session's client then sends this frame on the events socket of the
session (`/v1/agents/sessions/{id}/events`):

```json
{"type": "confirm_consent", "authorization_id": "...", "confirmation_code": "..."}
```

Only the user of the session can confirm, on a socket of that session. Confirm on the session that
started the sign-in: if that session ended, the sign-in starts again. Every watcher then gets
`{"type": "consent_confirmed", "authorization_id", "connection_id", "status"}`, with the status
`connected`, `account_mismatch` or `failed`, and the session continues as after any login. A wrong
or used code, or an expired consent, gets an `error` frame with the `context` `consent` on the
socket that sent it. With the setting off, or with an https `return_url`, nothing changes.
`createAuthorization` is unchanged.

- Server SDKs (Python, JavaScript, Go, .NET, Ruby, Rust, PHP): regenerate, so `Policy` has
  `require_consent_confirmation`. No new operation.
- Device SDKs with an events socket (Android, Swift, Flutter, JavaScript, React Native): when the
  sign-in sheet comes back with `status=awaiting_confirmation`, send `confirm_consent` with the
  two values from the URL, and treat `consent_confirmed` as the end of the sign-in. Add
  `ConfirmConsentCommand` to the commands the SDK can send. Confirm only an `authorization_id` that
  the session started and still waits for, and ignore a link with one the client did not start.
- Device samples: an app turns the setting on only after its SDK sends `confirm_consent`. Before
  that, its sign-ins stay `awaiting_confirmation` and expire.
