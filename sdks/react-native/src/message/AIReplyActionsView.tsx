import { useCopiedFlag } from "@stream-io/stream-agents/react";
import { Pressable, Share, StyleSheet, View } from "react-native";

import { type AIIcon, useAIIcons } from "../icons";
import { setClipboardString } from "../internal/clipboard";
import type { ReplyActionsParams } from "../session/AgentSessionComponentFactory";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { AIBranchSwitcher } from "./AIBranchSwitcher";

type ActionProps = {
  Icon: AIIcon;
  label: string;
  onPress: () => void;
  selected?: boolean | undefined;
};

const Action = ({ Icon, label, onPress, selected }: ActionProps) => {
  const { colors, message } = useAgentTheme();
  const styles = message?.replyActions;
  return (
    <Pressable
      accessibilityLabel={label}
      accessibilityRole="button"
      {...(selected === undefined ? {} : { accessibilityState: { selected } })}
      onPress={onPress}
      style={({ pressed }) => [defaultStyles.button, { opacity: pressed ? 0.5 : 1 }, styles?.button]}
    >
      <Icon color={message?.messageAction ?? colors.grey_dark} size={18} />
    </Pressable>
  );
};

export type AIReplyActionsViewProps = ReplyActionsParams;

/**
 * The actions under a finished reply: the switcher between its versions when it has several,
 * copy (when the app has a clipboard module), share through the system's share sheet, and, as
 * `actions` offers them, regenerate and a thumbs up or down. `AgentSessionView` shows none by
 * default: pass it as the `ReplyActions` slot.
 */
export const AIReplyActionsView = ({ actions, text }: AIReplyActionsViewProps) => {
  const strings = useAgentStrings();
  const { message } = useAgentTheme();
  const icons = useAIIcons();
  const { isCopied, markCopied } = useCopiedFlag(text);

  // A reply that answers only in UI or attachments has no text to copy or share.
  const hasText = text.trim() !== "";
  const setString = setClipboardString;
  const copy =
    setString && hasText
      ? () => {
          setString(text);
          markCopied();
        }
      : undefined;

  // The person closing the share sheet resolves too; there's nothing to do either way.
  const share = () => {
    Share.share({ message: text }).catch(() => undefined);
  };

  const branch = actions?.branch;
  const onRate = actions?.onRate;
  const onRegenerate = actions?.onRegenerate;
  const positive = actions?.rating === "positive";
  const negative = actions?.rating === "negative";
  const hasVersions = !!branch && branch.count > 1;

  if (!hasText && !onRegenerate && !onRate && !hasVersions) return null;

  return (
    <View
      accessibilityLabel={strings.replyActions}
      accessibilityRole="toolbar"
      style={[defaultStyles.container, message?.replyActions?.container]}
      testID="ai-reply-actions"
    >
      {branch ? <AIBranchSwitcher {...branch} /> : null}
      {copy ? (
        <Action Icon={isCopied ? icons.Copied : icons.Copy} label={isCopied ? strings.copied : strings.copy} onPress={copy} />
      ) : null}
      {hasText ? <Action Icon={icons.Share} label={strings.share} onPress={share} /> : null}
      {onRegenerate ? <Action Icon={icons.Regenerate} label={strings.regenerate} onPress={onRegenerate} /> : null}
      {onRate ? (
        <>
          <Action
            Icon={positive ? icons.ThumbsUpFilled : icons.ThumbsUp}
            label={strings.ratePositive}
            onPress={() => onRate(positive ? null : "positive")}
            selected={positive}
          />
          <Action
            Icon={negative ? icons.ThumbsDownFilled : icons.ThumbsDown}
            label={strings.rateNegative}
            onPress={() => onRate(negative ? null : "negative")}
            selected={negative}
          />
        </>
      ) : null}
    </View>
  );
};

const defaultStyles = StyleSheet.create({
  // 40 buttons, 8 apart, with 18 icons.
  button: {
    alignItems: "center",
    height: 40,
    justifyContent: "center",
    width: 40,
  },
  container: { alignItems: "center", flexDirection: "row", gap: 8 },
});
