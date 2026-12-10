# React Native assistant

The React Native half of [assistant](../assistant): Juno, the same agent, talked to
from an Expo app on iOS and Android. The agent, its instructions, and the two Go programs that
store it and sign the phone's Stream token are all `assistant`'s. Only the app is here. The
other apps are [the Android sample](https://github.com/GetStream/stream-agents-android/tree/develop/stream-agents-android-sample), [flutter_assistant](../flutter_assistant)
and, in a browser, [react_assistant](../react_assistant).

```
app/          the screens, with expo-router
agent/        the router: sessions, the conversation over AgentSessionState, the phone's tools, photos
contexts/     AppContext: the open conversation, made when it is picked and left for another
screens/      the chat and the drawer of conversations
components/   voice mode, and the generated UI's own components
tests/        Jest tests of agent/
```

## Run it

Start the router in proxy mode, as in the [demo](../demo/README.md#run-it), so it
trusts the customer and user ids the phone sends. Then store the agent and leave its backend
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

Copy `.env.example` to `.env.local`, which git ignores, and set `EXPO_PUBLIC_STREAM_API_KEY` to
the router's `STREAM_API_KEY`. The app reaches the router on `http://localhost:8080` and the
backend on `http://localhost:8098`. On Android, `adb reverse` hands the phone's localhost on to
the Mac's:

```bash
adb reverse tcp:8080 tcp:8080
adb reverse tcp:8098 tcp:8098
```

Then build and run the app. `expo run` generates the native `ios` and `android` folders, which
git ignores:

```bash
cd examples/voice_agents/react_native_assistant
yarn install
yarn sdk:build
yarn expo run:ios      # or: yarn expo run:android
```

It is a workspace of the repository's Yarn workspace, so `yarn install` (anywhere in the
repository; Yarn runs the copy committed under `.yarn/releases`) links it to the SDK in
`sdks/js` and its views in `sdks/react-native` rather than releases, and `dist/` has to be built
first: `yarn sdk:build`, or `yarn sdk:dev` beside `yarn start` to rebuild on every SDK change.
Metro reads the views from their TypeScript source; `yarn sdk:build` builds the types
`yarn typecheck` reads. Copied out of the repository, replace `workspace:*` with published
versions of `@stream-io/stream-agents` and `@stream-io/stream-agents-react-native`. The app's own packages are not hoisted to the
repository root (`installConfig` in `package.json`), so it keeps its own `node_modules` as a
standalone Expo app would, and `metro.config.js` and `tsconfig.json` resolve what the SDK
imports to the app's copies.

`yarn test` runs the tests and `yarn typecheck` checks the types.

To run it against a local checkout of the chat SDK, start Metro with `STREAM_CHAT_RN_DIR` set to
that checkout: `STREAM_CHAT_RN_DIR=~/Projects/stream-chat-react-native yarn expo start`. Metro then
reads `stream-chat-expo` and `stream-chat-react-native-core` from its source, and SDK changes
reload in the app. Native changes to the SDK still need an install and a rebuild.

The chat runs on the agent's own model, as a call does: which model a session runs on is the
backend's to choose, and the router refuses a device that names one. The chat's views come from
`@stream-io/stream-agents-react-native`, whose native code (dictation) and Expo config plugin
(`app.json`) come with it. `stream-chat-expo` is still the Stream Chat client and its providers.

On iOS, if the app crashes at launch in `dyld` with a missing symbol, reinstall the pods without
Expo's precompiled modules: `cd ios && EXPO_USE_PRECOMPILED_MODULES=0 pod install`, then build
again.

## How it works

The app talks to the router through
[`@stream-io/stream-agents`](../../../sdks/js) (`agent/`).

- Each conversation is a router session, kept in an `agent` channel. The drawer lists the user's
  `agent` channels. `+` starts a new session, and one that is never asked anything is deleted
  when you leave it.
- The chat is `MessageList` and `MessageComposer` from `@stream-io/stream-agents-react-native`,
  over the SDK's `AgentSessionState` (`@stream-io/stream-agents/chat`), which `agent/conversation.ts`
  makes for each conversation and `contexts/AppContext.tsx` makes and closes as another is picked.
  It watches the channel, loads older pages, keeps each reply's full reasoning from its live
  updates, and follows what the agent is doing on the session's socket. Any reply can be
  regenerated and any question edited: the router keeps the earlier versions, and a ‹ i/n ›
  switcher under each shows them.
- Asking goes through the session, not the chat composer. The router writes the question and the
  streamed reply into the channel, the reply's steps as `ai_reasoning` and `ai_tool_call`
  attachments, and titles the conversation itself. Photos go as data URIs, and "Think harder" as
  a high reasoning effort. The phone's tool, `get_local_context` (`agent/deviceTools.ts`), is
  declared on the session, which runs it.
- The keyboard is handled by the SDK's views through `react-native-keyboard-controller`; the
  app only wraps itself in `KeyboardProvider`. The starters and the voice button sit in the
  composer's `header`, so they ride the keyboard.
- Voice mode (`components/VoiceMode`) is a call with the agent on the conversation's own session,
  as in the Swift, Android and Flutter samples: `VoiceState.forSession` puts the agent on the
  session's call with everything said so far, and what is said on the call is written into the
  same channel, so the chat shows it once voice mode closes. The SDK's `VoiceView` asks for the
  microphone, plays the call on the speaker through `@stream-io/video-react-native-sdk`, and
  shows the glow, the captions, the tools the agent calls and a tool's question. ✕ hangs up and
  goes back to the chat, and so does the agent leaving the call.
