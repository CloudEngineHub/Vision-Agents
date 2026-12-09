# Stream Agents Flutter SDK

<p align="center">
  <a href="https://pub.dev/packages/stream_agents_voice"><img src="https://img.shields.io/pub/v/stream_agents_voice.svg" alt="pub" /></a>
  <a href="https://dart.dev"><img src="https://img.shields.io/badge/Dart-3.12%2B-0175c2" alt="Dart 3.12+" /></a>
  <a href="https://flutter.dev"><img src="https://img.shields.io/badge/Flutter-3.44%2B-02569b" alt="Flutter 3.44+" /></a>
</p>

The official Flutter SDK for [Stream Agents](https://getstream.io/agents/docs/). Build AI chat, voice and vision into a Flutter app: use the drop-in widgets, or build your own on the same state.

## Quick Links

- [Quickstart](https://getstream.io/agents/docs/quickstart/?client=flutter&server=go-golang): build an agent and connect a Flutter app to it
- [Documentation](https://getstream.io/agents/docs/): agents, sessions, tools, connectors and auth
- [State](https://getstream.io/agents/docs/state/?client=flutter): a custom UI on `AgentSessionController` and `VoiceController`
- [UI and theming](https://getstream.io/agents/docs/ui/?client=flutter): `AITheme`, the slot builders and generative UI
- Sample apps: [`flutter_assistant`](../../examples/voice_agents/flutter_assistant), a complete assistant, and [`flutter_demo`](../../examples/voice_agents/flutter_demo), a compact chat and voice demo with tools on the phone
- [`stream-flutter` agent skill](https://getstream.io/agent-skills/docs/skills/stream-flutter/): teaches Claude Code, Cursor or Codex to build with this SDK. Add it with `getstream skills stream-flutter`, or start from [getstream.io/SKILL.md](https://getstream.io/SKILL.md)
- [MCP server](https://getstream.io/cli/docs/mcp/): gives your coding agent access to your Stream apps

## Requirements

Dart 3.12 and Flutter 3.44 or later. Runs on iOS, Android, web and desktop.

## Packages

Each package re-exports the ones below it.

| Package | What it provides |
| --- | --- |
| [`stream_agents_voice`](stream_agents_voice) | Real-time voice and camera over Stream Video: `VoiceController` (`session.voice`), `VoiceView`, `VoiceGlow`, `VoiceWave`. Re-exports `stream_agents_ui`. |
| [`stream_agents_ui`](stream_agents_ui) | Drop-in Material 3 chat: `AgentSessionView`, `MessageList`, `MessageComposer`, reasoning, tool call and approval cards, `AITheme`, and `AgentSessionController`. No WebRTC. |
| [`stream_agents_core`](stream_agents_core) | The client (`StreamAgents`), sessions, tools (`AgentTool`) and the conversation state, in pure Dart: no Flutter, so it runs in a CLI, on a server or in tests. |

## Installation

```yaml
dependencies:
  stream_agents_ui: ^0.9.0
  # Only for real-time voice. Leave it out for chat with no WebRTC.
  stream_agents_voice: ^0.9.0
```

For voice, declare the microphone and camera: `NSMicrophoneUsageDescription` and `NSCameraUsageDescription` in `Info.plist`, and `RECORD_AUDIO`, `MODIFY_AUDIO_SETTINGS`, `CAMERA`, `BLUETOOTH_CONNECT`, `INTERNET` and `ACCESS_NETWORK_STATE` in the Android manifest.

## Quickstart

### 1. Sign in

Create `StreamAgents` with your Stream API key and set the user. In development, return a token from `getstream token jlahey --ttl 2h`. In production, fetch it from your backend; the function is called again when the token expires.

```dart
import 'package:flutter/widgets.dart';
import 'package:stream_agents_ui/stream_agents_ui.dart';

final agents = StreamAgents(apiKey: 'your_api_key');

/// Call once at startup: reconnects the session on app lifecycle and network changes.
void setUpAgents() {
  WidgetsFlutterBinding.ensureInitialized();
  StreamAgentsFlutter.ensureInitialized();
}

void signIn() {
  agents.setUser(const StreamUser(id: 'jlahey'), token: () async => 'your_user_token');
}
```

### 2. Show a chat screen

`AgentSessionController` opens a session with the agent and holds the conversation: messages streaming in, reasoning, tool calls. `AgentSessionView` shows it:

```dart
import 'package:flutter/material.dart';

void main() {
  setUpAgents();
  signIn(); // Call this when the user signs in
  runApp(
    MaterialApp(
      theme: AITheme.light().toThemeData(),
      darkTheme: AITheme.dark().toThemeData(),
      home: const AgentChatScreen(),
    ),
  );
}

class AgentChatScreen extends StatefulWidget {
  const AgentChatScreen({super.key});

  @override
  State<AgentChatScreen> createState() => _AgentChatScreenState();
}

class _AgentChatScreenState extends State<AgentChatScreen> {
  late final _session = AgentSessionController(agents: agents, agent: 'my-agent');

  @override
  void dispose() {
    _session.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Agent')),
    body: AgentSessionView(controller: _session, suggestions: const ['What can you help with?']),
  );
}
```

### 3. Add real-time voice

`_session.voice` is a call on the same session, so chat and voice share one transcript. Pass `onVoicePressed` to show the composer's voice button, and open `VoiceView` from it:

```dart
import 'dart:async'; // for unawaited
import 'package:stream_agents_voice/stream_agents_voice.dart';

// In _AgentChatScreenState
void _openVoice() {
  unawaited(
    Navigator.of(context)
        .push<void>(
          MaterialPageRoute(
            builder: (route) => Scaffold(
              body: VoiceView(
                voice: _session.voice,
                autoStart: true,
                onClose: () => Navigator.pop(route),
              ),
            ),
          ),
        )
        .whenComplete(_session.voice.leave),
  );
}

@override
Widget build(BuildContext context) => Scaffold(
  appBar: AppBar(title: const Text('Agent')),
  body: AgentSessionView(controller: _session, onVoicePressed: _openVoice),
);
```

On Android, ask for the microphone in `onRequestPermission`, such as with `permission_handler`; iOS asks by itself when the call starts.

### 4. Run tools on the phone

A tool you register in the app runs on the device, so it can use what only the phone knows. The agent only sees what the tool returns:

```dart
final lookupOrder = AgentTool(
  name: 'lookup_order',
  description: "Look up one of the user's orders by order number.",
  parameters: AgentTool.strings({'order_id': 'The order number'}, required: ['order_id']),
  displayTitle: 'Looking up your order',
  run: (arguments) async => orders.find('${arguments['order_id'] ?? ''}'),
);

// In _AgentChatScreenState
late final _session = AgentSessionController(
  agents: agents,
  agent: 'my-agent',
  options: SessionOptions(tools: [lookupOrder]),
);
```

The agent's `agent.yaml` names the tool in a tool group and defines it with the same description and arguments:

```yaml
tools:
  - name: device
    tools: [lookup_order]
    definitions:
      - name: lookup_order
        description: Look up one of the user's orders by order number.
        display_title: Looking up your order
        parameters:
          type: object
          properties:
            order_id: {type: string, description: The order number}
          required: [order_id]
```

Pass `approval` to have the person allow each call before it runs. See [Client-side tools](https://getstream.io/agents/docs/tool-calling-and-dispatch/?client=flutter#client-side-tools).

## What else is in the box

- **Custom UI at any depth.** Theme the widgets with `AITheme.brand(primary: ...)` and `VoiceTheme`, replace single slots with `topBarBuilder`, `emptyBuilder`, `messageComposerBuilder` and `errorBuilder`, or build your own with `AgentSessionBuilder` and `VoiceBuilder`.
- **Attachments and dictation in the composer** come from your app: pass `onPickAttachments` and `onDictate`, so the package forces no permission plugins on you.
- **Conversation history.** List past conversations with `AIConversationListController`, query, search, pin and fork sessions, and keep a guest with `FileGuestStore` until they sign up.
- **One sign-in.** The user and token from `setUser` also sign in to Stream Chat and Stream Video; hand over clients your app already has with `useChat` and `useVideo`.

The app only does what a device may: the agent's config, minting user tokens and moving a guest's history onto an account are your backend's, through a server SDK or the Stream CLI.

## Development

From `sdks/dart`:

```shell
flutter pub get
(cd stream_agents_ui && flutter analyze && flutter test)
```

The package areas, the other checks, regenerating the client and the live tests are in [DEVELOPMENT.md](DEVELOPMENT.md).
