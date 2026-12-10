import { type ReactNode, useSyncExternalStore } from "react";

import { randomUUID } from "../../responses.js";

/**
 * A way to ask that the person picks for their next questions, such as "Think harder", which
 * asks with a `reasoningEffort`. It stays picked until they remove it.
 */
export type ChatOption = {
  readonly id: string;
  /** Its name in the menu, such as "Think harder". */
  readonly title: string;
  /** A line under the title in the menu, such as "Takes longer, for a more thorough answer". */
  readonly description?: string | undefined;
  /** An icon shown in the menu and on the chip. */
  readonly icon?: ReactNode | undefined;
  /** Its name on the chip once picked, such as "Think". `title` by default. */
  readonly shortTitle?: string | undefined;
  /** How hard the model thinks on a question asked with it, such as `high`. */
  readonly reasoningEffort?: string | undefined;
};

/** A question of the person's they are changing in the composer, which sending saves. */
export type ComposerEditing = {
  /** Saves the person's new text, such as by asking the question again with it. */
  readonly onSave: (text: string) => void;
};

/** What the person is writing: `MessageComposerState.getSnapshot()`. */
export type MessageComposerStateValue<A extends { id: string }> = {
  readonly text: string;
  /** The photos or files the person picked, each in the shape its platform holds them. */
  readonly attachments: readonly A[];
  /** The ways to ask the menu offers. */
  readonly chatOptions: readonly ChatOption[];
  readonly selectedChatOption: ChatOption | undefined;
  /** Whether the menu, or the sheet, of photos and chat options is open. */
  readonly pickerShown: boolean;
  /**
   * The question the person is editing, if they are. Sending saves the edit instead of asking
   * anew.
   */
  readonly editing: ComposerEditing | undefined;
};

/** Whether two lists offer the same ways to ask, but for their icons, which an app makes anew on each render. */
export const sameChatOptions = (a: readonly ChatOption[], b: readonly ChatOption[]): boolean =>
  a.length === b.length &&
  a.every((option, index) => {
    const other = b[index];
    return (
      option.id === other?.id &&
      option.title === other.title &&
      option.description === other.description &&
      option.shortTitle === other.shortTitle &&
      option.reasoningEffort === other.reasoningEffort
    );
  });

/** The way to ask once the person picks `option` while `selected` is picked: picking it again takes it back. */
export const toggledChatOption = (selected: ChatOption | undefined, option: ChatOption): ChatOption | undefined =>
  option.id === selected?.id ? undefined : option;

/**
 * What the person is writing in a `MessageComposer`: its text, the photos they picked, the way to
 * ask they chose, and the question they are editing. A composer makes its own unless handed one,
 * such as to fill it from outside or keep a draft across screens. Each view package names its own
 * attachment, `A`, and extends this class with it.
 */
export class MessageComposerState<A extends { id: string }> {
  private value: MessageComposerStateValue<A>;
  private readonly listeners = new Set<() => void>();

  constructor(initial: Partial<Pick<MessageComposerStateValue<A>, "text" | "chatOptions" | "selectedChatOption">> = {}) {
    this.value = Object.freeze({
      text: initial.text ?? "",
      attachments: [],
      chatOptions: initial.chatOptions ?? [],
      selectedChatOption: initial.selectedChatOption,
      pickerShown: false,
      editing: undefined,
    });
  }

  /** What the person is writing now. */
  getSnapshot = (): MessageComposerStateValue<A> => this.value;

  /** Calls `listener` each time it changes, until the returned function is called. */
  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  setText(text: string): void {
    this.update({ text });
  }

  /** Adds the photos or files the person picked, each given an id of its own. */
  addAttachments(attachments: Iterable<Omit<A, "id">>): void {
    const added = [...attachments].map((attachment) => Object.freeze({ ...attachment, id: randomUUID() }) as unknown as A);
    if (added.length) {
      this.update({ attachments: [...this.value.attachments, ...added] });
    }
  }

  removeAttachment(id: string): void {
    this.update({ attachments: this.value.attachments.filter((attachment) => attachment.id !== id) });
  }

  /** Picks a way to ask, or with undefined, none. */
  selectChatOption(option: ChatOption | undefined): void {
    this.update({ selectedChatOption: option, pickerShown: false });
  }

  /**
   * Offers `chatOptions`. Options equal to those offered, but for their icons, change nothing: an
   * app may write them anew on each render.
   */
  setChatOptions(chatOptions: readonly ChatOption[]): void {
    if (!sameChatOptions(chatOptions, this.value.chatOptions)) {
      this.update({ chatOptions });
    }
  }

  setPickerShown(pickerShown: boolean): void {
    this.update({ pickerShown });
  }

  /**
   * Puts the text of a question the person sent in the composer to change it: sending then calls
   * `onSave` with the new text rather than asking anew.
   */
  startEditing(text: string, onSave: (text: string) => void): void {
    this.update({ text, editing: Object.freeze({ onSave }) });
  }

  /** Stops editing a question, and empties the composer. */
  cancelEditing(): void {
    if (this.value.editing) {
      this.update({ editing: undefined, text: "" });
    }
  }

  /** Empties the composer once a question, or an edit, is sent. The way to ask stays picked. */
  clearAfterSending(): void {
    this.update({ text: "", attachments: [], editing: undefined });
  }

  /**
   * Takes out of the composer what was sent, `sent`, as it was when sending began, and keeps
   * whatever the person wrote or added since: their photos are read before a question goes.
   */
  clearSent(sent: Pick<MessageComposerStateValue<A>, "text" | "attachments">): void {
    const { text } = this.value;
    const ids = new Set(sent.attachments.map(({ id }) => id));
    this.update({
      text: text === sent.text ? "" : text.startsWith(sent.text) ? text.slice(sent.text.length).trimStart() : text,
      attachments: this.value.attachments.filter(({ id }) => !ids.has(id)),
    });
  }

  private update(change: Partial<MessageComposerStateValue<A>>): void {
    const next = { ...this.value, ...change };
    if ((Object.keys(change) as (keyof MessageComposerStateValue<A>)[]).every((key) => next[key] === this.value[key])) {
      return;
    }
    this.value = Object.freeze(next);
    this.listeners.forEach((listener) => listener());
  }
}

/** What the person is writing in `composer`, following it as it changes. */
export const useMessageComposerState = <A extends { id: string }>(
  composer: MessageComposerState<A>,
): MessageComposerStateValue<A> => useSyncExternalStore(composer.subscribe, composer.getSnapshot, composer.getSnapshot);
