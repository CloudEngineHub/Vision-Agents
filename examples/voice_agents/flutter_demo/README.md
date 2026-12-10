# Flutter demo

The Flutter half of [demo](../demo): the same agent, talked to by a Flutter app on
iOS and Android. The agent, its skill and its knowledge, and the two Go programs that store it and
sign the phone's Stream token, are all `demo`'s. Only the app is here.

```
pubspec.yaml   builds the app against sdks/dart as it is in this checkout
lib/           the phone half: chat, voice, and tools that run on the device
```

## Run it

Start the router and store the agent as [demo's README](../demo/README.md) says:
`docker compose up --build` from the repo root with `ROUTER_AUTH_MODE=proxy` in the repo
`.env` (that README says when it also needs `ROUTER_DEV_KEK`), then
`go run ./configure` and
`STREAM_API_SECRET=<the router's STREAM_API_SECRET> go run ./backend` in
`examples/voice_agents/demo`. The backend signs the phone's Stream token with that secret,
and does not start without it.

Then run the app on a simulator or emulator, with the `STREAM_API_KEY` the router runs with:

```bash
flutter run --dart-define=STREAM_API_KEY=<the router's STREAM_API_KEY>
```

The iOS simulator reaches your Mac's localhost, and the Android emulator reaches it as
`10.0.2.2`, so it works as it stands. On a device, add `--dart-define=ROUTER_URL=...` and
`--dart-define=BACKEND_URL=...` with your Mac's address on the network, for example
`http://192.168.1.20:8080` and `http://192.168.1.20:8099`.

The app depends on `sdks/dart/stream_agents_voice` (and `stream_agents_ui`) by path, so a change to
the SDK shows up in the app immediately without publishing it — with zero external AI or core UI
package dependencies.

The Chat tab runs on the agent's own model, as a call does: which model a session runs on is the
backend's to choose, and the router refuses a device that names one.

## What the app shows

- **Chat** is a text session: no call is joined, nothing is transcribed or spoken, and the
  replies still come through the same model with the same instructions, skills and knowledge a
  call would have had. The session is kept in a Stream Chat channel, which the router writes and
  the app shows with `stream_agents_ui`'s self-contained Material 3 UI (`AgentSessionView`):
  - `MessageList` lays the conversation out in turns. The reply streams in below the
    question without moving it, and `AIReplyActionsView` copies, shares, and rates each finished
    reply.
  - The model's reasoning shows as it thinks (`StreamingReasoningView`), reassembled from the
    live updates by `LiveReasoning`.
  - Each tool call shows as it runs (`AIToolCallView`).
  - What the agent is working on before it answers shows as `AITypingIndicatorView`.
  - `MessageComposer` asks and stops a reply, and `SuggestionsView` starts a conversation.
- The app is styled with Material 3 and `AITheme` + `VoiceTheme` in
  light and dark mode.
- **Voice** starts a session, which puts the agent on a call, and joins it over Stream Video as
  the same user, with the token `backend` signed. On Android the app asks for the microphone
  first; on iOS the system asks when the call first uses it.
  - The agent is Stream's voice glow (`VoiceGlow`). It moves with the agent's voice in
    Stream's blue and with yours in red. Who is talking comes from the call's audio levels:
    the agent first, and you only after a moment of talking and once the agent's echo has died
    away. Stream Video for Flutter has no per-frame audio level, so these are the levels the
    SFU reports, coarser than the iOS demo's meter: the glow follows the voices a little
    behind them.
  - Underneath it, a word says what the agent is doing: "Listening", "Thinking", "Working on
    refund decision", "Speaking".
  - The button at the top right picks the glow or Stream's voice wave (`VoiceWave`).
  - What is being said is captioned at the bottom, a sentence at a time: the agent's reply at
    the pace of its voice, what you said in italics once it is transcribed.
  - The call carries on while the Chat tab is shown, and ends with the hang-up button or when
    the agent leaves.
- **`lookup_order`** is a tool the model calls that runs in `lib/demo.dart`. Its data never
  leaves the phone; the agent asks, and only sees the answer. Ask about order `A-1042` or
  `A-1043`.
- **`issue_refund`** asks first. Ask for a refund on `A-1042`: once the refund skill says it is
  owed, the agent calls it, and the call waits for you.
  - In Chat the question is rendered inline on the reply's step (`ToolApprovalCard`), answered
    directly through `AgentSessionController.decideTool`.
  - On a call it is a card above the controls (`VoiceToolApprovalCard` / `ToolApprovalCard`),
    which shows the answer sending until the call moves on.
  - Choosing Refund runs the tool; choosing Not now tells the agent you declined.
