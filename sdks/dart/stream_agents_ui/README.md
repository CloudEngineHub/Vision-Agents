# Official Flutter SDK for Stream Agents

> Add AI chat agents to your Flutter app in minutes — powered by unified Flutter state
> controllers, drop-in Material widgets, headless builders, and Stream Chat persistence, with zero
> WebRTC native dependencies.

[![Pub](https://img.shields.io/pub/v/stream_agents_ui.svg)](https://pub.dev/packages/stream_agents_ui)

**Quick Links**

- [Register](https://dashboard.getstream.io/signup/) to get a Stream API key
- [Agent Skills](https://getstream.io/agent-skills/) to build with Stream from your AI coding agent
- [`stream_agents_voice`](https://pub.dev/packages/stream_agents_voice) for real-time voice calls and camera vision over Stream Video
- [`stream_agents_core`](https://pub.dev/packages/stream_agents_core) for pure-Dart CLI, server, and headless apps

---

## Quickstart

Add `stream_agents_ui` to your `pubspec.yaml`:

```yaml
dependencies:
  stream_agents_ui: ^0.9.0
```

> [!TIP]
> Need real-time voice or camera calls? Depend on `stream_agents_voice` instead — it re-exports
> everything from `stream_agents_ui` and adds `session.voice`, `VoiceController`, `VoiceView`,
> `VoiceGlow`, `VoiceWave`, `VoiceTheme`, and `VoiceSession`.

Initialize the Flutter platform hooks, configure `StreamAgents`, create an `AgentSessionController`,
and drop `AgentSessionView` straight into a plain `MaterialApp`:

```dart
import 'package:flutter/material.dart';
import 'package:stream_agents_ui/stream_agents_ui.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  StreamAgentsFlutter.ensureInitialized();

  final agents = StreamAgents(
    apiKey: 'your_api_key',
    user: const StreamUser(id: 'jlahey', name: 'Jim Lahey'),
    token: () => yourBackend.agentToken(),
  );
  final session = AgentSessionController(agents: agents, agent: 'support');

  runApp(
    MaterialApp(
      home: Scaffold(
        appBar: AppBar(title: const Text('Support')),
        body: AgentSessionView(
          controller: session,
          suggestions: const ['Where is order A-1042?', 'I need a refund'],
        ),
      ),
    ),
  );
}
```

> [!TIP]
> Omit `agent:` on `AgentSessionController(agents: agents)` to use your app's default agent. When
> disposing a screen-owned controller, call `session.dispose()` and `await agents.dispose()` on
> teardown (see [`example/main.dart`](example/main.dart) for a complete `StatefulWidget` example).

### Platform setup

A text-only conversation requires no extra permissions and pulls in no WebRTC binaries or Android
foreground-service permissions. For voice calls and camera vision, install `stream_agents_voice`
and see its README for microphone/camera permissions.

---

## Custom UI & State Layer

Every drop-in widget in `stream_agents_ui` is a thin layer over Flutter `ChangeNotifier` /
`ValueListenable` state holders. You can customize individual slots, theme the built-in views, or
build a completely bespoke UI without ever wiring raw WebSockets, Stream Chat channels, or timers.

### `AgentSessionController`

`AgentSessionController` owns the full lifecycle of a conversation and exposes reactive
`ValueListenable`s (`messages`, `pendingMessage`, `status`, `activity`, `hasOlderMessages`,
`isLoadingOlderMessages`, `ratings`, `toolApprovalStates`, `toolAuthorizationStates`) and `composer`
(`MessageComposerController`) synchronously on frame 1 — with zero external UI kit dependencies:

- **Eager mode** (`lazy: false`, default): opens the session on construction (set `autoOpen: false`
  to defer until `open()` is called explicitly).
- **Lazy mode** (`lazy: true`): waits until the user starts drafting in `composer`, sends a
  message, triggers `sendUIAction`, or starts `voice`. If closed/disposed unused, any pre-opened
  session is automatically deleted so empty chats never pollute history.
- **Progressive attach** (`sessionId: existingId`): attaches with `start: false` so Stream Chat
  message history renders immediately while the live session socket opens in parallel. Pass
  `closeOnDispose: false` when the user should be able to come back to the conversation later, so
  `close()` / `dispose()` calls `session.detach()` instead of ending the session on the router.
- **Chat → Voice handoff**: add `stream_agents_voice` to get `session.voice` (`VoiceController`)
  attached to the same session, keeping one socket, one transcript, and one tool approval flow
  across modes.

```dart
final session = AgentSessionController(
  agents: agents,
  agent: 'support',
  lazy: true,
  options: SessionOptions(
    tools: [lookupOrder],
    returnUrl: 'com.example.app:/connected',
  ),
  onSignIn: (url) => launchOAuthBrowser(url),
  onRate: (reply, rating) => analytics.trackRating(reply.id, rating),
  requestBuilder: (request) => AgentRequestOptions(
    reasoningEffort: request.chatOption?.id == 'deep' ? 'high' : null,
  ),
);

// Trigger an interactive generated UI action once the agent is idle:
await session.sendUIAction(action);
```

Granular `ValueListenable`s on `AgentSessionController`:
`activeSessionId`, `isOpening`, `isConnected`, `isReconnecting`, `error`, and `pendingApprovals`
(plus `canSend`, `open()`, `retryOpen()`, `send(...)`, `stop()`, `close()`, and `dispose()`).

### Voice Calls (`stream_agents_voice`)

Real-time WebRTC voice calls and camera vision live in the companion
[`stream_agents_voice`](https://pub.dev/packages/stream_agents_voice) package (which re-exports
`stream_agents_ui`), providing `session.voice`, `VoiceController`, `VoiceView`, `VoiceGlow`,
`VoiceWave`, `VoiceBuilder`, `VoiceCameraPreview`, `VoiceCaptions`, `VoiceToolApprovalCard`,
`VoiceTheme`, and `VoiceSession`.

### `AIConversationListController`

Build conversation history drawers and search screens with race-safe debounced search, cursor
pagination, optimistic delete with automatic rollback on failure, and pin/rename mutations:

```dart
final history = AIConversationListController(
  sessions: agents.agent('support').sessions,
  sort: const [SessionSort.pinned, SessionSort.lastMessageAt()],
  pageSize: 25,
);

await history.reload();
history.setQuery('refund'); // debounced; reloads immediately when cleared
if (history.hasMore) await history.loadMore();

await history.pin(sessionRecord);
await history.unpin(sessionRecord);
await history.rename(sessionRecord, 'Order A-1042 Refund');
await history.delete(sessionRecord); // optimistic removal with automatic rollback on error
```

### Headless Builder

Build completely custom UIs with immutable snapshots (`AgentSessionSnapshot`):

```dart
AgentSessionBuilder(
  controller: session,
  builder: (context, snapshot, _) => Text('${snapshot.messages.length} messages'),
);
```

### Slot Overrides, Building Blocks & Theming

`AgentSessionView` is 100% self-contained Material 3 — it works inside any plain `MaterialApp` with zero
theme wrappers or forced native plugins, and lets you override individual regions without rewriting
the screen:

- **`AgentSessionView` slots**: `topBarBuilder`, `emptyBuilder`, `connectingBuilder`,
  `connectionFailedBuilder`, `headerBuilder`, `footerBuilder`, `errorBuilder`, `messageListBuilder`, `messageComposerBuilder`,
  `reconnectingBuilder`, `uiBuilder`, `fenceBuilder`, `mathBuilder`, `onPickAttachments`,
  `onDictate`, `onShare`, plus `suggestions`, `suggestionsBuilder`, `showToolCalls`,
  `backgroundColor`, `onAttachmentTap`, and `onTapLink`.
- **Composable widgets**: assemble custom screens from `MessageList`, `MessageComposer`,
  `UserMessageItem`, `AssistantMessageItem`, `AIMarkdownBody`, `CodeBlockView`, `AIMathView`,
  `StreamingMessageView`, `StreamingReasoningView`, `ToolApprovalCard`, `ToolAuthorizationCard`,
  `ToolCallsPanel`, `AIReplyActionsView`, `SourcesRow`, `SuggestionsView`,
  `AITypingIndicatorView`, `OfflineBanner`, and `SessionErrorState`.
- **Zero-network previews & tests**: instantiate `AgentSessionController.preview(...)` to drive any
  chat widget in Flutter `@Preview` entries and widget tests without a backend.
- **Unified theming (`AITheme`)**: register `AITheme` inside `ThemeData.extensions` or call
  `AITheme.light()` / `.dark()` / `.brand(primary: ...)` with `.toThemeData()` to configure
  Material 3 and `AITheme` in one place:

```dart
MaterialApp(
  theme: AITheme.brand(
    primary: const Color(0xFF005FFF),
  ).toThemeData(),
  darkTheme: AITheme.brand(
    primary: const Color(0xFF4586FF),
    brightness: Brightness.dark,
  ).toThemeData(),
  home: myHome,
);
```

---

## Client Tools & Approvals

Declare device-side tools with strongly typed JSON decoding (`AgentTool.typed<T>` and
`AgentTool.typedWithPictures<T>`), optional user confirmation prompts (`ToolApproval`), error
redaction (`onToolError`), and automatic IANA timezone resolution (`defaultTimezone`):

```dart
class OrderLookup {
  OrderLookup.fromJson(Map<String, Object?> json) : orderId = json['order_id']! as String;
  final String orderId;
}

final lookupOrder = AgentTool.typed<OrderLookup>(
  name: 'lookup_order',
  description: "Look up one of the caller's orders by order number.",
  parameters: AgentTool.strings({'order_id': 'The order number'}, required: ['order_id']),
  displayTitle: 'Checking order status',
  executor: ToolExecutor.client,
  approval: const ToolApproval(
    title: 'Look up your order?',
    message: 'Shares order details from this device with the assistant.',
    allowTitle: 'Allow',
    declineTitle: 'Not now',
  ),
  fromJson: OrderLookup.fromJson,
  run: (args) async => orders.find(args.orderId),
);

final inspectReceipt = AgentTool.typedWithPictures<OrderLookup>(
  name: 'inspect_receipt',
  description: 'Capture and send a photo of the paper receipt.',
  parameters: AgentTool.strings({'order_id': 'The order number'}, required: ['order_id']),
  fromJson: OrderLookup.fromJson,
  run: (args) async => ToolOutput(
    text: 'Receipt for ${args.orderId}',
    images: [AgentImage(await camera.captureJpegDataUri())],
  ),
);

final agents = StreamAgents(
  apiKey: 'your_api_key',
  user: const StreamUser(id: 'jlahey', name: 'Jim Lahey'),
  token: () => yourBackend.agentToken(),
  // Redact internal exceptions before they reach the LLM or transcript:
  onToolError: (call, error) => 'Could not run ${call.name}. Please try again.',
  // Automatically attach the device's IANA timezone (e.g., via flutter_timezone):
  defaultTimezone: () => FlutterTimezone.getLocalTimezone(),
);
```

The agent's `agent.yaml` names each tool in a tool group and defines it with the same description, arguments and approval:

```yaml
tools:
  - name: device
    tools: [lookup_order, inspect_receipt]
    definitions:
      - name: lookup_order
        description: Look up one of the caller's orders by order number.
        display_title: Checking order status
        parameters:
          type: object
          properties:
            order_id: {type: string, description: The order number}
          required: [order_id]
        approval:
          title: Look up your order?
          message: Shares order details from this device with the assistant.
          allow_title: Allow
          decline_title: Not now
      - name: inspect_receipt
        description: Capture and send a photo of the paper receipt.
        parameters:
          type: object
          properties:
            order_id: {type: string, description: The order number}
          required: [order_id]
```

Inside a tool's `run` callback, check `AgentTool.isCancelled` or pass `AgentTool.cancelled` to an
abortable HTTP request to stop work early if the user interrupts or the call times out.

---

## Guest Sessions & Persistence

Let unauthenticated users start talking immediately and keep the same guest identity (and history)
across launches with `GuestStore`:

```dart
final store = FileGuestStore('${appDocsDir.path}/stream_guest.json');
final guest = await agents.guestUser(
  options: const GuestOptions(name: 'Ada'),
  store: store,
);
agents.setGuest(guest);

// Sign the guest out and clear stored credentials:
await agents.forgetGuest(store);
```

- `FileGuestStore` performs atomic UTF-8 file writes on `dart:io` platforms (and is safely stubbed
  on web). Use `MemoryGuestStore` for ephemeral or in-memory sessions.
- **Production mobile security:** a `GuestStore` persists both the guest token and its one-time
  refresh secret. For production iOS/Android apps, back `GuestStore` with a platform keystore such
  as `flutter_secure_storage` using `guestStorageKey`:

```dart
final class SecureGuestStore implements GuestStore {
  SecureGuestStore(this.storage);
  final FlutterSecureStorage storage;

  @override
  Future<String?> read() => storage.read(key: guestStorageKey);

  @override
  Future<void> write(String value) => storage.write(key: guestStorageKey, value: value);

  @override
  Future<void> clear() => storage.delete(key: guestStorageKey);
}
```

---

## Sharing Existing Stream Clients & Lower-Level Integration

`StreamAgents` lazily creates and shares one `StreamChatClient` per signed-in user across all
sessions. If your app already manages its own client, hand it over:

```dart
agents.useChat(yourStreamChatClient);
```

Host-owned clients are never disconnected by the SDK. Call `await agents.dispose()` when tearing
down `StreamAgents` to disconnect SDK-managed Stream clients and close its HTTP client.

If you are integrating directly with `stream_chat` without `AgentSessionController`, lower-level
primitives remain exported: `session.chat()`, `LiveReasoning`, and `LiveUI`. For Stream Video
(`agents.useVideo` and `VoiceSession`), install `stream_agents_voice`.

---

## Headless / Pure-Dart Core

`package:stream_agents_ui/stream_agents_ui.dart` re-exports everything from
[`stream_agents_core`](https://pub.dev/packages/stream_agents_core). For CLI tools, Dart servers,
background isolates, or non-UI workflows, depend directly on `stream_agents_core` (zero Flutter
dependencies) and drive sessions via `responses.create(...)`:

```dart
import 'package:stream_agents_core/stream_agents_core.dart';

final agents = StreamAgents(
  apiKey: 'your_api_key',
  user: const StreamUser(id: 'cli-user'),
  token: () => yourBackend.agentToken(),
);

final session = await agents.agent('support').chat();
await session.responses.create('What are your opening hours?');

await for (final conversation in session.conversation.stream) {
  if (conversation.turns.isNotEmpty) {
    print(conversation.turns.last.text);
  }
  if (conversation.state is Idle && conversation.turns.length >= 2) break;
}

await session.close();
await agents.dispose();
```

---

## License

Apache License 2.0. See [LICENSE](LICENSE).
