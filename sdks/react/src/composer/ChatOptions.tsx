import {
  type ChatOption,
  type ChatOptionsListProps,
  thinkHarderChatOptionWith,
  toggledChatOption,
  useMessageComposerState,
} from "@stream-io/stream-agents/react";
import { useEffect, useRef } from "react";

import { IconAIReasoning, IconImage, IconXmarkSmall } from "../icons.js";
import { cx } from "../internal/utils.js";
import { type AgentStrings, useAgentStrings } from "../strings.js";
import type { MessageComposerState } from "./MessageComposerState.js";

/** "Think harder": a way to ask with a higher `reasoningEffort`, `high` unless told otherwise. */
export const thinkHarderChatOption: (strings: AgentStrings, reasoningEffort?: string) => ChatOption =
  thinkHarderChatOptionWith(<IconAIReasoning />);

/** The ways to ask, one menu item each: the counterpart of iOS's `ChatOptionsList`. */
export const ChatOptionsList = ({ onSelect, options, selectedId }: ChatOptionsListProps) => (
  <>
    {options.map((option) => (
      <button
        aria-checked={option.id === selectedId}
        className="str-agents__chat-options__item"
        key={option.id}
        onClick={() => onSelect(option)}
        role="menuitemradio"
        type="button"
      >
        {option.icon && <span className="str-agents__chat-options__item-icon">{option.icon}</span>}
        <span className="str-agents__chat-options__item-text">
          <span className="str-agents__chat-options__item-title">{option.title}</span>
          {option.description && <span className="str-agents__chat-options__item-description">{option.description}</span>}
        </span>
      </button>
    ))}
  </>
);

/** What the `ComposerPickerView` slot renders: the menu the leading button opens. */
export type ComposerPickerParams = {
  readonly composer: MessageComposerState;
  /** Whether the menu offers to add photos. */
  readonly enableAttachments: boolean;
  /** Opens the browser's file picker for photos. */
  readonly onPickPhotos: () => void;
};

/**
 * The menu of the composer's leading button: photos, then the ways to ask. Picking a way to ask
 * again takes it back. Escape or a click outside closes it.
 */
export const MessageComposerPickerView = ({ composer, enableAttachments, onPickPhotos }: ComposerPickerParams) => {
  const strings = useAgentStrings();
  const { chatOptions, pickerShown, selectedChatOption } = useMessageComposerState(composer);
  const menu = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = menu.current;
    if (!pickerShown || !element) {
      return;
    }
    // What opened the menu, such as the leading button, which focus goes back to as it closes.
    const opener = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : undefined;
    element.querySelector<HTMLButtonElement>("button")?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        composer.setPickerShown(false);
      }
    };
    // The leading button toggles the menu itself, so a click on it is not one outside.
    const onPointer = (event: PointerEvent) => {
      const anchor = element.closest(".str-agents__chat-options");
      if (event.target instanceof Node && !anchor?.contains(event.target)) {
        composer.setPickerShown(false);
      }
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("pointerdown", onPointer);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("pointerdown", onPointer);
      // Focus left in the menu, or lost with it, would leave a keyboard user at the page's start.
      const focused = document.activeElement;
      if (opener?.isConnected && (!focused || focused === document.body || element.contains(focused))) {
        opener.focus();
      }
    };
  }, [composer, pickerShown]);
  if (!pickerShown) {
    return null;
  }
  return (
    <div aria-label={strings.chatOptions} className="str-agents__chat-options__list" ref={menu} role="menu">
      {enableAttachments && (
        <button
          className="str-agents__chat-options__item"
          onClick={() => {
            composer.setPickerShown(false);
            onPickPhotos();
          }}
          role="menuitem"
          type="button"
        >
          <span className="str-agents__chat-options__item-icon">
            <IconImage />
          </span>
          <span className="str-agents__chat-options__item-text">
            <span className="str-agents__chat-options__item-title">{strings.photos}</span>
          </span>
        </button>
      )}
      <ChatOptionsList
        onSelect={(option) => composer.selectChatOption(toggledChatOption(selectedChatOption, option))}
        options={chatOptions}
        selectedId={selectedChatOption?.id}
      />
    </div>
  );
};

export type SelectedChatOptionChipProps = {
  readonly option: ChatOption;
  readonly onRemove: () => void;
  readonly className?: string | undefined;
};

/** The way to ask the person picked, with a button that takes it back. */
export const SelectedChatOptionChip = ({ className, onRemove, option }: SelectedChatOptionChipProps) => {
  const strings = useAgentStrings();
  const title = option.shortTitle ?? option.title;
  return (
    <span className={cx("str-agents__chat-options__chip", className)}>
      {option.icon && <span className="str-agents__chat-options__chip-icon">{option.icon}</span>}
      <span className="str-agents__chat-options__chip-title">{title}</span>
      <button
        aria-label={strings.removeChatOption(title)}
        className="str-agents__chat-options__chip-remove"
        onClick={onRemove}
        type="button"
      >
        <IconXmarkSmall />
      </button>
    </span>
  );
};
