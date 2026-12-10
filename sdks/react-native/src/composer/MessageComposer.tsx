import type { ImageSource } from "@stream-io/stream-agents";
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
  useMessageComposerState,
  useStateStore,
} from "@stream-io/stream-agents/react";
import { useStateStore as useDictationStore } from "@stream-io/state-store/react-bindings";
import { type ComponentType, type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Platform, Pressable, StyleSheet, Text, TextInput, type TextInputInstance, View } from "react-native";
import Animated, { FadeIn, FadeOut, LinearTransition, ZoomIn, ZoomOut } from "react-native-reanimated";

import { dictationStore, type DictationStoreState } from "../dictation/store";
import { useBottomSafeArea } from "../internal/hooks/useBottomSafeArea";
import { CircleStop } from "../internal/icons/CircleStop";
import { SendUp } from "../internal/icons/SendUp";
import { dismissKeyboard, KeyboardStickyView } from "../internal/keyboard";
import { primitives } from "../internal/tokens";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { type ComposerPickerParams, MessageComposerPickerView, SelectedChatOptionChip } from "./ChatOptions";
import { EditingMessageChip } from "./EditingMessageChip";
import { mediaPicker } from "./mediaPicker";
import { type ComposerAttachment, MessageComposerState } from "./MessageComposerState";
import { photoSources } from "./photos";
import { SelectedAttachmentsRow } from "./SelectedAttachmentsRow";
import { SpeechToTextButton } from "./SpeechToTextButton";

/** What the `LeadingComposerView` slot renders: the button before the text, which opens the sheet. */
export type LeadingComposerParams = {
  /** Opens the sheet of photos and ways to ask, once the keyboard has closed. */
  readonly onTap: () => void;
  /** Whether the sheet is open. */
  readonly expanded: boolean;
  readonly disabled: boolean;
};

/**
 * What the `ComposerInputView` slot renders: the text, with what goes in and beside it. Its
 * `trailing` shows in place of the send button while there's nothing to send.
 */
export type ComposerInputParams = CoreComposerInputParams<MessageComposerState>;

/** What the `ComposerInputTrailingView` slot renders: the control in place of the send button while there's nothing to send. */
export type ComposerInputTrailingParams = CoreComposerInputTrailingParams<MessageComposerState>;

/** What the `TrailingComposerView` slot renders: anything after the text, such as a button into voice mode. */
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

const useComposerStyles = () => {
  const { colors, composer } = useAgentTheme();

  return useMemo(() => {
    const pillHeight = composer.inputPillHeight;

    return StyleSheet.create({
      attachIcon: {
        fontSize: 32,
        textAlign: "center",
        alignSelf: "center",
        lineHeight: 32,
        color: colors.grey,
      },
      chip: { alignSelf: "stretch", paddingBottom: primitives.spacingXs },
      container: {
        paddingHorizontal: 12,
        paddingVertical: 8,
      },
      iconButton: {
        justifyContent: "center",
        alignItems: "center",
      },
      inputPill: {
        alignItems: "center",
        flexDirection: "row",
        maxHeight: pillHeight * 3,
      },
      inputPillContainer: {
        flex: 1,
        minHeight: pillHeight,
        alignItems: "center",
        justifyContent: "center",
        borderRadius: pillHeight / 2,
        backgroundColor: colors.white_smoke,
        paddingHorizontal: 14,
        paddingVertical: Platform.OS === "ios" ? 10 : 6,
        shadowColor: colors.black,
        shadowOpacity: 0.08,
        shadowOffset: { width: 0, height: 1 },
        shadowRadius: 4,
        elevation: 2,
      },
      roundButton: {
        width: pillHeight,
        height: pillHeight,
        borderRadius: pillHeight / 2,
        backgroundColor: colors.white_smoke,
        justifyContent: "center",
        alignItems: "center",
        marginRight: 8,
      },
      row: {
        flexDirection: "row",
        alignItems: "flex-end",
      },
      sendIcon: {
        width: 32,
        height: 32,
        backgroundColor: colors.black,
        borderRadius: 16,
      },
      stopGeneratingIcon: {
        width: 32,
        height: 32,
        backgroundColor: colors.transparent,
        borderRadius: 16,
      },
      textInput: {
        flex: 1,
        fontSize: primitives.typographyFontSizeMd,
        color: colors.black,
        paddingVertical: 0,
        paddingHorizontal: 0,
        marginRight: 24,
      },
      trailing: {
        justifyContent: "center",
        marginStart: 8,
        minHeight: pillHeight,
      },
    });
  }, [colors, composer.inputPillHeight]);
};

