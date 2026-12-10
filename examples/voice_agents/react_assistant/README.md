# React assistant

The web half of [assistant](../assistant): Juno, the same agent, talked to from a
browser. The agent, its instructions, and the two Go programs that store it and sign the page's
Stream token are all `assistant`'s, as they are for the [Android app](https://github.com/GetStream/stream-agents-android/tree/develop/stream-agents-android-sample).
Only the page is here.

```
package.json     React and Vite over @stream-io/stream-agents (this repository's sdks/js, with
                 stream-chat 10) and @stream-io/stream-agents-react (its sdks/react), the views
connected.html   where a connector's sign-in comes back to
src/             the page
tests/           its pure parts (days, the trip components, the table tool), and the chat screen
                 and its view over a fake channel and session (fakes.ts)
```

Each conversation is the SDK's `AgentSessionState` (`@stream-io/stream-agents/chat`): it opens the session, reads its channel, and holds the question on its way, whether Juno thinks or writes, errors and Try again, and the tool calls' questions and sign-ins. `src/chatScreen.ts` makes one for each conversation picked, in an effect, and closes it when another is. A listed conversation is carried on with `sessions.attach(id, { start: false })`, so its channel shows while the router carries the session on and the state starts its socket. The page keeps only what is its own: voice mode, the tools a card brings, naming a new conversation to the list once it is used, and deleting one that was opened while its first message was written but never sent, as the Swift app does. Regenerating a reply or editing a question asks again beside the earlier version, which the router keeps; the state offers neither in an incognito chat, which keeps nothing to branch from. Answering a tool's question goes through `decideTool`, which reads the call from the loaded messages, so a question asked before a reload or on another device is answered too.
It runs on `stream-chat` 10, with React 19, Vite 8 and TypeScript 7.
That takes Node 22.18 or newer: `stream-chat` 10's own floor, above Vite 8's.

## Run it

