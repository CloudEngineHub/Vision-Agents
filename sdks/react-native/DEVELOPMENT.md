# Working on the React Native SDK

How the package is built, tested and released, and what it depends on. Using it is in the [README](README.md).

## Native modules

The package has five native parts:

| Name                    | Kind                         | What it does                                                                                     |
| ----------------------- | ---------------------------- | ------------------------------------------------------------------------------------------------ |
| `StreamAgentsAgent`     | Turbo module, iOS and Android | The install id (`AIClientIdentity`), kept on the device, and the system sign-in browser (`authSessionSignIn`) |
| `StreamAgentsCameraFrames` | Turbo module, iOS and Android | Samples the call's own camera for the agent; compiled in only with Stream Video's WebRTC         |
| `StreamAgentsDictation` | Turbo module, iOS and Android | Speech recognition for the composer's microphone, with the audio level                            |
| `StreamAgentsPerfText`  | Fabric component, Android     | Draws a code block's highlighted text in one native view, as fast as it streams                 |
| `StreamAgentsShimmerView` | Fabric component, iOS and Android | The sweep over a label that is still working, such as "Thinking…" or a running tool call |

Codegen names the library `StreamAgentsSpec`; the Android package is
`io.getstream.agents.reactnative`, the iOS pod `stream-agents-react-native`.

## Names on iOS and Android

The names follow iOS, as `@stream-io/stream-agents-react`'s do. The last column is what
stream-chat-react-native's AI components called each view, for an app moving over; "none" means
there is no public view of that name.

| Here                                            | iOS (`StreamAgentsUI`, `StreamAgentsVoice`) | Android (`ui`, `voice`)      | stream-chat-react-native  |
| ----------------------------------------------- | ------------------------------------------- | ---------------------------- | ------------------------- |
| `AgentSessionView`                              | `AgentSessionView`                          | `AgentSessionScreen`         | none                      |
| `AgentSessionComponentFactory`                  | `AgentSessionComponentFactory`              | `SessionComponentFactory`    | `AIConversation`'s props  |
| `MessageList`, `MessageListActions`             | the same                                    | `MessageList`                | `AIConversation`          |
| `UserMessageItem`                               | `UserMessageItem`                           | `UserMessage` slot           | `AIUserMessage`           |
| `AssistantMessageItem`, `AIMessagePartView`     | `AssistantMessageItem`, `AIMessagePartView` | `AssistantMessage` slot, `AIMessageItem` | `AIAssistantMessage`, `AIMessagePart` |
| `UnsupportedPartView`                           | `UnsupportedPartView`                       | none                         | inside `AIMessagePart`    |
| `StreamingMessageView`                          | `StreamingMessageView`                      | none                         | `StreamingMessageView`    |
| `StreamingReasoningView`, `AIThinkingView`      | `StreamingReasoningView`, `AIThinkingView`  | none                         | `AIReasoning`, `AIThinking` |
| `AITypingIndicatorView`                         | `AITypingIndicatorView`                     | none                         | `AITypingIndicatorView`   |
| `AIReplyActionsView`                            | `AIReplyActionsView`                        | `ReplyActions` slot          | `AIReplyActions`          |
| `AIBranchSwitcher`                              | `AIBranchSwitcher`                          | none                         | `AIBranchSwitcher`        |
| `AIMessageAttachmentView`                       | `AIMessageAttachmentView`                   | `Attachment` slot            | `AIMessageAttachment`     |
| `AIToolCallView`, `ToolCallsPanel`              | `AIToolCallView`, `ToolCallsPanel`          | `ToolCallsPanel`             | `AIToolCall`              |
| `ToolApprovalCard`                              | `ToolApprovalCard`                          | `ToolApprovalCard`           | `AIToolApproval`          |
| `ToolAuthorizationCard`                         | `ToolAuthorizationCard`                     | `ToolAuthorizationCard`      | `AIToolAuthorization`     |
| `SourcesRow`                                    | `SourcesRow`                                | none                         | none                      |
| `authSessionSignIn`                             | `AIWebAuthentication.signIn`                | none                         | `createAuthSessionAuthorizer` |
| `SessionErrorState`, `OfflineBanner`            | the same                                    | the same                     | none                      |
| `SuggestionsView`                               | `SuggestionsView`                           | `Suggestions`                | `AISuggestions`           |
| `MessageComposer`                               | `MessageComposer`                           | `MessageComposer`            | `ComposerView`            |
| `MessageComposerState`                          | `MessageComposerState`                      | none                         | the composer store        |
| `SpeechToTextButton`                            | `SpeechToTextButton`                        | none                         | `SpeechToTextButton`      |
| `AIMarkdown`, `AIChart`                         | none                                        | none                         | `Markdown`                |
| `AIUIHost`, `AIUIView` and the other `AIUI*`    | the same                                    | none                         | the same                  |
| `AgentThemeProvider`, `useAgentTheme`, `AgentTheme` | `AIAppearance`                          | `AgentTheme`                 | `StreamTheme`, `useTheme`, `Theme` |
| `VoiceGlow`, `VoiceWave`                        | `AIVoiceGlowView`, `AIVoiceWaveView`        | `VoiceGlow`, `VoiceWave`     | `VoiceGlow`, `VoiceWave`  |

