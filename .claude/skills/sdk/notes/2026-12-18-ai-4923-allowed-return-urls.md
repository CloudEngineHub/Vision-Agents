# An app lists the return URLs its devices may use

The app policy has a new field, `allowed_return_urls` (`Policy` in the spec): a list of up to 32
URLs. `PUT /v1/policies/app` sets it and `GET /v1/policies/app` returns it. Both are server-side
only. The organization policy and a user policy refuse it with a 400 `validation_failed`.

A client device that sets `return_url` on `createSession`, or in the `session` of the session
socket's `start` frame, now gets a 400 `validation_failed` on `return_url` unless the URL matches
an entry. A `return_url` from a backend needs no entry, and `createAuthorization` is unchanged.

A session that a client device opened carries its `return_url` on to a continue or a fork only
while an entry matches it. When the app removes the entry, the next continue or fork drops the
`return_url`, and the consents of that session go back to the dashboard. The continue or fork does
not fail. A session that a backend opened keeps its `return_url`, unless a device forks it. A fork
counts as opened by whoever makes the fork. When a backend forks a device's session, the fork's
`return_url` is checked once, at the fork, and later continues of the fork keep it. When a device
forks any session, the fork's `return_url` is checked at the fork and at each later continue.

- Server SDKs (Python, JavaScript, Go, .NET, Ruby, Rust, PHP): regenerate, so `Policy` has
  `allowed_return_urls`. No new operation.
- Device samples that send a `return_url` (the Android, Flutter and Swift assistants, the React and
  React Native samples): their setup must have the backend list that `return_url` before the
  first session, or each session gets the 400. The steps for the Go assistant are in
  `examples/voice_agents/assistant/README.md`, «Run it».
