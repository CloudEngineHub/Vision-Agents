// URLs the agent or another person wrote, checked before a view links to them or loads them:
// React 18 lets `javascript:` into an `href`, and a native view would hand any scheme to another
// app. Read from the text, not with `URL`, which React Native's runtime lacks the parts of.

/**
 * The host of a web address, without `www.`, such as `stream.io` of
 * `https://www.stream.io/docs`. Anything else shows as it is.
 */
export function hostOf(url: string): string {
  // An IPv6 address keeps its brackets and the colons within them, as a browser's `hostname` does.
  return /^[a-z][a-z\d+.-]*:\/\/(?:[^/?#@]*@)?(\[[^\]/?#]*\]|[^/?#:]+)/i.exec(url)?.[1]?.replace(/^www\./i, "") ?? url;
}

/**
 * The scheme of `url`, in lowercase, such as `https`, as a browser reads it: spaces and control
 * characters around it and tabs and line breaks within it don't count, so `java\tscript:` is
 * `javascript`. Undefined for a URL without one, which is relative.
 */
export function linkScheme(url: string): string | undefined {
  const read = url.replace(/[\t\n\r]/g, "").replace(/^[\u0000- ]+/, "");
  return /^([a-z][a-z\d+.-]*):/i.exec(read)?.[1]?.toLowerCase();
}

const isWeb = (scheme: string | undefined) => scheme === "http" || scheme === "https";

/**
 * `url` when it is a web link, or, with `allowRelative`, a relative one, resolved against the page;
 * undefined for anything else, such as `javascript:`. A view without a page to resolve against,
 * such as a native one, takes web links only.
 */
export function safeLinkUrl(url: string | undefined, { allowRelative = false }: { allowRelative?: boolean } = {}): string | undefined {
  if (!url) {
    return undefined;
  }
  const scheme = linkScheme(url);
  return isWeb(scheme) || (scheme === undefined && allowRelative) ? url : undefined;
}

/**
 * What else an attachment may open from, besides a web URL: a `relative` one, an object URL
 * (`blob`) of something the device holds, or a picture, sound or video as a data URL
 * (`dataMedia`).
 */
export type AttachmentUrlAllowance = "relative" | "blob" | "dataMedia";

// A picture, sound or video, by the media type at the start of a data URL.
const MEDIA = /^data:(image|audio|video)\//i;

/**
 * `url` when an attachment may be opened from it: a web URL, and what `allow` adds. Undefined for
 * anything else, such as `javascript:` or `data:text/html`. Each platform passes what it can open
 * safely: a browser a relative URL, an object URL and a media data URL; a native view web URLs
 * only.
 */
export function safeAttachmentUrl(
  url: string | undefined,
  { allow = [] }: { allow?: readonly AttachmentUrlAllowance[] } = {},
): string | undefined {
  if (!url) {
    return undefined;
  }
  const scheme = linkScheme(url);
  switch (scheme) {
    case undefined:
      return allow.includes("relative") ? url : undefined;
    case "http":
    case "https":
      return url;
    case "blob":
      return allow.includes("blob") ? url : undefined;
    case "data":
      return allow.includes("dataMedia") && MEDIA.test(url) ? url : undefined;
    default:
      return undefined;
  }
}
