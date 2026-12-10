import type { AgentSessionState } from "@stream-io/stream-agents/chat";
import {
  type ChatOption,
  type ComposerInputParams as CoreComposerInputParams,
  type ComposerInputTrailingParams as CoreComposerInputTrailingParams,
  isAnswering,
  statusShown,
  type TrailingComposerParams as CoreTrailingComposerParams,
  useComposerSend,
  useDictationDraft,
  useIsomorphicLayoutEffect,
  useMessageComposerState,
  useStateStore,
} from "@stream-io/stream-agents/react";
import {
  type ComponentType,
  type CSSProperties,
  type FormEvent,
  type KeyboardEvent,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { IconPlus, IconSend, IconStopFill } from "../icons.js";
import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";
import {
  type ComposerPickerParams,
  MessageComposerPickerView,
  SelectedChatOptionChip,
} from "./ChatOptions.js";
import { type ComposerAttachment, MessageComposerState } from "./MessageComposerState.js";
import { photoSources } from "./photos.js";
import { SelectedAttachmentsRow } from "./SelectedAttachmentsRow.js";
import { SpeechToTextButton } from "./SpeechToTextButton.js";

/** What the `LeadingComposerView` slot renders: the button before the text, which opens the picker. */
export type LeadingComposerParams = {
  /** Opens the picker, or the browser's file picker when photos are all it would offer. */
  readonly onTap: () => void;
  /** Whether the picker is open. */
  readonly expanded: boolean;
  /** Whether tapping opens the picker's menu, rather than the browser's file picker. */
  readonly opensMenu: boolean;
  readonly disabled: boolean;
};

/** What the `ComposerInputView` slot renders: the text, with what goes in and beside it. */
export type ComposerInputParams = CoreComposerInputParams<MessageComposerState>;

/** What the `ComposerInputTrailingView` slot renders: the controls at the end of the text. */
export type ComposerInputTrailingParams = CoreComposerInputTrailingParams<MessageComposerState>;

/** What the `TrailingComposerView` slot renders: anything after the text. */
export type TrailingComposerParams = CoreTrailingComposerParams<MessageComposerState>;

/**
 * The views of a `MessageComposer`, one per slot: the counterpart of iOS's
 * `MessageComposerFactory`. Pass the slots to change as `composerFactory`; the rest are
 * `DefaultMessageComposerFactory`'s.
 */
export type MessageComposerFactory = {
  readonly LeadingComposerView: ComponentType<LeadingComposerParams>;
  readonly ComposerInputView: ComponentType<ComposerInputParams>;
  readonly ComposerInputTrailingView: ComponentType<ComposerInputTrailingParams>;
  readonly TrailingComposerView: ComponentType<TrailingComposerParams>;
  readonly ComposerPickerView: ComponentType<ComposerPickerParams>;
};

/** The button before the text: a plus that opens the picker. */
export const AddAttachmentsButton = ({ disabled, expanded, onTap, opensMenu }: LeadingComposerParams) => {
  const strings = useAgentStrings();
  return (
    <button
      aria-expanded={opensMenu ? expanded : undefined}
      aria-haspopup={opensMenu ? "menu" : undefined}
      aria-label={strings.addAttachments}
      className="str-agents__message-composer__round-button"
      disabled={disabled}
      onClick={onTap}
      title={strings.addAttachments}
      type="button"
    >
      <IconPlus />
    </button>
  );
};

/** The tallest the text grows to, in pixels, before it scrolls. */
const TEXT_INPUT_MAX_HEIGHT = 200;

/** Makes a text input as tall as its lines, measured from one line so it shrinks again too. */
const fitToLines = (element: HTMLTextAreaElement) => {
  element.style.height = "auto";
  element.style.height = `${Math.min(element.scrollHeight, TEXT_INPUT_MAX_HEIGHT)}px`;
};

/**
 * Where the person writes, as tall as its lines up to a limit, with the files they picked above
 * it, the way to ask they chose, and the send button, which stops the agent while it answers.
 * Enter sends, Shift+Enter starts a new line, and Enter while an input method is still composing
 * a character does neither.
 */
export const MessageComposerInputView = ({
  composer,
  disabled,
  isAnswering: answering,
  onSend,
  onStop,
  placeholder,
  trailing,
}: ComposerInputParams) => {
  const strings = useAgentStrings();
  const { attachments, selectedChatOption, text } = useMessageComposerState(composer);
  const input = useRef<HTMLTextAreaElement>(null);
  const canSend = !disabled && (text.trim() !== "" || attachments.length > 0);

  // Sized to its lines each time the text changes, and each time its width does, which wraps
  // them differently.
  useIsomorphicLayoutEffect(() => {
    if (input.current) {
      fitToLines(input.current);
    }
  }, [text]);
  useEffect(() => {
    const element = input.current;
    if (!element || typeof ResizeObserver === "undefined") {
      return;
    }
    let width = element.clientWidth;
    const observer = new ResizeObserver(() => {
      if (element.clientWidth !== width) {
        width = element.clientWidth;
        fitToLines(element);
      }
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing) {
      return;
    }
    event.preventDefault();
    onSend();
  };

  return (
    <div className="str-agents__message-composer__input">
      <SelectedAttachmentsRow attachments={attachments} onRemove={(id) => composer.removeAttachment(id)} />
      {selectedChatOption && (
        <div className="str-agents__message-composer__chips">
          <SelectedChatOptionChip onRemove={() => composer.selectChatOption(undefined)} option={selectedChatOption} />
        </div>
      )}
      <div className="str-agents__message-composer__input-row">
        <textarea
          aria-label={strings.composerInput}
          autoComplete="off"
          className="str-agents__message-composer__text-input"
          disabled={disabled}
          name="message"
          onChange={(event) => composer.setText(event.target.value)}
          onKeyDown={onKeyDown}
          placeholder={placeholder}
          ref={input}
          rows={1}
          value={text}
        />
        {trailing}
        {answering ? (
          <button
            aria-label={strings.stopGenerating}
            className="str-agents__message-composer__round-button str-agents__message-composer__round-button--stop"
            onClick={onStop}
            title={strings.stopGenerating}
            type="button"
          >
            <IconStopFill />
          </button>
        ) : (
          <button
            aria-label={strings.send}
            className={cx(
              "str-agents__message-composer__round-button",
              "str-agents__message-composer__send",
              canSend && "str-agents__message-composer__round-button--active",
            )}
            disabled={!canSend}
            title={strings.send}
            type="submit"
          >
            <IconSend />
          </button>
        )}
      </div>
    </div>
  );
};

/** The dictation button, which adds what the person says after what they typed. */
const ComposerDictationButton = ({ composer, disabled }: ComposerInputTrailingParams) => (
  <SpeechToTextButton disabled={disabled} {...useDictationDraft(composer)} />
);

const Nothing = () => null;

// Defaults that name their views when they render: see DefaultAgentSessionComponentFactory.
/** The views a `MessageComposer` shows unless told otherwise. */
export const DefaultMessageComposerFactory: MessageComposerFactory = Object.freeze({
  LeadingComposerView: (props: LeadingComposerParams) => <AddAttachmentsButton {...props} />,
  ComposerInputView: (props: ComposerInputParams) => <MessageComposerInputView {...props} />,
  ComposerInputTrailingView: (props: ComposerInputTrailingParams) => <ComposerDictationButton {...props} />,
  TrailingComposerView: Nothing,
  ComposerPickerView: (props: ComposerPickerParams) => <MessageComposerPickerView {...props} />,
});

export type MessageComposerProps = {
  /** The conversation the person writes in. */
  readonly state: AgentSessionState;
  /**
   * What the person is writing, such as to fill it from outside or keep a draft across screens.
   * The composer keeps its own by default.
   */
  readonly composerState?: MessageComposerState | undefined;
  /** The composer's views to change. The rest are `DefaultMessageComposerFactory`'s. */
  readonly composerFactory?: Partial<MessageComposerFactory> | undefined;
  /** The hint in the empty text. `strings.composerPlaceholder` by default. */
  readonly placeholder?: string | undefined;
  /** Whether the person can add photos. True by default. */
  readonly enableAttachments?: boolean | undefined;
  /** Whether the person can dictate, where the browser can listen. True by default. */
  readonly enableVoiceDictation?: boolean | undefined;
  /**
   * The ways to ask the picker offers, such as `thinkHarderChatOption(strings)`. Unless given,
   * those of `composerState`, which has none of its own.
   */
  readonly chatOptions?: readonly ChatOption[] | undefined;
  readonly disabled?: boolean | undefined;
  readonly className?: string | undefined;
};

const filesAsPhotos = (attachments: readonly ComposerAttachment[]) => photoSources(attachments.map(({ file }) => file));

// Visually hidden but still in the page: the leading button opens it.
const hiddenFileInput: CSSProperties = {
  border: 0,
  clip: "rect(0, 0, 0, 0)",
  height: "1px",
  margin: "-1px",
  overflow: "hidden",
  padding: 0,
  position: "absolute",
  whiteSpace: "nowrap",
  width: "1px",
};

/**
 * Where the person writes to the agent: the counterpart of iOS's `MessageComposer`. It asks what
 * they write, trimmed, with the photos they picked and the reasoning effort of the way to ask they
 * chose, and while the agent answers its send button stops it.
 */
export const MessageComposer = ({
  chatOptions,
  className,
  composerFactory,
  composerState,
  disabled = false,
  enableAttachments = true,
  enableVoiceDictation = true,
  placeholder,
  state,
}: MessageComposerProps) => {
  const strings = useAgentStrings();
  const [own] = useState(() => new MessageComposerState());
  const composer = composerState ?? own;
  const factory = useMemo(
    () => (composerFactory ? { ...DefaultMessageComposerFactory, ...composerFactory } : DefaultMessageComposerFactory),
    [composerFactory],
  );
  const { status } = useStateStore(state.state, statusShown);
  const answering = isAnswering(status);
  const { chatOptions: offered, pickerShown } = useMessageComposerState(composer);
  const fileInput = useRef<HTMLInputElement>(null);

  useIsomorphicLayoutEffect(() => {
    if (chatOptions) {
      composer.setChatOptions(chatOptions);
    }
  }, [chatOptions, composer]);

  // Photos are shrunk before they are sent. Enter while the agent answers doesn't send: the send
  // button is a stop button meanwhile.
  const send = useComposerSend(state, composer, filesAsPhotos, disabled);

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    send();
  };

  const pickPhotos = () => fileInput.current?.click();
  const hasPicker = enableAttachments || offered.length > 0;
  const { ComposerInputTrailingView, ComposerInputView, ComposerPickerView, LeadingComposerView, TrailingComposerView } = factory;

  return (
    <form className={cx("str-agents__message-composer__form", className)} onSubmit={onSubmit}>
      {hasPicker && (
        <div className="str-agents__chat-options">
          <LeadingComposerView
            disabled={disabled}
            expanded={pickerShown}
            onTap={() => (offered.length ? composer.setPickerShown(!pickerShown) : pickPhotos())}
            opensMenu={offered.length > 0}
          />
          <ComposerPickerView composer={composer} enableAttachments={enableAttachments} onPickPhotos={pickPhotos} />
        </div>
      )}
      {enableAttachments && (
        <input
          accept="image/*"
          aria-hidden
          className="str-agents__message-composer__file-input"
          disabled={disabled}
          multiple
          onChange={(event) => {
            const input = event.currentTarget;
            composer.addFiles(input.files ?? []);
            // So the same file can be picked again.
            input.value = "";
          }}
          ref={fileInput}
          style={hiddenFileInput}
          tabIndex={-1}
          type="file"
        />
      )}
      <ComposerInputView
        composer={composer}
        disabled={disabled}
        isAnswering={answering}
        onSend={send}
        onStop={() => state.interrupt()}
        placeholder={placeholder ?? strings.composerPlaceholder}
        trailing={enableVoiceDictation ? <ComposerInputTrailingView composer={composer} disabled={disabled} /> : null}
      />
      <div className="str-agents__message-composer__trailing">
        <TrailingComposerView composer={composer} />
      </div>
    </form>
  );
};
