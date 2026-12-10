// What the React views share for the composer: its state, how it sends, its chat options, the
// size photos go at, and dictation into the draft. The engines that listen stay per platform.
export { type SpeechToTextError, useDictationDraft } from "./dictation.js";
export { type ChatOptionsListProps, thinkHarderChatOptionWith } from "./options.js";
export type {
  ComposerInputParams,
  ComposerInputTrailingParams,
  SuggestionsViewProps,
  TrailingComposerParams,
} from "./params.js";
export { fitWithin, LONGEST_PHOTO_SIDE, PHOTO_QUALITY } from "./photos.js";
export { statusShown, useComposerSend } from "./send.js";
export {
  type ChatOption,
  type ComposerEditing,
  MessageComposerState,
  type MessageComposerStateValue,
  toggledChatOption,
  useMessageComposerState,
} from "./state.js";
