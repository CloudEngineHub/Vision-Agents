# Working on the React SDK

How the package is built, tested and released, and what it depends on. Using it is in the [README](README.md).

## Names on iOS and Android

The names follow iOS. The last column is what stream-chat-react's AI components called each
view, for an app moving over; "none" means there is no public view of that name.

| Here                                            | iOS (`StreamAgentsUI`, `StreamAgentsVoice`) | Android (`ui`, `voice`)      | stream-chat-react         |
| ----------------------------------------------- | ------------------------------------------- | ---------------------------- | ------------------------- |
| `AgentSessionView`                              | `AgentSessionView`                          | `AgentSessionScreen`         | `AIConversation`          |
| `AgentSessionComponentFactory`                  | `AgentSessionComponentFactory`              | `AgentSessionComponentFactory` | its `components` prop     |
| `MessageList`, `MessageListActions`             | the same                                    | `MessageList`                | inside `AIConversation`   |
| `UserMessageItem`                               | `UserMessageItem`                           | `UserMessage` slot           | `AIUserMessage`           |
| `AssistantMessageItem`, `AIMessagePartView`     | `AssistantMessageItem`, `AIMessagePartView` | `AssistantMessage` slot, `AIMessageItem` | `AIAssistantMessage`, `AIMessagePart` |
| `StreamingMessageView`                          | `StreamingMessageView`                      | none                         | `StreamingMessage`        |
| `StreamingReasoningView`, `AIThinkingView`      | `StreamingReasoningView`, `AIThinkingView`  | none                         | `AIReasoning`, `AIThinking` |
| `AITypingIndicatorView`                         | `AITypingIndicatorView`                     | none                         | `AITypingIndicator`       |
| `AIReplyActionsView`                            | `AIReplyActionsView`                        | `ReplyActions` slot          | `AIReplyActions`          |
| `AIMessageAttachmentView`                       | `AIMessageAttachmentView`                   | `Attachment` slot            | `AIMessageAttachment`     |
| `AIToolCallView`, `ToolCallsPanel`              | `AIToolCallView`, `ToolCallsPanel`          | `ToolCallsPanel`             | `AIToolCall`              |
| `ToolApprovalCard`                              | `ToolApprovalCard`                          | `ToolApprovalCard`           | `AIToolApprovalCard`      |
| `ToolAuthorizationCard`                         | `ToolAuthorizationCard`                     | `ToolAuthorizationCard`      | `AIToolAuthorizationCard` |
| `SourcesRow`                                    | `SourcesRow`                                | none                         | inside `AIMessageParts`   |
| `popupSignIn`, `completeConnectorSignIn`        | `AIWebAuthentication.signIn`                | none                         | `createPopupAuthorizer`, `completeConnectorSignIn` |
| `SessionErrorState`, `OfflineBanner`            | the same                                    | the same                     | none                      |
| `SuggestionsView`                               | `SuggestionsView`                           | `Suggestions`                | `AISuggestions`           |
| `MessageComposer`, `MessageComposerInputView`   | the same                                    | `MessageComposer`            | `AIMessageComposer`       |
| `MessageComposerState`                          | `MessageComposerState`                      | none                         | `createAIMessageComposerStore` |
| `MessageComposerPickerView`, `ChatOptionsList`  | `MessageComposerPickerViewOptions`, `ChatOption` | none                    | `ChatOptions`, `ChatOptionsList` |
| `SelectedAttachmentsRow`                        | none                                        | none                         | `AttachmentPreview`       |
| `SpeechToTextButton`, `useSpeechToText`         | `SpeechToTextButton`                        | none                         | `useSpeechToText`         |
| `AIMarkdown`, `AIChart`                         | none                                        | none                         | `AIMarkdown`              |
| `AIMarkdownImageUrlProvider`                    | `aiMarkdownImageLoading`                    | none                         | none                      |
| `AIUIHost`, `AIUIView` and the other `AIUI*`    | the same                                    | none                         | the same                  |
| `VoiceView`, `VoiceViewFactory`                 | `VoiceView`, `VoiceViewFactory`             | `VoiceScreen`, `VoiceComponentFactory` | none                      |
| `VoiceIndicator`, `VoiceCaptions`, `VoiceControls`, `VoiceToolApprovalCard` | the same | the same              | none                      |
| `VoiceGlow`, `VoiceWave`                        | `VoiceGlow`, `VoiceWave`                    | `VoiceGlow`, `VoiceWave`     | `VoiceGlow`, `VoiceWave`  |

