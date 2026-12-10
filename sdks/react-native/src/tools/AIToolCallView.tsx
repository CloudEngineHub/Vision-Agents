import type { AIToolCall } from "@stream-io/stream-agents/chat";
import { ActivityIndicator, StyleSheet, Text, View } from "react-native";
import {
  formatCallDuration,
  isToolCallWaiting,
  toolCallDetail,
  useToolCallElapsed,
} from "@stream-io/stream-agents/react";

import { useAIIcons } from "../icons";
import { deviceLocale } from "../internal/locale";
import { Shimmer } from "../internal/Shimmer";
import { primitives } from "../internal/tokens";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";

export type AIToolCallViewProps = {
  readonly part: AIToolCall;
};

/**
 * One tool call of a reply: what it is doing, how it is going, and how long it has run, ticking
 * while it runs and fixed once it is done.
 */
export const AIToolCallView = ({ part }: AIToolCallViewProps) => {
  const strings = useAgentStrings();
  const { colors, messageParts } = useAgentTheme();
  const { Cancelled, Check, Failed, HandRaised, Key } = useAIIcons();
  const detail =
    part.authorization?.status === "declined" ? (part.detail ?? strings.toolCallDeclined) : toolCallDetail(part, strings);
  const elapsedMs = useToolCallElapsed(part);

  // A status this package doesn't know reads as still in progress.
  const icon = (() => {
    switch (part.status) {
      case "awaiting_approval":
        return <HandRaised color={colors.accent_blue} />;
      case "awaiting_authorization":
        return <Key color={colors.accent_blue} />;
      case "completed":
        return <Check color={messageParts?.successColor ?? colors.accent_blue} />;
      case "failed":
        return <Failed color={colors.accent_red} />;
      case "cancelled":
        return <Cancelled color={colors.grey} />;
      default:
        return <ActivityIndicator color={colors.accent_blue} size="small" style={styles.spinner} />;
    }
  })();

  return (
    <View style={[styles.container, messageParts?.toolCall?.container]} testID="ai-tool-call">
      <View style={styles.icon}>{icon}</View>
      <View style={styles.text}>
        <Shimmer active={isToolCallWaiting(part)} style={styles.titleShimmer}>
          <Text style={[styles.title, { color: colors.black }, messageParts?.toolCall?.title]}>{part.title}</Text>
        </Shimmer>
        {detail ? (
          <Text numberOfLines={2} style={[styles.detail, { color: colors.grey }, messageParts?.toolCall?.detail]}>
            {detail}
          </Text>
        ) : null}
      </View>
      {elapsedMs !== undefined ? (
        <Text style={[styles.duration, { color: colors.grey }, messageParts?.toolCall?.duration]}>
          {formatCallDuration(elapsedMs / 1000, deviceLocale())}
        </Text>
      ) : null}
    </View>
  );
};

const styles = StyleSheet.create({
  container: { alignItems: "flex-start", flexDirection: "row", gap: 8 },
  detail: {
    fontSize: primitives.typographyFontSizeXs,
    lineHeight: primitives.typographyLineHeightTight,
  },
  duration: {
    fontSize: primitives.typographyFontSizeXs,
    fontVariant: ["tabular-nums"],
    lineHeight: primitives.typographyLineHeightNormal,
  },
  icon: { marginTop: 2 },
  // The platform spinner, sized to the 16 the icons are drawn at.
  spinner: { height: 16, transform: [{ scale: 0.8 }], width: 16 },
  text: { flex: 1, gap: 2, minWidth: 0 },
  title: {
    fontSize: primitives.typographyFontSizeSm,
    lineHeight: primitives.typographyLineHeightNormal,
  },
  titleShimmer: { alignSelf: "flex-start" },
});
