// Reading the A2UI messages of a reply as the agent writes them.
import { isRecord } from "../internal/values.js";

/** The version of A2UI this renderer reads. */
export const A2UI_VERSION = "1.0";

// The spellings of 1.0 an agent may write, such as from instructions written before its
// release, or by copying the fence's `ui:a2ui@1.0` in another form.
const VERSION_SPELLINGS = new Set(["1", "1.0", "1.0.0", "v1", "v1.0"]);

/** Whether a reply's A2UI of `version`, or of no version, is one this renderer reads. */
export const supportsA2UIVersion = (version: string | undefined) =>
  version === undefined || VERSION_SPELLINGS.has(version);

const VALUE_STARTS = ":,[";
const WHITESPACE = /\s/;

/**
 * The complete A2UI messages in `text`, as written: every top-level JSON object, in order.
 * One object per line, a pretty-printed one or a JSON array of them all read the same, and
 * words around them are skipped. An object still being written is left out until it closes, so
 * a reply's UI shows each message as it completes. A message the agent broke, such as with a
 * stray quote or a missing brace, ends where its line does or where the next message starts at
 * the start of a line, so the messages after it still show.
 */
export const a2uiMessagesIn = (text: string): string[] => {
  const messages: string[] = [];
  let depth = 0;
  let start = 0;
  let inString = false;
  let escaped = false;
  let resyncing = false;
  let previous = " ";
  const breakOff = (index: number) => {
    messages.push(text.slice(start, index).trimEnd());
    depth = 0;
    inString = false;
    escaped = false;
    resyncing = true;
  };
  for (let index = 0; index < text.length; index++) {
    const char = text[index]!;
    if (inString) {
      if (char === "\n") breakOff(index);
      else if (escaped) escaped = false;
      else if (char === "\\") escaped = true;
      else if (char === '"') {
        inString = false;
        previous = char;
      }
      continue;
    }
    if (WHITESPACE.test(char)) continue;
    if (char === '"' && depth > 0) {
      inString = true;
    } else if (char === "{") {
      const firstColumn = index === 0 || text[index - 1] === "\n";
      if (depth > 0 && firstColumn && !VALUE_STARTS.includes(previous)) breakOff(index);
      if (depth > 0 || !resyncing || firstColumn) {
        if (depth === 0) start = index;
        resyncing = false;
        depth++;
      }
    } else if (char === "}" && depth > 0) {
      depth--;
      if (depth === 0) messages.push(text.slice(start, index + 1));
    }
    previous = char;
  }
  return messages;
};

/**
 * A message as the processor reads it: 1.0 in its own spelling, and a surface the agent made
 * without naming a catalog made with `catalogId`, the catalog with the app's components.
 */
export const normalizeA2UIMessage = (
  message: Record<string, unknown>,
  catalogId: string,
): Record<string, unknown> => {
  let normalized = message;
  if (typeof message.version === "string" && VERSION_SPELLINGS.has(message.version)) {
    normalized = { ...normalized, version: A2UI_VERSION };
  }
  const { createSurface } = normalized;
  if (isRecord(createSurface) && createSurface.catalogId === undefined) {
    normalized = { ...normalized, createSurface: { ...createSurface, catalogId } };
  }
  return normalized;
};