## Dependencies

Five runtime dependencies, each for something the views draw that React Native has no API for:

| Package                    | Range (locked)     | Licence | Why                                                                                       |
| -------------------------- | ------------------ | ------- | ----------------------------------------------------------------------------------------- |
| `@legendapp/list`          | `^3.9.2` (3.9.2)   | MIT     | The message list: virtualised, with keyboard-aware scrolling and rows that keep their place |
| `@stream-io/state-store`   | `^1.4.0` (1.4.0)   | MIT     | The dictation store (`dictationStore`), as the core's stores are                            |
| `simple-markdown`          | `^0.7.3` (0.7.3)   | MIT     | A reply is Markdown; it parses it into native views                                         |
| `linkifyjs`                | `^4.4.0` (4.4.0)   | MIT     | Finds the web and email addresses a reply writes without a link                             |
| `react-syntax-highlighter` | `^16.1.0` (16.1.2) | MIT     | Highlights code blocks, one language at a time                                              |

Peers: `react` 19, `react-native` 0.80 or newer, `@stream-io/stream-agents`, `stream-chat` 9 or 10
(the conversation is kept in a Stream Chat channel), `use-sync-external-store` (which
`@stream-io/stream-agents/react` reads stores with), `react-native-reanimated`,
`react-native-gesture-handler`, `react-native-keyboard-controller`,
`react-native-safe-area-context` and `react-native-svg`. Optional peers, each needed only for
what it does: `@shopify/react-native-skia` for `/voice`, and with `victory-native` for charts
(without them a chart shows as its code); `@a2ui/web_core` for `/a2ui`; `expo-image-picker` or
`react-native-image-picker` for the composer's photos (without either it offers none);
`expo-clipboard` or `@react-native-clipboard/clipboard` for copying a reply (without either it
offers no copy); `expo-video` or `react-native-video` for video, and `expo-audio` or
`react-native-video` for audio, played in place in a reply's UI (without them each is a link that
opens where the device plays it); `expo` for the config plugin.

## Working on this package

It is part of the repository's Yarn workspace. Metro and Jest read its TypeScript source: the
build writes only the declarations, for an app's type checker. The core (`sdks/js`) is read two
ways: Jest and the typecheck read its source, an app's Metro reads its build, so a change there
reaches the example app after `yarn build` in `sdks/js`. CI bundles the example with Metro and
Hermes to catch what only the build shows.

```bash
yarn install                 # at the repository root
cd sdks/react-native
yarn typecheck
yarn test                    # Jest with @react-native/jest-preset and React Native Testing Library
yarn build                   # dist/: the declarations
```

### What lives in the core

What the web and React Native views share, and draw differently, is the core's, in
`sdks/js/src/react/` (the `@stream-io/stream-agents/react` entry) and `sdks/js/src/react/a2ui/`
(`@stream-io/stream-agents/react/a2ui`): the rows of a conversation and what its list offers,
streaming text and reasoning, tool calls and sign-ins, the generated UI's host, the composer's
state and send, voice presence, the strings both platforms show, and the A2UI runtime. This
package keeps the markup, the styling and the native glue (dictation, sign-in, the keyboard, the list's scrolling, Reanimated), and re-exports what it takes from the core
through `src/shared/<area>.ts`, so an app's imports name only this package. A change both platforms
should have goes in the core, with its test in `sdks/js/tests/`; this package's tests cover how it
draws.

Nothing here builds the native code: an app does, with `pod install` and Gradle, or an Expo
development build.

### Releasing

The **Release React Native SDK** workflow (`release-sdk-react-native.yml`) publishes to npm, run by
hand from `main` or by a release of the whole repository. It works as the JS SDK's does (see
"Releasing" in `sdks/js/README.md`), with the same rules (`release.config.mjs`) on the commits that
changed what it ships (the paths in `release.config.mjs`) or are scoped `sdk-react-native`: `feat`,
`fix` and `perf` move the patch, a breaking change the minor. A commit that changes only the core
releases only the core. Tags are `sdk-react-native-v*`, which the podspec names as its source.
`prepublishOnly` builds the declarations in `dist/`, so the core's `dist/` is built first. The
`release-sdks` skill has the one-time npm setup.
