import type { ReactNode } from "react";

import type { MessageComposerState } from "./state.js";

/**
 * What the `ComposerInputView` slot renders: the text, with what goes in and beside it. `Composer`
 * is the view package's own `MessageComposerState`.
 */
export type ComposerInputParams<Composer extends MessageComposerState<{ id: string }>> = {
  readonly composer: Composer;
  readonly placeholder: string;
  readonly disabled: boolean;
  /** Whether the agent is answering, while which the send button stops it instead. */
  readonly isAnswering: boolean;
  /** Asks what the person wrote. It sends nothing while it is blank or the agent is answering. */
  readonly onSend: () => void;
  /** Stops the answer under way. */
  readonly onStop: () => void;
  /** What `ComposerInputTrailingView` renders, such as the dictation button. */
  readonly trailing: ReactNode;
};

/** What the `ComposerInputTrailingView` slot renders: the controls at the end of the text, such as dictation. */
export type ComposerInputTrailingParams<Composer extends MessageComposerState<{ id: string }>> = {
  readonly composer: Composer;
  readonly disabled: boolean;
};

/** What the `TrailingComposerView` slot renders: anything after the text, such as a button into voice mode. */
export type TrailingComposerParams<Composer extends MessageComposerState<{ id: string }>> = {
  readonly composer: Composer;
};

export type SuggestionsViewProps = {
  /** Starters for a conversation, such as "What's on my calendar today?". */
  readonly suggestions: readonly string[];
  /** Called with the suggestion the person picked, such as to ask it. */
  readonly onSuggestionTap: (suggestion: string) => void;
};
