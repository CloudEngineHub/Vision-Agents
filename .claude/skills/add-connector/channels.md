# A channel: a provider that sends messages

A channel connector receives messages, such as Slack mentions or WhatsApp texts, and the agent
answers them. Copy `whatsapp.yaml`, and read `internal/channelbridge/AGENTS.md`. Do not copy the
`client.registration` of `slack_bot.yaml` (`manifest.md`).

- **A new messaging channel needs Go code too.** A manifest alone does not route a new
  channel. Every channel connector is wired in `internal/channelbridge/bridge.go` (episode
  source, contact lookup, opt-outs, reply window). Personal-thread channels such as SMS,
  WhatsApp, and iMessage also wire into `internal/api/threadhooks.go` (`personalThreads`) and
  `internal/channels/` (provider and metering). `managed` registration
  (`PUT /v1/agents/connectors/{id}/provider-app`) is backed by `internal/connectors/slackapps`
  for Slack apps only (`internal/api/connector_provider_apps.go`; `slack_bot` is the only
  built-in that uses it). Talk to the router owners before you start.
- **Every message type.** List each type in the provider's webhook reference: text, a photo
  with a caption, a video, a document, a button tap. Write a `messages` rule for each type the
  agent answers, and test each one. Put a second type in `messages.also`, with its own match
  and text. Linq photos and WhatsApp media were dropped because only plain text was matched.
- **Record live events.** Send one real message of each type and keep the shape (keys only).
  A field the docs do not describe is `unverified` until a live event shows it. Slack marks a
  message that another app posted with `app_id`, and the bot must skip it.
- **The messaging rules.** Write down when the agent may send first and what it may send: a
  reply window, approved templates, opt-out words.
- **`owners: [app]`.** Set it, because the bridge delivers a message only to an app
  connection. Never let an unverified channel sender invoke a per-user OAuth connection.
- **Webhook replay protection.** Check whether the provider signs a timestamp (like Slack's
  `X-Slack-Request-Timestamp` with `max_age`) or only the body (like Meta's
  `X-Hub-Signature-256`). Body-only signatures rely on delivery deduplication. Record how
  replays are stopped.
- **The order of setup.** The provider checks the events URL at once, so the router must hold
  the signing secret first. Put the client and the `provider_app` before you set the URL at
  the provider. The URL is the `events_url` in the answer to the PUT. The router chose it for
  that record, so it does not end with the provider app id.
- **One provider app for each environment.** An app has one events URL, so staging and prod
  cannot share it.
