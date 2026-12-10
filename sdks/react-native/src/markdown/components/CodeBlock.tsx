import React, { type PropsWithChildren, useCallback, useMemo } from "react";
import { Pressable, type PressableProps, Text, View } from "react-native";
import { useStableCallback } from "@stream-io/stream-agents/react";

import { setClipboardString } from "../../internal/clipboard";
import { primitives } from "../../internal/tokens";
import { useAgentStrings } from "../../strings";
import { AIChart } from "../charts/AIChart";
import { MarkdownReactiveScrollView } from "../MarkdownReactiveScrollView";
import { SyntaxHighlighter } from "../syntax-highlighting/SyntaxHighlighter";
import type { MarkdownComponentProps, RuleRenderFunction } from "../types";

export const CodeBlockCopyButton = ({ onPress }: { onPress?: PressableProps["onPress"] }) => {
  const strings = useAgentStrings();
  return (
    <Pressable
      accessibilityLabel={strings.copy}
      accessibilityRole="button"
      style={({ pressed }) => ({ opacity: pressed ? 0.5 : 1 })}
      onPress={onPress}
    >
      <Text style={{ fontSize: primitives.typographyFontSizeSm }}>{"\u29C9"}</Text>
    </Pressable>
  );
};

const CHART_LANGUAGES = new Set([
  "chart",
  "chartjs",
  "echarts",
  "highcharts",
  "json",
  "vega-lite",
  "vegalite",
]);

const areEqual = (prev: MarkdownComponentProps, next: MarkdownComponentProps) =>
  prev.node.content === next.node.content;

export const CodeBlock = React.memo(({ styles, node }: MarkdownComponentProps) => {
  const text = useMemo(() => node.content?.trim(), [node.content]);

  const copyText = useStableCallback(() => {
    if (setClipboardString) {
      setClipboardString(text);
    }
  });

  const CodeTag = useCallback(
    ({ children }: PropsWithChildren) => (
      <View style={styles.codeBlockContainer}>
        <Text style={styles.codeBlock}>{children}</Text>
      </View>
    ),
    [styles],
  );

  // Copied with the app's clipboard package; without one, there is nothing to offer.
  const CodeBlockHeader = useCallback(
    () => (
      <View style={styles.codeBlockHeaderContainer}>
        <Text style={styles.codeBlockHeaderTitle}>{node.lang}</Text>
        {setClipboardString ? <CodeBlockCopyButton onPress={copyText} /> : null}
      </View>
    ),
    [styles, node.lang, copyText],
  );

  const CodeBlockWrapper = useCallback(
    ({ children }: PropsWithChildren) => (
      <View style={styles.codeBlockWrapper}>
        <CodeBlockHeader />
        <MarkdownReactiveScrollView>{children}</MarkdownReactiveScrollView>
      </View>
    ),
    [CodeBlockHeader, styles.codeBlockWrapper],
  );

  const highlighted = (
    <SyntaxHighlighter
      language={node.lang}
      highlighter={"prism"}
      CodeTag={CodeTag}
      PreTag={CodeBlockWrapper}
    >
      {text}
    </SyntaxHighlighter>
  );

  // A chart's block is drawn as the chart, and stays code when it is none this draws.
  if (node.lang === "mermaid" || (node.lang && CHART_LANGUAGES.has(node.lang.toLowerCase()))) {
    return <AIChart data={text} fallback={highlighted} language={node.lang} />;
  }

  return highlighted;
}, areEqual);

export const renderCodeBlock: RuleRenderFunction = ({ node, output, state, styles }) => (
  <CodeBlock key={state.key} node={node} output={output} state={state} styles={styles} />
);
