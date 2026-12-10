import { createContext, type ReactNode, useContext, useMemo } from "react";
import { Linking } from "react-native";
import { isWebOrEmailLink, useStableCallback } from "@stream-io/stream-agents/react";

import type { MarkdownRules } from "../markdown/types";

/** How replies show their Markdown, as `MessageList` and `AgentSessionView` take it. */
export type ReplyMarkdownOptions = {
  /**
   * Opens a link the person pressed in a reply or its reasoning. By default a web or email link
   * opens, when the device can, and no other: the agent wrote it, so it must not open another app.
   */
  readonly onLink?: ((url: string) => void | Promise<void>) | undefined;
  /**
   * Rules of `simple-markdown` over the defaults, by name, such as to render a node your own way,
   * for a reply's text and its reasoning. Keep the object the same from render to render (made
   * once, or memoized): a new one renders every reply, and parses its Markdown, again.
   */
  readonly rules?: MarkdownRules | undefined;
  /** The most lines a paragraph of a reply's text shows. */
  readonly paragraphNumberOfLines?: number | undefined;
};

const ReplyMarkdownContext = createContext<ReplyMarkdownOptions | undefined>(undefined);

/**
 * Gives the replies inside it `options`, which `StreamingMessageView` and a reply's reasoning
 * read where their own props don't say. `onLink` is passed on behind one function that calls the
 * latest, so an inline handler, or an options object made anew on each render, doesn't render
 * every reply again.
 */
export const ReplyMarkdownProvider = ({
  children,
  options,
}: {
  children: ReactNode;
  options: ReplyMarkdownOptions | undefined;
}) => {
  const { onLink, paragraphNumberOfLines, rules } = options ?? {};
  const openLink = useStableCallback((url: string) => onLink?.(url));
  const hasOnLink = onLink !== undefined;
  const value = useMemo(
    () =>
      hasOnLink || rules || paragraphNumberOfLines !== undefined
        ? { onLink: hasOnLink ? openLink : undefined, paragraphNumberOfLines, rules }
        : undefined,
    [hasOnLink, openLink, paragraphNumberOfLines, rules],
  );
  return <ReplyMarkdownContext.Provider value={value}>{children}</ReplyMarkdownContext.Provider>;
};

/** The reply Markdown options of the `MessageList` around, if it was given any. */
export const useReplyMarkdown = () => useContext(ReplyMarkdownContext);

/**
 * What opens a link pressed in a reply: `onLink` when given, else the `MessageList`'s, else a web
 * or email link opens, when the device can, and no other. One function, calling the latest.
 */
export const useReplyLinkHandler = (onLink?: ((url: string) => void | Promise<void>) | undefined) => {
  const listOnLink = useReplyMarkdown()?.onLink;
  return useStableCallback((url: string): void | Promise<void> => {
    const given = onLink ?? listOnLink;
    if (given) {
      return given(url);
    }
    if (!isWebOrEmailLink(url)) {
      return undefined;
    }
    return Linking.canOpenURL(url).then((canOpenUrl) => (canOpenUrl ? Linking.openURL(url) : undefined));
  });
};
