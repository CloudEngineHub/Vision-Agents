# Stream Agents React Native SDK

<p align="center">
  <a href="https://www.npmjs.com/package/@stream-io/stream-agents-react-native"><img src="https://img.shields.io/npm/v/@stream-io/stream-agents-react-native" alt="npm" /></a>
  <a href="https://reactnative.dev"><img src="https://img.shields.io/badge/React%20Native-0.80%2B-61dafb" alt="React Native 0.80+" /></a>
  <a href="https://docs.expo.dev/develop/development-builds/introduction/"><img src="https://img.shields.io/badge/Expo-dev%20build-000020" alt="Expo development build" /></a>
</p>

The official React Native SDK for [Stream Agents](https://getstream.io/agents/docs/). Build AI chat into an iOS and Android app: use the drop-in views, or build your own on the same state.

## Quick Links

- [Quickstart](https://getstream.io/agents/docs/quickstart/?client=react-native&server=go-golang): build an agent and connect a React Native app to it
- [Documentation](https://getstream.io/agents/docs/): agents, sessions, tools, connectors and auth
- [State](https://getstream.io/agents/docs/state/?client=react-native): a custom UI on `AgentSessionState`
- [UI and theming](https://getstream.io/agents/docs/ui/?client=react-native): themes, strings, component factories and generative UI
- [`react_native_assistant`](https://github.com/GetStream/Agents/tree/main/examples/voice_agents/react_native_assistant): a complete sample app, with a list of conversations, generated UI and voice mode
- [`stream-react-native` agent skill](https://getstream.io/agent-skills/docs/skills/stream-react-native/): teaches Claude Code, Cursor or Codex to build with this SDK. Add it with `getstream skills stream-react-native`, or start from [getstream.io/SKILL.md](https://getstream.io/SKILL.md)
- [MCP server](https://getstream.io/cli/docs/mcp/): gives your coding agent access to your Stream apps

## Requirements

React 19 and React Native 0.80 or later, and `stream-chat` 9 or 10. The package has native code, so an Expo app needs a development build: Expo Go can't run it.

## Packages

| Package | What it provides |
| --- | --- |
| `@stream-io/stream-agents` | The client (`Client`), sessions, tools (`Tools`), and the conversation state (`AgentSessionState` in `/chat`). No UI. |
| `@stream-io/stream-agents-react-native` | Drop-in views: `AgentSessionView`, `MessageList`, `MessageComposer` with dictation, reasoning, tool call and approval cards, and connector sign-in in the system browser. |
| `@stream-io/stream-agents-react-native/voice` | A voice call with the agent, `VoiceView`, and its visuals, `VoiceGlow` and `VoiceWave`. Needs `@shopify/react-native-skia`, and `@stream-io/video-react-native-sdk` for the call. |
| `@stream-io/stream-agents-react-native/a2ui` | Renders the interactive UI an agent writes in A2UI. Needs `@a2ui/web_core`. |

## Installation

```bash
npx expo install @stream-io/stream-agents @stream-io/stream-agents-react-native stream-chat \
  use-sync-external-store react-native-reanimated react-native-worklets react-native-gesture-handler \
  react-native-keyboard-controller react-native-safe-area-context react-native-svg \
  expo-image-picker expo-clipboard @react-native-community/netinfo
```

`expo-image-picker` lets the composer attach photos, `expo-clipboard` lets a reply be copied, and `@react-native-community/netinfo` lets the conversation say the device is offline; leave any out to go without. Without NetInfo a lost network shows only as reconnecting, unless the app says where its network is read from with `setNetworkSource`. `npx expo install` adds the package's config plugin to `app.json` (check that `plugins` lists `@stream-io/stream-agents-react-native`). It turns on dictation, with the iOS usage texts and the Android permission it needs. Run the app with `npx expo run:ios` or `npx expo run:android`.

In a React Native app without Expo, install with npm, use `react-native-image-picker` and `@react-native-clipboard/clipboard` in place of the Expo modules, and then:

- Add `react-native-worklets/plugin` last in `babel.config.js`, and run `pod install` in `ios/`.
- For dictation, put `$StreamAgentsEnableDictation = true` above `use_native_modules!` in the Podfile, add `NSMicrophoneUsageDescription` and `NSSpeechRecognitionUsageDescription` to `Info.plist`, and add `RECORD_AUDIO` to the Android manifest. iOS stops the app if a usage text is missing.
- For the composer's camera, add `NSCameraUsageDescription` and `CAMERA`.
- An app that React Native 0.88+ builds with Swift Package Manager (`npx react-native spm`) links the package without CocoaPods. The Podfile switch doesn't apply there: turn dictation on with `"stream-agents": { "enableDictation": true }` in the app's `package.json` (CocoaPods reads it too), and reset Xcode's package caches after changing it.

## Quickstart

### 1. Sign in

Create a `Client` with your Stream API key and set the user. In development, paste a token from `getstream token jlahey --ttl 2h`. In production, pass a function that fetches the token from your backend; it is called again before the token expires.

```ts
import { Client } from "@stream-io/stream-agents";

export const api = new Client({ apiKey: "your_api_key" });

export async function signIn() {
  await api.setUser("jlahey", "your_user_token");
}
```

### 2. Show a chat

`useAgentSessionState` opens a session with the agent and closes it when the component unmounts. `AgentSessionView` shows it: messages streaming in, reasoning, tool calls and the composer. The app's root needs `GestureHandlerRootView`, so code blocks and tables scroll sideways, and `KeyboardProvider`, so the composer rides the keyboard:

```tsx
import { useEffect, useState } from "react";
import { GestureHandlerRootView } from "react-native-gesture-handler";
import { KeyboardProvider } from "react-native-keyboard-controller";
import { SafeAreaProvider, SafeAreaView } from "react-native-safe-area-context";
import { AgentSessionView, useAgentSessionState } from "@stream-io/stream-agents-react-native";

function Chat() {
  const state = useAgentSessionState(api.agent("my-agent"));
  if (!state) return null;
  return <AgentSessionView state={state} suggestions={["What can you help with?"]} />;
}

export default function App() {
  const [signedIn, setSignedIn] = useState(false);
  useEffect(() => { signIn().then(() => setSignedIn(true), console.error); }, []);

  return (
    <GestureHandlerRootView style={{ flex: 1 }}>
      <SafeAreaProvider>
        <KeyboardProvider>
          <SafeAreaView style={{ flex: 1 }}>{signedIn ? <Chat /> : null}</SafeAreaView>
        </KeyboardProvider>
      </SafeAreaProvider>
    </GestureHandlerRootView>
  );
}
```

To carry on an earlier conversation, pass its id: `useAgentSessionState(agent, { sessionId })`.

### 3. Add real-time voice

The call goes through Stream's React Native video SDK. Install it and its WebRTC, and add both config plugins to `app.json` (`"@stream-io/video-react-native-sdk"` and `["@config-plugins/react-native-webrtc", { "microphonePermission": "…" }]`):

```bash
npx expo install @stream-io/video-react-native-sdk @stream-io/video-client @stream-io/react-native-webrtc \
  @config-plugins/react-native-webrtc @react-native-community/netinfo @shopify/react-native-skia
```

`VoiceState.forSession(state)` carries the chat's conversation on over a call, so chat and voice share one transcript. `VoiceView` asks for the microphone, plays the call on the speaker, and shows the agent, the captions, the tools it calls and a tool's question:

```tsx
import "@stream-io/video-react-native-sdk"; // Sets WebRTC up, before the call's code.
import { useState } from "react";
import { Button } from "react-native";
import { VoiceState } from "@stream-io/stream-agents/video";
import { VoiceView } from "@stream-io/stream-agents-react-native/voice";

export function ChatWithVoice() {
  const state = useAgentSessionState(api.agent("my-agent"));
  const [talking, setTalking] = useState(false);
  if (!state) return null;

  if (talking) {
    return <VoiceView autoStart voice={VoiceState.forSession(state)} onHangUp={() => setTalking(false)} />;
  }
  return (
    <>
      <Button onPress={() => setTalking(true)} title="Talk" />
      <AgentSessionView state={state} />
    </>
  );
}
```

For a call without a chat, use `VoiceState.create(() => VoiceSession.start(api.agent("my-agent")))`. `viewFactory` swaps any of the view's parts, such as `TopBar` for a way back to the chat.

`VoiceGlow` and `VoiceWave` draw a voice agent as it listens, thinks and speaks on their own too, such as while the person dictates:

```tsx
import { useDictationAudioLevel } from "@stream-io/stream-agents-react-native";
import { VoiceGlow } from "@stream-io/stream-agents-react-native/voice";

function Listening() {
  const level = useDictationAudioLevel();
  return <VoiceGlow audioLevel={level} state="listening" style={{ height: 240, width: 240 }} />;
}
```

### 4. Run tools on the phone

A tool you register in the app runs on the device, so it can use what only the phone knows. The agent only sees what the tool returns. Its parameters here are a zod schema (`npm install zod`); a JSON Schema object works too:

```tsx
import { Tools } from "@stream-io/stream-agents";
import { z } from "zod";

const tools = new Tools().register({
  name: "lookup_order",
  description: "Look up one of the user's orders by order number.",
  parameters: z.object({ order_id: z.string().describe("The order number") }),
  displayTitle: "Looking up your order",
  run: async ({ order_id }) => orders.find(order_id),
});

const state = useAgentSessionState(api.agent("my-agent"), { tools });
```

Pass `approval` to have the person allow each call before it runs. See [Client-side tools](https://getstream.io/agents/docs/tool-calling-and-dispatch/?client=react-native#client-side-tools).

## What else is in the box

- **Custom UI at any depth.** Theme the views with `AgentThemeProvider`, translate them with `AgentStringsProvider`, replace single slots with `componentFactory`, or build your own views on `AgentSessionState`.
- **Connector sign-ins** open in the system's sign-in browser with `authSessionSignIn()`. See [Each user's account](https://getstream.io/agents/docs/connectors/each-user-account/?client=react-native).
- **Charts in replies** draw with `@shopify/react-native-skia` and `victory-native` 42; without them a chart shows as its code.
- **Video and audio in a reply's UI** play in place with `expo-video` or `react-native-video`, and `expo-audio` or `react-native-video`; without them each is a link that opens where the device plays it.
- **Conversation history.** Query, search, pin, rename and fork sessions, and keep a guest's history before they sign up.

The app only does what a device may: the agent's config, minting user tokens and moving a guest's history onto an account are your backend's, through a server SDK or the Stream CLI.

## Development

From the repository root:

```bash
yarn install
cd sdks/react-native && yarn test
```

The native modules, dependencies, the iOS and Android names of each view, and releasing are in [DEVELOPMENT.md](https://github.com/GetStream/Agents/blob/main/sdks/react-native/DEVELOPMENT.md).
