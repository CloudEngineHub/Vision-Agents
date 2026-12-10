import type { SuggestionsViewProps } from "@stream-io/stream-agents/react";
import { Pressable, ScrollView, StyleSheet, Text } from "react-native";

import { primitives } from "../internal/tokens";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";

/**
 * A row of starter chips for an empty conversation, scrolling sideways. Picking one hands its text
 * on.
 */
export const SuggestionsView = ({ onSuggestionTap, suggestions }: SuggestionsViewProps) => {
  const strings = useAgentStrings();
  const { suggestions: theme } = useAgentTheme();
  if (suggestions.length === 0) return null;

  return (
    <ScrollView
      accessibilityLabel={strings.suggestions}
      contentContainerStyle={[styles.content, theme?.content]}
      horizontal
      keyboardShouldPersistTaps="handled"
      showsHorizontalScrollIndicator={false}
      style={[styles.container, theme?.container]}
      testID="ai-suggestions"
    >
      {suggestions.map((suggestion) => (
        <Pressable
          accessibilityRole="button"
          key={suggestion}
          onPress={() => onSuggestionTap(suggestion)}
          style={({ pressed }) => [
            styles.item,
            { backgroundColor: theme?.background, opacity: pressed ? 0.7 : 1 },
            theme?.item,
          ]}
        >
          <Text numberOfLines={2} style={[styles.itemText, { color: theme?.text }, theme?.itemText]}>
            {suggestion}
          </Text>
        </Pressable>
      ))}
    </ScrollView>
  );
};

const styles = StyleSheet.create({
  container: { flexGrow: 0 },
  content: {
    gap: primitives.spacingXs,
    paddingHorizontal: primitives.spacingMd,
    paddingVertical: primitives.spacingXs,
  },
  item: {
    borderRadius: primitives.radiusXl,
    justifyContent: "center",
    maxWidth: 160,
    padding: primitives.spacingMd,
  },
  itemText: {
    fontSize: primitives.typographyFontSizeSm,
    lineHeight: primitives.typographyLineHeightNormal,
  },
});
