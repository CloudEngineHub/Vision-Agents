import { useRef } from "react";

import type { MessageComposerState } from "./state.js";

/** Why dictation stopped short: the recognizer's error code, such as `not-allowed` or `NO_PERMISSION`. */
export type SpeechToTextError = string;

/** `heard` after what the person had typed, `draft`, a space between them. */
export const afterDraft = (draft: string, heard: string): string =>
  draft.trim() === "" ? heard : /\s$/.test(draft) ? draft + heard : `${draft} ${heard}`;

/**
 * The `onStart` and `onTranscript` of a dictation button that writes into `composer`, after what
 * the person typed. Each transcript is all that was heard since dictation began, so it replaces
 * only what the last one wrote: the text as dictation began is kept until it starts again.
 */
export function useDictationDraft<A extends { id: string }>(
  composer: MessageComposerState<A>,
): { readonly onStart: () => void; readonly onTranscript: (heard: string) => void } {
  const draft = useRef("");
  return {
    onStart: () => {
      draft.current = composer.getSnapshot().text;
    },
    onTranscript: (heard) => composer.setText(afterDraft(draft.current, heard)),
  };
}
