# Working on the Dart SDK

How the package is built, tested and released, and what it depends on. Using it is in the [README](README.md).

## Package areas

Inside `stream_agents_ui` and `stream_agents_voice`, internal areas are strictly separated under
`lib/src/<area>/` and checked by `test/area_boundaries_test.dart`:

| Package & Area | Role |
| --- | --- |
| `stream_agents_ui` / `chat` | Direct Stream Chat channel sync (`session.chat()`), `AIMessage`, `MessagePart`, `AISource`, `AIUIDocument`, `ComposerAttachment`, `ChatOption`, `LiveReasoning`, and `LiveUI` |
| `stream_agents_ui` / `flutter` | Flutter app-lifecycle + connectivity reconnection (`StreamAgentsFlutter.ensureInitialized()`) and `FileGuestStore` |
| `stream_agents_ui` / `state` | Unified Flutter state holders (`AgentSessionController`, `AIConversationListController`, `MessageComposerController`) |
| `stream_agents_ui` / `ui` | Self-contained Material 3 chat UI: `AgentSessionView`, `MessageList`, `MessageComposer`, `AgentSessionBuilder`, `AIMarkdownBody`, `CodeBlockView`, `AIMathView`, `StreamingMessageView`, `StreamingReasoningView`, `ToolApprovalCard`, `ToolAuthorizationCard`, `ToolCallsPanel`, `SuggestionsView`, `SourcesRow`, `SessionErrorState`, `OfflineBanner`, and `AITheme` |
| `stream_agents_voice` / `rtc` | Stream Video call lifecycle (`VoiceSession`), camera capture, smoothed speaker detection, `VoiceAgentState`, `VoicePresence`, and paced `VoiceCaptionTracker` |
| `stream_agents_voice` / `state` | Unified voice state holder (`VoiceController`) and `session.voice` (`AgentSessionVoice`) handoff |
| `stream_agents_voice` / `ui` | Drop-in voice screen (`VoiceView`), GLSL visualizers (`VoiceGlow`, `VoiceWave`), headless builder (`VoiceBuilder`), voice theming (`VoiceTheme`), and building blocks (`VoiceIndicator`, `VoiceControls`, `VoiceCameraPreview`, `VoiceCaptions`, `VoiceToolApprovalCard`) |

## Local Development

Run commands from `sdks/dart`:

```shell
# Resolve dependencies across the pub workspace
flutter pub get

# Pure-Dart core: static analysis, OpenAPI codegen freshness check, and unit tests
(cd stream_agents_core && dart analyze && dart run tool/generate.dart --check && dart test)

# Flutter text/chat package (zero WebRTC): static analysis and full widget/unit/boundary tests
(cd stream_agents_ui && flutter analyze && flutter test)

# Flutter voice package (Stream Video / WebRTC): static analysis and full widget/unit/boundary tests
(cd stream_agents_voice && flutter analyze && flutter test)
```

### Regenerating the OpenAPI Client

The OpenAPI spec at [`acceleration/api/openapi.yaml`](../../acceleration/api/openapi.yaml) is the
source of truth. Generated wire types live in `stream_agents_core/lib/src/generated/api.dart` and
are never exported directly — every public type is hand-written.

```shell
cd stream_agents_core
dart run tool/generate.dart          # regenerate
dart run tool/generate.dart --check  # verify generated output is up to date
```

### Live & Posture Integration Tests

Unit tests run offline against real loopback HTTP and WebSocket servers (no mocks). Optional live
tests in `stream_agents_core` exercise a running router and are skipped when their environment
variables are unset:

```shell
# Live session & tool-call tests against a local router
cd stream_agents_core
VISION_AGENTS_URL=http://localhost:8080 \
VISION_AGENTS_CUSTOMER_ID=examples \
VISION_AGENTS_AGENT=simple_voice_ai \
  dart test -t live

# Keyed-router client posture verification
INTEGRATION_ROUTER_URL=http://localhost:8099 \
INTEGRATION_ROUTER_KEY=vak_... \
INTEGRATION_ROUTER_SECRET=vas_... \
  dart test -t live test/keyed_router_posture_test.dart
```