/** The button before the text: a plus that opens the sheet of photos and ways to ask. */
export const AddAttachmentsButton = ({ disabled, expanded, onTap }: LeadingComposerParams) => {
  const strings = useAgentStrings();
  const {
    composer: { attachIcon, roundButton },
  } = useAgentTheme();
  const styles = useComposerStyles();

  return (
    <Pressable
      accessibilityLabel={strings.addAttachments}
      accessibilityRole="button"
      accessibilityState={{ disabled, expanded }}
      disabled={disabled}
      onPress={onTap}
      style={[styles.roundButton, { opacity: disabled ? 0.5 : 1 }, roundButton]}
    >
      <Text style={[styles.attachIcon, attachIcon]}>+</Text>
    </Pressable>
  );
};

const recordingSelector = ({ isRecording }: DictationStoreState) => ({ isRecording });

// Stop while the agent answers; send while there's something to send and no dictation is
// listening; else `trailing`, such as the dictation button.
const ActionButton = ({
  canSend,
  isAnswering: answering,
  onSend,
  onStop,
  trailing,
}: Pick<ComposerInputParams, "isAnswering" | "onSend" | "onStop" | "trailing"> & { canSend: boolean }) => {
  const strings = useAgentStrings();
  const { isRecording } = useDictationStore(dictationStore, recordingSelector);
  const {
    colors: { black, white },
    composer: { iconButton, sendIcon, stopGeneratingIcon },
  } = useAgentTheme();
  const styles = useComposerStyles();

  if (answering) {
    return (
      <Animated.View entering={ZoomIn.duration(250)} exiting={ZoomOut.duration(250)} key={"stop-generating"}>
        <Pressable
          accessibilityLabel={strings.stopGenerating}
          accessibilityRole="button"
          onPress={onStop}
          style={[styles.iconButton, iconButton]}
          testID="stop-generating"
        >
          <View style={[styles.stopGeneratingIcon, stopGeneratingIcon]}>
            <CircleStop fill={black} size={32} />
          </View>
        </Pressable>
      </Animated.View>
    );
  }

  return canSend && !isRecording ? (
    <Animated.View entering={ZoomIn.duration(250)} exiting={ZoomOut.duration(250)} key={"send-button"}>
      <Pressable
        accessibilityLabel={strings.send}
        accessibilityRole="button"
        onPress={onSend}
        style={[styles.iconButton, iconButton]}
      >
        <View style={[styles.sendIcon, sendIcon]}>
          <SendUp pathFill={white} size={24} />
        </View>
      </Pressable>
    </Animated.View>
  ) : (
    trailing
  );
};

