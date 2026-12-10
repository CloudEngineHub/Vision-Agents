import type { UIPart } from "../../agent-session-state.js";

/**
 * The format a reply's UI is written in, such as `a2ui` or `openui`. Formats are an open set: a
 * renderer says which one it reads.
 */
export type AIUIFormat = "a2ui" | "openui" | (string & {});

/** The UI an agent wrote for a reply, which shows in place of the reply's text: its `UIPart`. */
export type AIUIDocument = {
  /** The format it is written in. */
  readonly format: AIUIFormat;
  /** A program's text as it is, or JSON as JSON text, such as A2UI's JSON lines. */
  readonly content: string;
  /** Whether the agent is still writing it. */
  readonly isStreaming: boolean;
  /** The format's version, when the agent names one. */
  readonly version: string | undefined;
};

/** The document of a reply's `UIPart`. */
export const aiUIDocumentOf = ({ content, format, isStreaming, version }: UIPart): AIUIDocument => ({
  content,
  format,
  isStreaming,
  version,
});

/** The content of a document: a program's text, or JSON as text. */
export const aiUIDocumentText = (document: AIUIDocument): string =>
  document.content;

/**
 * Whether two documents are the same, content included. A message is a new object on every
 * update while a reply streams, so a document is compared by what it holds.
 */
export const isSameAIUIDocument = (a: AIUIDocument | undefined, b: AIUIDocument | undefined): boolean =>
  a === b ||
  (!!a &&
    !!b &&
    a.format === b.format &&
    a.version === b.version &&
    a.isStreaming === b.isStreaming &&
    a.content === b.content);