## Dependencies

Four runtime dependencies, each for something the views draw that the browser has no API for:

| Package                    | Range (locked) | Maintainer                   | Licence | Size, minified and gzipped | Why                                                                                   |
| -------------------------- | -------------- | ---------------------------- | ------- | -------------------------- | ------------------------------------------------------------------------------------- |
| `react-markdown`           | `^10.1.0` (10.1.0) | unified collective (remarkjs) | MIT | 56 kB with `remark-gfm`    | A reply is Markdown; it renders it to React elements without `dangerouslySetInnerHTML` |
| `remark-gfm`               | `^4.0.1` (4.0.1)   | unified collective (remarkjs) | MIT | (in the line above)       | Tables, task lists and strikethrough, which models write and plain Markdown lacks      |
| `react-syntax-highlighter` | `^16.1.0` (16.1.2) | react-syntax-highlighter org  | MIT | 16 kB, then each language | Highlights code blocks; loaded on the first code block, one language at a time         |
| `chart.js`                 | `^4.5.1` (4.6.2)   | Chart.js org                  | MIT | 78 kB                     | Draws the charts a reply can hold (`AIChart`); loaded on the first chart               |

Sizes are of what the package imports, bundled with React left out.

Both lazy ones are split out of the main bundle, so a conversation with no code and no chart
never downloads them. A link or an image a reply names opens only when it is `http`, `https` or,
for an attachment, `blob` or an image, audio or video `data:` URL: that check is the package's
own, with no sanitiser dependency. An image in a reply's Markdown loads only when `AIMarkdownImageUrlProvider` allows it (see the
[README](README.md)).

Peers: `react` and `react-dom` 18 or newer, `@stream-io/stream-agents`, `stream-chat` 9 or 10
(the conversation is kept in a Stream Chat channel) and `use-sync-external-store` (which
`@stream-io/stream-agents/react` reads stores with). Optional peers, each needed only by its
entry: `@stream-io/video-client` for `/voice`; `@openuidev/react-lang`, `@openuidev/react-ui`
and `zod` 4.2 or newer for `/openui`, with `zustand`, a peer of `@openuidev/react-ui`; `@a2ui/web_core` and
`@a2ui/react` for `/a2ui`.

## Working on this package

It is part of the repository's Yarn workspace, and builds against `sdks/js/dist`:

```bash
yarn install                 # at the repository root
yarn sdk:build               # build @stream-io/stream-agents, then this package
cd sdks/react
yarn typecheck
yarn test                    # vitest and happy-dom
yarn build                   # dist/: one module per source file, the types, and styles.css
```

### What lives in the core

What the web and React Native views share, and draw differently, is the core's, in
`sdks/js/src/react/` (the `@stream-io/stream-agents/react` entry) and `sdks/js/src/react/a2ui/`
(`@stream-io/stream-agents/react/a2ui`): the rows of a conversation and what its list offers,
streaming text and reasoning, tool calls and sign-ins, the generated UI's host, the composer's
state and send, voice presence, the strings both platforms show, and the A2UI runtime. This
package keeps the markup, the styling and the DOM glue (the speech recogniser, popups, the clipboard, scroll), and re-exports what it takes from the core
through `src/shared/<area>.ts`, so an app's imports name only this package. A change both platforms
should have goes in the core, with its test in `sdks/js/tests/`; this package's tests cover how it
draws.

The stylesheet is `src/styles/*.css`, joined in name order into `dist/styles.css`.
`00-tokens.css` and `10-components.css` were converted once from stream-chat-react 15.1.0's and
are edited by hand from here on. A test checks that every custom property the stylesheet reads
is defined, but those the voice views set as they animate.

### Releasing

The **Release React SDK** workflow (`release-sdk-react.yml`) publishes to npm, run by hand from
`main` or by a release of the whole repository. It works as the JS SDK's does (see "Releasing" in
`sdks/js/README.md`), with the same rules (`release.config.mjs`) on the commits that changed what it
ships (`src`, `package.json`) or are scoped `sdk-react`: `feat`, `fix` and `perf` move the patch, a
breaking change the minor. A commit that changes only the core releases only the core. Tags are
`sdk-react-v*`. `prepublishOnly` builds `dist/`, so the core's `dist/` is built first. The
`release-sdks` skill has the one-time npm setup.
