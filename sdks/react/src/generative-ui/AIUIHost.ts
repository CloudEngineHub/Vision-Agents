import {
  aiUILinkScheme,
  AIUIHost as SharedAIUIHost,
  type AIUIHostOptions as SharedAIUIHostOptions,
  isWebOrEmailLink as isWebOrEmailLinkText,
} from "@stream-io/stream-agents/react";

/** What `AIUIHost` is made with: the shared host's options, its `open` given each link as a `URL`. */
export type AIUIHostOptions = {
  [Key in keyof SharedAIUIHostOptions]: Key extends "open"
    ? (url: URL) => void
    : SharedAIUIHostOptions[Key];
};

/** Whether a link is one a reply's UI may open by default: a web or email link. */
export const isWebOrEmailLink = (url: URL) => isWebOrEmailLinkText(url.href);

// Opens a web or email link the host allows: an email in the person's mail app, a web link in a
// new tab that can't reach the page.
const openInBrowser = (url: string) => {
  if (typeof window === "undefined") return;
  if (aiUILinkScheme(url) === "mailto") window.location.assign(url);
  else window.open(url, "_blank", "noopener,noreferrer");
};

// The app's `open`, given each link as a `URL`.
const openingURLs = (open: (url: URL) => void) => (link: string) => {
  let url: URL;
  try {
    url = new URL(link);
  } catch {
    console.warn(`A reply's UI asked to open ${link}, which isn't a link`);
    return;
  }
  open(url);
};

/**
 * The generated UI of one conversation: the renderers of the formats the agent writes, the
 * app's components and tools, what each reply's UI was left in, and where what the person does
 * goes. Give it to `MessageList` as `ui`; keep one per conversation, for as long as it shows.
 * The counterpart of `AIUIHost` in StreamChatAI.
 */
export class AIUIHost extends SharedAIUIHost {
  constructor({ open, ...options }: AIUIHostOptions) {
    super(open ? { ...options, open: openingURLs(open) } : options, openInBrowser);
  }
}
