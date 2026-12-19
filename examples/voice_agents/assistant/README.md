# Assistant

Juno, a personal assistant in the shape of the Grok and Meta AI apps: conversations kept in a
sidebar, a chat that shows its thinking and its steps, a voice mode you switch into and back
out of, tools that run on the phone for the things only the phone knows, and the person's own
Gmail and Linear, connected in the chat the first time the agent needs them. This directory is
the agent and its backend. It is talked to from Android in [the Android sample](https://github.com/GetStream/stream-agents-android/tree/develop/stream-agents-android-sample)
and from Flutter in [the Flutter sample](https://github.com/GetStream/stream-agents-flutter/tree/main/examples/flutter_assistant). The iOS app is the Swift SDK's demo app, in
[GetStream/stream-agents-swift](https://github.com/GetStream/stream-agents-swift/tree/main/DemoApp),
which keeps a copy of this agent and backend of its own.

```
agent.yaml           what runs the agent: models, voice, search, greeting
instructions.md      what the agent is told
configure/main.go    the backend half that runs once: syncs this directory to the router
backend/main.go      the backend half that stays up: Stream tokens, sending from Gmail, and how
                     the agent answers
UIComponents.json    the apps' own components, described once for every platform
a2ui/                how the agent writes interactive UI in A2UI, generated from UIComponents.json
openui/              the same in OpenUI
```

## Run it

Start the router in proxy mode, as in the [demo](../demo/README.md#run-it), so it trusts the
customer and user ids the phone sends.

Store the agent:

```bash
cd examples/voice_agents/assistant
STREAM_ACCELERATION_URL=http://localhost:8080 \
STREAM_ACCELERATION_CUSTOMER_ID=examples \
go run ./configure
```

`configure` syncs the directory with the Go SDK, then patches on `visible_tools` and `skills`,
which `agent.yaml` has no field for: the first shows a step for the phone's own tools on a reply,
and the second adds `vision`, which looks through the phone's camera on a call. It leaves the
agent answering in Markdown, until an app's settings choose [interactive UI](#interactive-ui).

Leave the backend running. It signs the Stream token the phone is its user with, as the demo's
does, does what only a server may with the person's Gmail connection: send a mail through it,
and changes what the agent is told when an app's settings choose how it answers.

```bash
STREAM_API_SECRET=<the router's STREAM_API_SECRET> \
STREAM_ACCELERATION_URL=http://localhost:8080 \
STREAM_ACCELERATION_CUSTOMER_ID=examples \
go run ./backend
```

It listens on `:8098`, beside the demo's on `:8099`.

Each app names its own scheme as the `return_url` of a conversation, so a sign-in comes back to
it (see [Gmail and Linear](#gmail-and-linear)). The router accepts a `return_url` from a phone only
when the app policy lists it. List it once from the backend, before the first conversation: call
updateAppPolicy (`PUT /v1/policies/app`) as a server-side caller, with the scheme and path your app
sends in `allowed_return_urls`, for example `com.example.app:/connected`. Add one entry for each
app. This call replaces the whole app policy. Without the entry, the router refuses each new
conversation of the app with a 400 `validation_failed` on `return_url`. If you remove the entry
later, a conversation that continues loses its `return_url`, and its sign-ins go back to the
dashboard.

Then run one of the apps, as its README says.

The router needs `GOOGLE_API_KEY` for the agent's model, and `DEEPGRAM_API_KEY` and
`INWORLD_API_KEY` for a call. Web search needs one of `EXA_API_KEY`, `TAVILY_API_KEY` or
`PERPLEXITY_API_KEY`; without one the agent is never offered the tool, and only the router's
log says so.

## Gmail and Linear

The agent binds `gmail` and `linear` as each person's own (`connectors:` in `agent.yaml`).
Ask "what are my most important Linear tickets?" before Linear is connected, and the agent's
Linear call waits for you to sign in. Its step in the reply asks you to connect Linear, with
Connect and Not now.

Connect opens the router's sign-in page, with the handoff token in its fragment. You sign in at
Linear, the router stores the grant, and it hands the sign-in back to the app's own scheme. Every
new conversation names that scheme as its session's `return_url`. The router takes one only in
reverse domain form (RFC 8252 section 7.1), and only when the app policy lists it (see [Run it](#run-it)). The call that waited then carries on in the same reply, on
your own account, and the agent answers with the list. Later conversations use the account with
no sign-in.

Not now ends the call without it, and the agent says so. A sign-in refused at Linear, or one not
finished within ten minutes, ends it the same way, and stopping the reply ends it too.

The credentials stay sealed in the router, and the apps never see them. Every connector signs in
this way, Gmail included. The router writes the sign-in on the call's `ai_tool_call` step
(`awaiting_authorization`, with an `authorization`), which the apps show with Connect and Not now.

The agent grants Gmail's tools that search, read and draft, and a draft waits for the person's
approval (`require_approval` in `agent.yaml`). Gmail can send mail, so the router refuses a config
that grants a Gmail tool that does more than read without `require_approval`. Sending is
`send_email`, a tool on the phone that asks first and has the backend post to Gmail's REST API
through the router's proxy for the same connection. Asked to send before Gmail is connected, it
tells the agent to call a Gmail tool first, which asks for the sign-in.

To try the sign-in again, delete the person's connection in the Volt dashboard, under Library ›
Connectors › Connections, or with `DELETE /v1/agents/connections/{id}`.

What it takes, once, besides the router's `ROUTER_CONNECTORS_ENABLED=true`, `ROUTER_DEV_KEK`
and `ROUTER_PUBLIC_URL=http://localhost:8080` in the repo-root `.env` (restart the router after
a change), and `go run ./configure` again, which binds both:

- Linear needs nothing more, since its MCP server registers the router's client by itself
  (dynamic client registration).
- Gmail needs a Google OAuth client. In a Google Cloud project, enable
  `gmail.googleapis.com` and `gmailmcp.googleapis.com`, and enroll the project in the
  [Workspace Developer Preview](https://developers.google.com/workspace/preview), which the
  Gmail MCP server is part of. Set up the consent screen with the `gmail.readonly` and
  `gmail.compose` scopes, then create a client of type Web application, marked for an
  AI-powered agent, with `http://localhost:8080/v1/agents/connectors/oauth/callback` as an
  authorized redirect URI. Set it as the app's own with
  `PUT /v1/agents/connectors/gmail/oauth-client`. Without one, the agent says Gmail cannot be
  connected here.

## Interactive UI

Each app's settings choose how the agent answers: in Markdown, or with interactive UI in A2UI
or OpenUI. The backend keeps the choice as the agent's UI instructions (`GET` and
`PUT /reply-format`), apart from `instructions.md`, so an app has nothing to switch: it has a
renderer for each format, and a reply shows whichever UI it carries. A conversation keeps the
instructions it started with, so the next new one is the first to answer the new way, and
earlier replies keep theirs.

With A2UI or OpenUI chosen, ask "Plan a weekend in Ohrid" and the reply is UI rather than text: a
map of the places, the person's own calendar for those days, a tab per day with each place's photo
and summary, a form to change the pace and the interests, and follow-ups. The model writes it
after one sentence saying what it shows: as [A2UI](https://github.com/a2ui-project/a2ui) 1.0
messages in a ```` ```ui:a2ui@1.0 ```` block, or in [OpenUI](https://github.com/thesysdev/openui)
Lang in an ```` ```openui-lang ```` block. The router keeps that sentence as the message's text,
which push notifications show, and moves the block into the message's `custom.ai_ui` with its
format, which the apps show in place of the text.

Tapping a place, a pin, a follow-up or the form's button asks the agent again: the person's
message says what they did in words, such as "Update the plan", and carries the action, with
the form's values, as `custom.ai_ui_action`. The model is told it after their words.

Ask "Where should we eat in Ohrid tonight?" for the other kind of card: a `RestaurantCard` per
venue, an `AvailabilityGauge` of how full the first one is and a `SeatSelector` of its tables.
In the Flutter and web apps, the seat selector gives the conversation's session `reserve_table`
while it shows, so the agent can book a table only once one is on the screen.

The map, the place cards, the calendar and the restaurant cards are each app's own views,
described once in `UIComponents.json`, and both formats place them. They load what they show
themselves, such as the photos from Wikipedia, which the agent never sees. The agent learns
them with the format, from `a2ui/instructions.md` or `openui/instructions.md`, which the
backend stores as the agent's UI instructions. Each `prompt.json` picks the components the
agent may use and says when to write UI.

Both `instructions.md` files are written from `UIComponents.json` and the `prompt.json` files with
the Swift SDK's renderers, `StreamAgentsA2UI` and `StreamAgentsOpenUI`, by `DemoApp/prompts` in
[GetStream/stream-agents-swift](https://github.com/GetStream/stream-agents-swift), which keeps
copies of these files. After changing one, change the copy there, regenerate, and bring both
`instructions.md` files back here. A Go SDK test (`agents/ui_test.go` in GetStream/stream-agents-go) holds its copy of
`a2ui/instructions.md` to the catalog the Go SDK compiles for the same components: change that
copy too. Choose
the format again in an app's settings after regenerating.

## What does not work yet

- **Sources.** A reply lists what it read in `support_message.sources` only when a shown
  tool's result is a citations object, and the built-in search answers in prose, so a searched
  reply never carries any.
- A sign-in is not asked for on a call. A call's words are written by its transcript, so there
  is no reply to show it on, and an account not connected yet is not available by voice.
  Connect it in writing first.
- A conversation from before `return_url` has none, so its sign-ins go back to the dashboard.
  Start a new chat.
- **Memory across conversations** needs `MEM0_API_KEY` on the router and a `memory` on the
  session.
