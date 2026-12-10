// What the generated UI layer and its renderers share. Free of React and of any renderer's
// packages, so what writes an agent's instructions on a server reads it too.
import { isRecord } from "../internal/values.js";

/**
 * `value` without the person's secrets, such as a password they typed into an obscured field:
 * each string that holds one has it cut out, wherever it is, so none reaches the agent or what
 * is kept.
 */
export const withoutSecretValues = <T>(value: T, secrets: readonly string[]): T => {
  const known = secrets.filter((secret) => secret !== "");
  if (known.length === 0) return value;
  const clean = (item: unknown): unknown => {
    if (typeof item === "string") {
      return known.reduce((text, secret) => text.split(secret).join(""), item);
    }
    if (Array.isArray(item)) return item.map(clean);
    if (isRecord(item)) {
      return Object.fromEntries(Object.entries(item).map(([key, entry]) => [key, clean(entry)]));
    }
    return item;
  };
  return clean(value) as T;
};

/**
 * How many bytes `text` takes as UTF-8, as the agent's backend counts it. Counted here, since
 * React Native's Hermes has no `TextEncoder`.
 */
export const utf8ByteLength = (text: string) => {
  let bytes = 0;
  for (let index = 0; index < text.length; index++) {
    const code = text.charCodeAt(index);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && index + 1 < text.length) {
      // A surrogate pair is one character of four bytes.
      bytes += 4;
      index++;
    } else bytes += 3;
  }
  return bytes;
};

/**
 * The type an app's component is placed by in a format's UI, such as `PlaceCard` for
 * `place_card`: named as A2UI's and OpenUI's own components are.
 */
export const aiUITypeName = (name: string) =>
  name
    .split(/[_\- ]/)
    .filter(Boolean)
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join("");

/**
 * A name as words, such as "Submit form" for `submit_form` or `submitForm`: what the person's
 * message says when what they used has no words of its own.
 */
export const aiUIWords = (name: string) => {
  const words = name
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .split(/[_\-\s]+/)
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
  return words.charAt(0).toUpperCase() + words.slice(1);
};

/** `text` as a sentence, ending in a full stop unless it ends otherwise. */
export const aiUISentence = (text: string) => {
  const trimmed = text.trim();
  return /[.!?]$/.test(trimmed) ? trimmed : `${trimmed}.`;
};

// A link's scheme, then what follows it, with no whitespace in it.
const LINK = /^([A-Za-z][A-Za-z0-9+.-]*):(\S*)$/;

const hasControlCharacter = (text: string) => {
  for (let index = 0; index < text.length; index++) {
    const code = text.charCodeAt(index);
    if (code < 0x20 || code === 0x7f) return true;
  }
  return false;
};

/**
 * The scheme of a link from a reply's UI, in lowercase, such as `https`, or `undefined` for text
 * that isn't one: no scheme, whitespace or control characters in it, or a web link with no host.
 * React Native's `URL` doesn't refuse what isn't a link, so it is read here.
 */
export const aiUILinkScheme = (link: string): string | undefined => {
  const trimmed = link.trim();
  const match = hasControlCharacter(trimmed) ? null : LINK.exec(trimmed);
  if (!match) return undefined;
  const scheme = match[1]!.toLowerCase();
  const rest = match[2]!;
  if ((scheme === "http" || scheme === "https") && !/^\/\/[^/?#]+/.test(rest)) return undefined;
  return scheme;
};

const WEB_OR_EMAIL = new Set(["http", "https", "mailto"]);

/**
 * Whether a link is one a reply or its UI may open by default: a web link with a host, or an
 * email link.
 */
export const isWebOrEmailLink = (url: string) => {
  const scheme = aiUILinkScheme(url);
  return scheme !== undefined && WEB_OR_EMAIL.has(scheme);
};
