// URLs the agent or another person wrote, checked before a view puts them in an `href` or a
// `src`, with what a page can resolve and open: a relative URL, an object URL of something the
// device holds, and a picture, sound or video as a data URL.
import {
  safeAttachmentUrl as safeAttachmentUrlFor,
  safeLinkUrl as safeLinkUrlFor,
} from "@stream-io/stream-agents/react";

/** `url` when it is a web link, absolute or relative; undefined for anything else, such as `javascript:`. */
export const safeLinkUrl = (url: string | undefined): string | undefined => safeLinkUrlFor(url, { allowRelative: true });

/**
 * `url` when an attachment may be opened from it: a web URL, absolute or relative, an object URL
 * of something the device holds, or a picture, sound or video as a data URL. Undefined for
 * anything else, such as `javascript:` or `data:text/html`.
 */
export const safeAttachmentUrl = (url: string | undefined): string | undefined =>
  safeAttachmentUrlFor(url, { allow: ["relative", "blob", "dataMedia"] });