/**
 * Where the person writes, in a pill that grows with its lines up to three: the photos they picked
 * above the text, that they are editing a question, the way to ask they chose, and the send
 * button, which stops the agent while it answers and gives way to dictation while there's nothing
 * to send.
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
  const {
    colors: { grey_neutral },
    composer: { inputPill, inputPillContainer, textInput },
  } = useAgentTheme();
  const styles = useComposerStyles();
  const { attachments, editing, selectedChatOption, text } = useMessageComposerState(composer);
  const inputRef = useRef<TextInputInstance>(null);
  // An edit sends text only.
  const canSend = !disabled && (text.trim() !== "" || (!editing && attachments.length > 0));

  const isEditing = !!editing;
  useEffect(() => {
    if (!isEditing) return;
    if (Platform.OS === "ios") {
      inputRef.current?.setNativeProps({ text: composer.getSnapshot().text });
    }
    inputRef.current?.focus();
  }, [composer, isEditing]);

  useEffect(() => {
    if (Platform.OS === "ios" && text === "") {
      inputRef.current?.setNativeProps({ text: "" });
    }
  }, [text]);

  return (
    <Animated.View layout={LinearTransition.duration(150)} style={[styles.inputPillContainer, inputPillContainer]}>
      <SelectedAttachmentsRow attachments={attachments} onRemove={(id) => composer.removeAttachment(id)} />
      {editing ? (
        <Animated.View entering={FadeIn.duration(150)} exiting={FadeOut.duration(150)} style={styles.chip}>
          <EditingMessageChip onCancel={() => composer.cancelEditing()} />
        </Animated.View>
      ) : null}
      {selectedChatOption ? (
        <Animated.View entering={FadeIn.duration(150)} exiting={FadeOut.duration(150)} style={styles.chip}>
          <SelectedChatOptionChip onRemove={() => composer.selectChatOption(undefined)} option={selectedChatOption} />
        </Animated.View>
      ) : null}
      <View style={[styles.inputPill, inputPill]}>
        <TextInput
          accessibilityLabel={strings.composerInput}
          editable={!disabled}
          multiline
          onChangeText={(next) => composer.setText(next)}
          placeholder={placeholder}
          placeholderTextColor={grey_neutral}
          ref={inputRef}
          style={[styles.textInput, textInput]}
          underlineColorAndroid={"transparent"}
          value={text}
        />
        <ActionButton canSend={canSend} isAnswering={answering} onSend={onSend} onStop={onStop} trailing={trailing} />
      </View>
    </Animated.View>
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

/** The most photos picked from the library at once. */
const MAX_PICKED_PHOTOS = 3;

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
  /**
   * Whether the person can add photos, with the camera or from the library, where the app has
   * `react-native-image-picker` or `expo-image-picker`. True by default.
   */
  readonly enableAttachments?: boolean | undefined;
  /** Whether the person can dictate, where the app has the native dictation module. True by default. */
  readonly enableVoiceDictation?: boolean | undefined;
  /**
   * The ways to ask the sheet offers, such as `thinkHarderChatOption(strings)`. Unless given,
   * those of `composerState`, which has none of its own.
   */
  readonly chatOptions?: readonly ChatOption[] | undefined;
  readonly disabled?: boolean | undefined;
  /** Shown above the composer, riding the keyboard with it, such as suggestions to start with. */
  readonly header?: ReactNode | undefined;
  /**
   * How far above the bottom of the screen the composer sits, such as above a tab bar: it rides
   * the keyboard up by as much as the keyboard rises past that. Defaults to the bottom safe area,
   * the same as `MessageList`'s. Needs the `KeyboardProvider` of react-native-keyboard-controller
   * above it.
   */
  readonly keyboardOffset?: number | undefined;
  /** The room the sheet leaves under its content, such as the safe area's: its `bottom`. */
  readonly bottomSheetInsets?: { readonly bottom: number } | undefined;
  /**
   * The pictures a question is asked with, from the photos picked. By default each is sent
   * inline, as a data URI of the bytes the picker read at a JPEG quality of 0.7; pass your own
   * to shrink them further, such as with `expo-image-manipulator`, or to upload them. The draft
   * stays until it settles.
   */
  readonly images?: ((attachments: readonly ComposerAttachment[]) => Promise<ImageSource[]>) | undefined;
};

/**
 * Where the person writes to the agent: the counterpart of iOS's `MessageComposer`. It asks what
 * they write, trimmed, with the photos they picked and the reasoning effort of the way to ask they
 * chose, and while the agent answers its send button stops it. While the person edits a question,
 * sending saves the edit. It rides the keyboard: it needs the `KeyboardProvider` of
 * react-native-keyboard-controller above it.
 */
