import {
  type ChatOption,
  type ChatOptionsListProps,
  thinkHarderChatOptionWith,
  toggledChatOption,
  useMessageComposerState,
} from "@stream-io/stream-agents/react";
import { type ComponentType, useCallback, useState } from "react";
import { Pressable, ScrollView, StyleSheet, Text, View } from "react-native";

import { useAIIcons } from "../icons";
import { Camera } from "../internal/icons/Camera";
import { Close } from "../internal/icons/Close";
import { Picture } from "../internal/icons/Picture";
import { primitives } from "../internal/tokens";
import { type AgentStrings, useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { BottomSheet } from "./BottomSheet";
import type { MessageComposerState } from "./MessageComposerState";

// The bulb of "Think harder", in the colour of the chip it shows on.
const ThinkHarderIcon = () => {
  const { Reasoning } = useAIIcons();
  const { chatOptions, colors } = useAgentTheme();
  return <Reasoning color={chatOptions?.chipText ?? colors.accent_blue} size={20} />;
};

/** "Think harder": a way to ask with a higher `reasoningEffort`, `high` unless told otherwise. */
export const thinkHarderChatOption: (strings: AgentStrings, reasoningEffort?: string) => ChatOption =
  thinkHarderChatOptionWith(<ThinkHarderIcon />);

/**
 * The items of the chat options menu, one per option, each with its icon, title and description:
 * the counterpart of iOS's `ChatOptionsList`. `MessageComposer` shows them in its sheet, under
 * the camera and photos.
 */
export const ChatOptionsList = ({ onSelect, options, selectedId }: ChatOptionsListProps) => {
  const { chatOptions: theme } = useAgentTheme();

  return (
    <View style={[styles.list, theme?.list]}>
      {options.map((option) => (
        <Pressable
          accessibilityRole="radio"
          accessibilityState={{ checked: option.id === selectedId }}
          key={option.id}
          onPress={() => onSelect(option)}
          style={({ pressed }) => [styles.item, { opacity: pressed ? 0.7 : 1 }, theme?.item]}
        >
          {option.icon ? <View style={[styles.itemIcon, theme?.itemIcon]}>{option.icon}</View> : null}
          <View style={styles.itemText}>
            <Text style={[styles.itemTitle, { color: theme?.titleText }, theme?.itemTitle]}>{option.title}</Text>
            {option.description ? (
              <Text style={[styles.itemDescription, { color: theme?.descriptionText }, theme?.itemDescription]}>
                {option.description}
              </Text>
            ) : null}
          </View>
        </Pressable>
      ))}
    </View>
  );
};

/** What the `ComposerPickerView` slot renders: the sheet the leading button opens. */
export type ComposerPickerParams = {
  readonly composer: MessageComposerState;
  /** Whether the sheet offers photos: the camera and the library. */
  readonly enableAttachments: boolean;
  /** Opens the photo library, and adds what the person picks. Settles once it has closed. */
  readonly onPickPhotos: () => Promise<void>;
  /** Opens the camera, and adds the photo the person takes. Settles once it has closed. */
  readonly onTakePhoto: () => Promise<void>;
  /** The room under the sheet's content, such as the bottom safe area. */
  readonly bottomInset: number;
};

type QuickActionButtonProps = {
  label: string;
  Icon: ComponentType;
  onPress: () => void;
};

const QuickActionButton = ({ Icon, label, onPress }: QuickActionButtonProps) => {
  const {
    colors,
    sheet: { quickAction, quickActionLabel },
  } = useAgentTheme();

  return (
    <Pressable
      accessibilityRole="button"
      onPress={onPress}
      style={({ pressed }) => [
        styles.quickAction,
        { backgroundColor: colors.white_smoke },
        quickAction,
        pressed && styles.pressedView,
      ]}
    >
      <Icon />
      <Text style={[styles.quickActionLabel, { color: colors.black }, quickActionLabel]}>{label}</Text>
    </Pressable>
  );
};

/**
 * The sheet of the composer's leading button: the camera and photos, then the ways to ask.
 * Picking a way to ask again takes it back. A tap outside or a drag down closes it.
 */
export const MessageComposerPickerView = ({
  bottomInset,
  composer,
  enableAttachments,
  onPickPhotos,
  onTakePhoto,
}: ComposerPickerParams) => {
  const strings = useAgentStrings();
  const {
    colors,
    sheet: { contentContainer, divider, quickActionsCard },
  } = useAgentTheme();
  const { chatOptions, pickerShown, selectedChatOption } = useMessageComposerState(composer);
  // As tall as what it shows, once that is measured.
  const [height, setHeight] = useState(Number.MAX_SAFE_INTEGER);
  const onContentSizeChange = useCallback((_: number, contentHeight: number) => setHeight(contentHeight), []);
  const close = useCallback(() => composer.setPickerShown(false), [composer]);
  // The sheet closes once the picker it opened has.
  const closingAfter = (open: () => Promise<void>) => () => {
    void open().finally(close);
  };
  const selectedId = selectedChatOption?.id;

  return (
    <BottomSheet height={height} onClose={close} open={pickerShown}>
      <ScrollView
        contentContainerStyle={[styles.contentContainer, { paddingBottom: 16 + bottomInset }, contentContainer]}
        onContentSizeChange={onContentSizeChange}
        showsVerticalScrollIndicator={false}
      >
        {enableAttachments ? (
          <View style={[styles.quickActionsCard, quickActionsCard]}>
            <QuickActionButton Icon={Camera} label={strings.camera} onPress={closingAfter(onTakePhoto)} />
            <QuickActionButton Icon={Picture} label={strings.photos} onPress={closingAfter(onPickPhotos)} />
          </View>
        ) : null}

        {chatOptions.length > 0 ? (
          <>
            {enableAttachments ? (
              <View style={[styles.divider, { backgroundColor: colors.grey_whisper }, divider]} />
            ) : null}
            <ChatOptionsList
              // Picking the option already picked removes it.
              onSelect={(option) => composer.selectChatOption(toggledChatOption(selectedChatOption, option))}
              options={chatOptions}
              selectedId={selectedId}
            />
          </>
        ) : null}
      </ScrollView>
    </BottomSheet>
  );
};

export type SelectedChatOptionChipProps = {
  readonly option: ChatOption;
  readonly onRemove: () => void;
  readonly disabled?: boolean | undefined;
};

/** The way to ask the person picked, with a button that takes it back. */
export const SelectedChatOptionChip = ({ disabled, onRemove, option }: SelectedChatOptionChipProps) => {
  const strings = useAgentStrings();
  const { chatOptions: theme } = useAgentTheme();
  const title = option.shortTitle ?? option.title;

  return (
    <View style={[styles.chip, { backgroundColor: theme?.chipBackground }, theme?.chip]} testID="ai-selected-chat-option">
      {option.icon ? <View style={[styles.chipIcon, theme?.chipIcon]}>{option.icon}</View> : null}
      <Text style={[styles.chipTitle, { color: theme?.chipText }, theme?.chipTitle]}>{title}</Text>
      <Pressable
        accessibilityLabel={strings.removeChatOption(title)}
        accessibilityRole="button"
        accessibilityState={{ disabled: !!disabled }}
        disabled={disabled}
        hitSlop={8}
        onPress={onRemove}
        style={[styles.chipRemoveButton, theme?.chipRemoveButton]}
      >
        <Close height={20} pathFill={theme?.chipText} width={20} />
      </Pressable>
    </View>
  );
};

const styles = StyleSheet.create({
  chip: {
    alignItems: "center",
    alignSelf: "flex-start",
    borderRadius: primitives.radiusXl,
    flexDirection: "row",
    gap: primitives.spacingXs,
    padding: primitives.spacingXs,
  },
  chipIcon: { alignItems: "center", justifyContent: "center" },
  chipRemoveButton: { alignItems: "center", justifyContent: "center" },
  chipTitle: {
    fontSize: primitives.typographyFontSizeMd,
    fontWeight: "600",
    lineHeight: primitives.typographyLineHeightNormal,
  },
  contentContainer: {
    paddingHorizontal: 16,
    paddingTop: 12,
  },
  divider: {
    height: StyleSheet.hairlineWidth,
    marginTop: 10,
  },
  item: { alignItems: "center", flexDirection: "row", gap: primitives.spacingMd },
  itemDescription: {
    fontSize: primitives.typographyFontSizeSm,
    lineHeight: primitives.typographyLineHeightNormal,
  },
  itemIcon: { alignItems: "center", justifyContent: "center" },
  itemText: { flex: 1 },
  itemTitle: {
    fontSize: primitives.typographyFontSizeMd,
    fontWeight: "600",
    lineHeight: primitives.typographyLineHeightNormal,
  },
  list: { gap: primitives.spacingMd, paddingVertical: primitives.spacingMd },
  pressedView: {
    opacity: 0.7,
  },
  quickAction: {
    flex: 1,
    alignItems: "center",
    padding: 16,
    borderRadius: 14,
    marginHorizontal: 4,
  },
  quickActionLabel: {
    fontSize: primitives.typographyFontSizeXs,
    fontWeight: "500",
    marginTop: 4,
  },
  quickActionsCard: {
    flexDirection: "row",
    justifyContent: "center",
    gap: 12,
    borderRadius: 18,
    marginBottom: 16,
  },
});