Start the router in proxy mode, as in the [demo](../demo/README.md#run-it), so it
trusts the customer and user ids the page sends. Then store the agent and leave its backend
running, both from `assistant`, as [its README](../assistant/README.md#run-it) says:

```bash
cd examples/voice_agents/assistant
STREAM_ACCELERATION_URL=http://localhost:8080 \
STREAM_ACCELERATION_CUSTOMER_ID=examples \
go run ./configure

STREAM_API_SECRET=<the router's STREAM_API_SECRET> \
STREAM_ACCELERATION_URL=http://localhost:8080 \
STREAM_ACCELERATION_CUSTOMER_ID=examples \
go run ./backend
```

The backend listens on `:8098`, which the page reaches through Vite's dev server at `/backend`:
it answers no browser of another origin. Tell the page the Stream key in `.env.local` here, which
git ignores:

```bash
echo "VITE_STREAM_API_KEY=<the router's STREAM_API_KEY>" > .env.local
yarn install
yarn sdk:build
yarn dev
```

It is a workspace of the repository's Yarn workspace, so `yarn install` (anywhere in the
repository; Yarn runs the copy committed under `.yarn/releases`) links it to the SDK in
`sdks/js` and `sdks/react` rather than a release, and their `dist/` has to be built first:
`yarn sdk:build` builds both. `yarn sdk:dev` beside `yarn dev` rebuilds the core on every change;
after a change to `sdks/react`, run `yarn sdk:build` again. Copied out of the repository, replace
`workspace:*` with published versions of `@stream-io/stream-agents` and
`@stream-io/stream-agents-react` (not on npm yet).

and open <http://localhost:5173>. The page is served on `localhost` and nowhere else: a
connector's sign-in comes back only to the origin a conversation named, and the router takes an
`http` one only on a loopback host. `VITE_ROUTER_URL` points it at another router.

The views it uses (`MessageList`, the reply's steps, the approval and sign-in cards,
`SuggestionsView`, `AIReplyActionsView` and `MessageComposer` with its chat options) come from
`@stream-io/stream-agents-react`, voice mode's `VoiceView` from its `/voice` entry, and the
generated UI it shows from its `/a2ui` and `/openui` entries. Its stylesheet is imported once,
in `main.tsx`; the brand and the dark theme are its CSS variables and its
`str-agents__theme-dark` class, set on the page's root element (`brandTheme.ts`, `layout.ts`).
Juno's name in its words, such as "Ask Juno", is `AgentStringsProvider` (`strings.ts`).

The chat runs on the agent's own model, as a call does: which model a session runs on is the
backend's to choose, and the router refuses a device that names one. The router needs
`GOOGLE_API_KEY`, `DEEPGRAM_API_KEY` and `INWORLD_API_KEY` for a call. Web
search needs one of `EXA_API_KEY`, `TAVILY_API_KEY` or `PERPLEXITY_API_KEY`.

```bash
yarn test         # the pure parts, and the chat
yarn build        # types, then the bundle
```

## What the page shows

- **Conversations** are the router's, in a sidebar beside the chat that folds to a rail, or on a
  window narrower than 768 px in the drawer the menu button opens: `sessions.query()` lists this
  user's, `sessions.search` finds them by title, and the router titles each one as it goes. They
  are under Today, Yesterday, This week and then their month, by when they started, with who is
  signed in and a light or dark switch at the bottom, which follows the system until it is used.
  The list is read again when it is shown, when a new chat gets its session and after each
  reply. A new chat has no session until its first message is written, and one opened but never
  sent is deleted again on leaving it. One that ended carries on when it is next asked
  something. Picking one shows its messages from Stream at once, while its session comes back on
  the router, which takes a couple of seconds: a question asked meanwhile shows straight away
  and is sent when the session is ready. The open conversation is in the URL, as
  `?conversation=<id>`, so a link or a bookmark opens it again, and Back and Forward go between
  the conversations opened.
- **Chat** is Stream's views (`@stream-io/stream-agents-react`) over the conversation's
  `AgentSessionState`. `MessageList` lays it out in turns: a question moves to the top and shows at once,
  and its reply writes itself out below it, with the model's reasoning as it thinks
  (reassembled from the live updates by the SDK's `LiveReasoning`), each tool call as it runs,
  and the answer streaming in. Older messages load as you scroll up. Under a finished reply you
  can copy, share and rate it; ratings stay in the page, as the router takes none yet. The
  composer floats over the bottom of the conversation, which fades away under it, and its
  options offer Think harder, which asks with a higher `reasoning_effort`.
- **Incognito chat** is the dashed bubble at the top right of a new chat. Its session is created
  with `incognito: true`, so it has no channel, isn't listed or put in the URL, and Juno learns
  nothing from it; the state shows it from the session's socket, reasoning and tool calls
  included. Leaving it, or picking another conversation, ends it for good (`closeOnDispose`).
- **Interactive replies**: the gear in the top bar picks how Juno answers, as the iOS app's
  settings do: in text, or with interactive UI written in [A2UI](https://a2ui.org) or
  [OpenUI](https://openui.com). It is the
  agent's instructions, kept by `assistant`'s backend (`GET`/`PUT /reply-format`), so every
  app answers the same way, from the next conversation on. "Plan a weekend in Ohrid" then
  answers with a card in place of the reply's words: a map of the places with their pins
  dropping in, Juno's calendar for those days, a tab per day of place cards with their Wikipedia
  photos, and a form to change the plan. The map, the place cards and the calendar are the
  page's own components (`tripComponents.tsx`), described once for every platform in
  `assistant`'s `UIComponents.json`; the rest is the format's own: A2UI's basic catalog,
  drawn by `@stream-io/stream-agents-react/a2ui` on the official `@a2ui/web_core` and
  `@a2ui/react`, or OpenUI's chat library, drawn by `@stream-io/stream-agents-react/openui` on
  the official `@openuidev` packages. Tapping a place or sending the form is the person's next question, in their words,
  with what they did as its `uiAction`, so the agent answers with a new plan. One done while
  Juno is still answering isn't sent, and the line over the composer says so.
- **A card brings its own tool.** Ask "Where should we eat in Ohrid tonight?" for restaurant
  cards and a seat selector of a venue's tables (`assistant`'s `UIComponents.json`). The agent cannot book
  a table until a seat selector is on the screen: the card defines `reserve_table`
  (`reserveTable.ts`) and gives it to the conversation's session the first time it shows, with
  `Session.addTools`. Tapping a free table then has the agent call it, which asks first
  ("Reserve this table?") and takes only a free table from the card. Once you allow it the card
  turns into the booking: the table, the time and a confirmation code, which it keeps if the
  agent shows the same tables again. The card has done what it was for, so it takes the tool
  back with `Session.removeTool`. A second seat selector in the conversation takes the tool over
  for its own tables, swapping it with `removeTool` then `addTools`, and each card keeps its own
  booking. To see the difference, ask Juno to reserve a table before any
  seat selector is shown: it has no tool to do it with. The router's
  `GET /v1/agents/sessions/{id}/tools`, with the backend's credentials, lists `reserve_table` as
  `session` while the card's tool is given.
- **Photos** from the composer's button go with the question, shrunk to 1280 pixels across and
  inline as JPEG data URIs by `MessageComposer`, turned the way the camera held them. The question shows
  them at once; the router uploads them to the conversation's channel and writes them on the
  person's message, and the model sees them with that question's reply.
- **Voice mode** is the waveform beside the composer. It starts voice on the open conversation,
  so the agent joins its call with the chat so far, and everything said on the call lands back in
  the chat. The session's one socket stays open and runs the tools, and a tool that asks first
  asks on a card over the call. It is Stream's `VoiceView`, which joins the call and plays the
  agent: its glow moves with the agent's voice in the brand's color and with yours in red, with a
  word for what it is doing, captions, and a line under it when the agent fails on the call
  (speech recognition, model or voice), as on Android. The microphone is asked for as voice mode
  opens. Hang up, the
  close button or Escape take the agent off the call and go back to the chat.
- **The camera** button in voice mode shows Juno what the camera is pointing at, with a preview of
  it. Ask "what's this?" and the agent's `vision` skill asks for what the camera showed at that
  moment, which the session answers with the last few frames. The camera is asked for the first
  time it is turned on.
- **Tools in the page**, in `deviceTools.ts`, by the same names as on the phones:
  `get_local_context` (date, time, timezone, language), `get_location` (asks first; the
  browser's geolocation, and OpenStreetMap's Nominatim for the address, since a browser has no
  geocoder), `list_events`, `add_reminder` (asks first) and `send_email` (asks first, showing
  who it goes to). A browser has no calendar or reminders a page can read or add to, so Juno
  keeps its own in the browser (`reminders.ts`): `add_reminder` puts a reminder there, with a
  notification at its time, and `list_events` reads it. Notifications are asked for when the
  person allows the first reminder. A tool that asks first asks on its step in the reply.
  `send_email` has `assistant`'s backend send it through the router's proxy for the
  person's Gmail (`POST /gmail/send`). A seat selector card adds `reserve_table` while it
  is shown (see "A card brings its own tool" above).
- **Connect Gmail and Linear in the chat.** Every new conversation names
  `http://localhost:5173/connected.html` as its session's `return_url`. A call that waits for the
  person's account shows Stream's sign-in card on its step. Connect opens the router's sign-in
  page in a popup and hands it the token it asks for (`popupSignIn`, which the state is made
  with); the provider
  sends the popup back to `connected.html`, which tells the page how it went and closes
  (`completeConnectorSignIn`). The call
  then carries on at the router. Not now is `session.declineLogin`, which ends the call there.
  The router needs connectors on (`ROUTER_CONNECTORS_ENABLED=true` and a `ROUTER_PUBLIC_URL`).
  Linear registers its own OAuth client; Gmail needs a Google OAuth client, as
  [assistant's README](../assistant/README.md#gmail-and-linear) says.

The page is the user `juno-owner`, Alex, as the phones are, so all three list the same
conversations. To be somebody else, with conversations and connected accounts of their own, set
`VITE_USER_ID` and `VITE_USER_NAME` in `.env.local`. `assistant.ts` holds the whole
configuration: the router's and the backend's URLs, the customer id, the Stream key, the agent's
name and the user.

## What does not work yet

- **Sign-ins in a phone's conversation.** The router keeps each session's `return_url`, and a
  conversation started on a phone names the phone's own scheme, so its sign-ins go back to the
  phone and a page cannot finish one. Connect it in a conversation started here; the account then
  works everywhere. The same holds the other way round.
- **Pop-up blockers** can stop the sign-in window. The card shows the sign-in as failed, and
  Connect works once the page may open pop-ups.
- **Reminders alert only while a Juno tab is open**, and live in this browser alone.
- **Sources.** A reply lists what it read only when a shown tool's result is a citations object,
  and the built-in search answers in prose, so a searched reply never carries any.
- A sign-in is not asked for on a call, as on the phones. Connect an account in writing first.
- **Memory across conversations** is not used here, as on the phones.