export const MessageComposer = ({
  bottomSheetInsets,
  chatOptions,
  composerFactory,
  composerState,
  disabled = false,
  enableAttachments = true,
  enableVoiceDictation = true,
  header,
  images = photoSources,
  keyboardOffset,
  placeholder,
  state,
}: MessageComposerProps) => {
  const strings = useAgentStrings();
  const {
    composer: { container, containerRow, trailing: trailingStyle },
  } = useAgentTheme();
  const styles = useComposerStyles();
  const [own] = useState(() => new MessageComposerState());
  const composer = composerState ?? own;
  const factory = useMemo(
    () => (composerFactory ? { ...DefaultMessageComposerFactory, ...composerFactory } : DefaultMessageComposerFactory),
    [composerFactory],
  );
  const { status } = useStateStore(state.state, statusShown);
  const answering = isAnswering(status);
  const { chatOptions: offered, editing, pickerShown } = useMessageComposerState(composer);
  const bottomSafeArea = useBottomSafeArea();
  const offset = useMemo(
    () => ({ closed: 0, opened: keyboardOffset ?? bottomSafeArea }),
    [bottomSafeArea, keyboardOffset],
  );

  useLayoutEffect(() => {
    if (chatOptions) {
      composer.setChatOptions(chatOptions);
    }
  }, [chatOptions, composer]);

  // Photos are read before they are sent. The send button is a stop button while the agent
  // answers, and saves the edit while the person edits a question.
  const send = useComposerSend(state, composer, images, disabled);

  const canPickPhotos = enableAttachments && mediaPicker !== undefined;
  const hasPicker = canPickPhotos || offered.length > 0;
  const { ComposerInputTrailingView, ComposerInputView, ComposerPickerView, LeadingComposerView, TrailingComposerView } =
    factory;
  const hasTrailing = TrailingComposerView !== DefaultMessageComposerFactory.TrailingComposerView;

  return (
    <View pointerEvents={"box-none"}>
      <KeyboardStickyView offset={offset} pointerEvents={"box-none"} testID="ai-composer-sticky">
        {/* Edge to edge, as the room around the composer is its own. */}
        {header}
        <View style={[styles.container, container]}>
          <View style={[styles.row, containerRow]}>
            {hasPicker ? (
              <LeadingComposerView
                disabled={disabled || !!editing}
                expanded={pickerShown}
                // The sheet opens once the keyboard has closed. A sheet opening over the keyboard
                // takes the focus from the composer: on Android the keyboard then closes with stray
                // events, which move the conversation following it too far, and again as the sheet
                // closes.
                onTap={() => {
                  void dismissKeyboard().then(() => composer.setPickerShown(true));
                }}
              />
            ) : null}
            <ComposerInputView
              composer={composer}
              disabled={disabled}
              isAnswering={answering}
              onSend={send}
              onStop={() => state.interrupt()}
              placeholder={placeholder ?? strings.composerPlaceholder}
              trailing={enableVoiceDictation ? <ComposerInputTrailingView composer={composer} disabled={disabled} /> : null}
            />
            {hasTrailing ? (
              <View style={[styles.trailing, trailingStyle]}>
                <TrailingComposerView composer={composer} />
              </View>
            ) : null}
          </View>
        </View>
      </KeyboardStickyView>
      {hasPicker ? (
        <ComposerPickerView
          bottomInset={bottomSheetInsets?.bottom ?? 0}
          composer={composer}
          enableAttachments={canPickPhotos}
          onPickPhotos={async () => {
            composer.addAttachments((await mediaPicker?.pickPhotos(MAX_PICKED_PHOTOS)) ?? []);
          }}
          onTakePhoto={async () => {
            composer.addAttachments((await mediaPicker?.takePhoto()) ?? []);
          }}
        />
      ) : null}
    </View>
  );
};
