import React, { useMemo } from "react";
import { Text, View } from "react-native";

import SimpleMarkdown, {
  type OutputRules,
  type ParserRules,
  type ReactOutputRule,
} from "simple-markdown";
import { isRecord, useStableCallback } from "@stream-io/stream-agents/react";

import { getLocalRules } from "./rules";
import { getLocalStyles } from "./styles";
import type { MarkdownRules, MarkdownStyle } from "./types";

import { useAgentTheme } from "../theme";

export type AIMarkdownProps = {
  /** The Markdown. */
  children: string;
  /** Opens a link the person pressed. May be async: a rejection is logged. */
  onLink?: (url: string) => void | Promise<void>;
  /**
   * Rules of `simple-markdown` over the defaults, by name, such as to render a node your own way.
   * Keep the object the same from render to render (made once, or memoized): a new one parses the
   * Markdown again.
   */
  rules?: MarkdownRules;
  /** The most lines a paragraph shows. */
  paragraphNumberOfLines?: number;
};

/**
 * The sources merged into a new object, later over earlier: nested plain objects merge, anything
 * else, such as a rule's function, replaces. No source is changed.
 */
const mergeDeep = (...sources: (Record<string, unknown> | undefined)[]) => {
  const merged: Record<string, unknown> = {};
  for (const source of sources) {
    for (const [key, value] of Object.entries(source ?? {})) {
      if (value === undefined) continue;
      const current = merged[key];
      merged[key] =
        isRecord(value) && isRecord(current)
          ? mergeDeep(current, value)
          : isRecord(value)
            ? mergeDeep(value)
            : value;
    }
  }
  return merged;
};

/**
 * The deepest Markdown shows nesting, such as quotes in quotes or emphasis in emphasis, before it
 * shows as plain text instead. Markdown people write nests a few levels; a few hundred overflow
 * the stack, in the parser or in React, and the error escapes any error boundary.
 */
const MAX_NESTING = 48;

/**
 * Whether parsed Markdown nests deeper than `MAX_NESTING` nodes. It walks the tree with a stack
 * of its own, not by recursion, so a deep tree can't overflow the stack here either.
 */
const nestsTooDeep = (nodes: unknown) => {
  const pending: [unknown, number][] = [[nodes, 0]];
  while (pending.length > 0) {
    const [value, depth] = pending.pop()!;
    if (Array.isArray(value)) {
      for (const item of value) pending.push([item, depth]);
      continue;
    }
    if (!isRecord(value)) continue;
    const level = typeof value.type === "string" ? depth + 1 : depth;
    if (level > MAX_NESTING) return true;
    // Where simple-markdown keeps a node's children: inline and block content, list items and
    // table cells.
    for (const key of ["content", "items", "header", "cells"]) {
      if (key in value) pending.push([value[key], level]);
    }
  }
  return false;
};

const UnmemoizedAIMarkdown = ({
  children,
  onLink,
  paragraphNumberOfLines,
  rules: rulesProp,
}: AIMarkdownProps) => {
  const theme = useAgentTheme();
  // The latest `onLink`, behind one function: an inline handler, new each render, doesn't build
  // the rules, and parse the Markdown, again.
  const openLink = useStableCallback((url: string) => onLink?.(url));
  const hasOnLink = onLink !== undefined;

  const mergedStyles = useMemo(
    () => mergeDeep(getLocalStyles(theme), theme.markdown) as MarkdownStyle,
    [theme],
  );

  const localRules = useMemo(
    () =>
      mergeDeep(
        SimpleMarkdown.defaultRules as unknown as Record<string, unknown>,
        getLocalRules(mergedStyles, {
          ...(hasOnLink ? { onLink: openLink } : {}),
          ...(paragraphNumberOfLines === undefined ? {} : { paragraphNumberOfLines }),
        }) as unknown as Record<string, unknown>,
        rulesProp as Record<string, unknown> | undefined,
      ) as unknown as ParserRules,
    [mergedStyles, hasOnLink, openLink, rulesProp, paragraphNumberOfLines],
  );

  const parser = useMemo(() => SimpleMarkdown.parserFor(localRules), [localRules]);
  const renderer = useMemo(
    () => SimpleMarkdown.outputFor(localRules as unknown as OutputRules<ReactOutputRule>, "react"),
    [localRules],
  );

  // `null` when the Markdown can't be shown safely, so it shows as plain text: it nests too deep
  // to render, or the parser or a rule threw on it.
  const tree = useMemo(() => {
    try {
      const nodes = parser(`${children ?? ""}\n\n`, { inline: false });
      return nestsTooDeep(nodes) ? null : renderer(nodes);
    } catch (error) {
      console.warn("Couldn't show a reply's Markdown, so it shows as plain text", error);
      return null;
    }
  }, [children, parser, renderer]);

  return (
    <View style={mergedStyles.view}>
      {tree ?? <Text style={mergedStyles.text}>{children}</Text>}
    </View>
  );
};

// A new `onLink` renders again, so a press calls it, but parses nothing again: see `openLink`.
const areEqual = (previous: AIMarkdownProps, next: AIMarkdownProps) =>
  previous.children === next.children &&
  previous.onLink === next.onLink &&
  previous.rules === next.rules &&
  previous.paragraphNumberOfLines === next.paragraphNumberOfLines;

/**
 * Markdown as a reply shows it: headings, emphasis, lists, tables, quotes, links and code blocks,
 * highlighted, with a copy button, and a chart for a `mermaid` pie or a Vega-Lite spec in a
 * `json`, `vega-lite` or `chart` block, where the app has `victory-native` and Skia. Styled by the
 * theme's `markdown` section.
 */
export const AIMarkdown = React.memo(UnmemoizedAIMarkdown, areEqual);
