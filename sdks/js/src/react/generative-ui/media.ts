import { aiUILinkScheme } from "./helpers.js";

/**
 * Decides what a reply's UI loads for an image, video or sound the agent linked to: the address
 * to load, which may be another, or `null` not to load it. The agent writes these links, so one
 * could track the person or reach their network.
 */
export type AIUIMediaURL = (url: string) => string | null | undefined;

// A host on this device or its network, as `hostOf` writes it.
const PRIVATE_HOST =
  /^(localhost|.*\.localhost|.*\.local|.*\.internal|0\.0\.0\.0|127\.\d+\.\d+\.\d+|10\.\d+\.\d+\.\d+|192\.168\.\d+\.\d+|169\.254\.\d+\.\d+|172\.(1[6-9]|2\d|3[01])\.\d+\.\d+|\[(::1?|f[cd][0-9a-f]*:.*|fe[89ab][0-9a-f]*:.*|::ffff:.*)\])$/i;

// The host of a web link, past any user info and before its port: `//user@host:443/path`. A
// backslash ends it as a slash does, since that is how browsers and Android read a web link.
const HOST = /^[a-z][a-z0-9+.-]*:\/\/(?:[^@/\\?#]*@)?(\[[^\]/\\?#]*\]|[^:/\\?#]*)/i;

// One part of an IPv4 address as a browser reads it: hex after `0x`, octal after a `0`, else
// decimal. `NaN` for a part that is none of them.
const ipv4Part = (part: string) => {
  if (/^0x[0-9a-f]*$/i.test(part)) return part.length === 2 ? 0 : parseInt(part.slice(2), 16);
  if (/^0[0-7]+$/.test(part)) return parseInt(part, 8);
  return /^(0|[1-9]\d*)$/.test(part) ? Number(part) : NaN;
};

/**
 * A host written as an IPv4 address in any form a browser takes, such as `2130706433`, `127.1`
 * or `0x7f000001`, as four decimal numbers (`127.0.0.1`). `null` for one that ends in a number
 * but is no address, which a browser refuses, and `undefined` for a name.
 */
const ipv4Of = (host: string): string | null | undefined => {
  const parts = host.split(".");
  // A browser reads a host whose last part is a number as an address, or refuses it.
  if (!/^(\d+|0x[0-9a-f]*)$/i.test(parts[parts.length - 1]!)) return undefined;
  if (parts.length > 4) return null;
  const values = parts.map(ipv4Part);
  const last = values.pop()!;
  // The last part fills the bytes the parts before it leave, as `127.1` is `127.0.0.1`.
  const room = 256 ** (4 - values.length);
  if (values.some((value) => Number.isNaN(value) || value > 255) || !(last < room)) return null;
  const address = values.reduce((sum, value, index) => sum + value * 256 ** (3 - index), 0) + last;
  return [24, 16, 8, 0].map((shift) => Math.floor(address / 2 ** shift) % 256).join(".");
};

/**
 * An IPv6 address, inside its brackets, as browsers write it: lowercase, without leading zeros,
 * and the longest run of zero groups as `::`, so `0:0:0:0:0:0:0:1` is `::1`. `null` for one that
 * isn't an address.
 */
const ipv6Of = (address: string): string | null => {
  const halves = address.toLowerCase().split("::");
  if (halves.length > 2) return null;
  const [head = [], tail = []] = halves.map((half) => (half === "" ? [] : half.split(":")));
  // An IPv4 address at the end is its last two groups.
  const end = halves.length === 2 ? tail : head;
  const dotted = end[end.length - 1];
  if (dotted?.includes(".")) {
    const bytes = dotted.split(".");
    if (bytes.length !== 4 || bytes.some((byte) => !/^\d{1,3}$/.test(byte) || Number(byte) > 255)) return null;
    const [a, b, c, d] = bytes.map(Number) as [number, number, number, number];
    end.splice(-1, 1, (a * 256 + b).toString(16), (c * 256 + d).toString(16));
  }
  const written = [...head, ...tail];
  if (written.some((group) => !/^[0-9a-f]{1,4}$/.test(group))) return null;
  if (halves.length === 1 ? written.length !== 8 : written.length > 7) return null;
  const groups = [...head, ...Array<string>(8 - written.length).fill("0"), ...tail].map((group) =>
    parseInt(group, 16).toString(16),
  );
  // The longest run of two or more zero groups, the first of them on a tie.
  let run = { start: -1, length: 1 };
  for (let start = 0; start < 8; start++) {
    let length = 0;
    while (groups[start + length] === "0") length++;
    if (length > run.length) run = { start, length };
  }
  if (run.start < 0) return groups.join(":");
  return `${groups.slice(0, run.start).join(":")}::${groups.slice(run.start + run.length).join(":")}`;
};

/**
 * The host of a web link as the device connects to it: decoded, in lowercase, without a trailing
 * dot, an IPv4 address as four decimal numbers and an IPv6 one as browsers write it. Read from the
 * text, since React Native has no `URL` that does it, and a link can name a host on the person's
 * network in more ways than one. `undefined` for a link whose host isn't one a browser would take.
 */
const hostOf = (url: string): string | undefined => {
  const written = HOST.exec(url.trim())?.[1];
  if (!written) return undefined;
  let host: string;
  try {
    host = decodeURIComponent(written).toLowerCase();
  } catch {
    return undefined;
  }
  if (host.startsWith("[")) {
    const address = ipv6Of(host.slice(1, -1));
    return address === null ? undefined : `[${address}]`;
  }
  host = host.replace(/\.$/, "");
  const address = ipv4Of(host);
  return address === null ? undefined : (address ?? host) || undefined;
};

/**
 * Whether `url` is a public web link: http or https, to a host that isn't this device or its
 * network, such as `localhost` or `192.168.1.1`, however the link writes it.
 */
export const isPublicWebURL = (url: string) => {
  const scheme = aiUILinkScheme(url);
  if (scheme !== "http" && scheme !== "https") return false;
  const host = hostOf(url);
  return host !== undefined && !PRIVATE_HOST.test(host);
};

/**
 * The media a reply's UI loads by default: public web links. Others, such as `data:` or `file:`
 * URLs, or addresses on the person's network, don't load.
 */
export const aiUIPublicMediaURL: AIUIMediaURL = (url) => (isPublicWebURL(url) ? url : null);

/**
 * The address to load for a link the agent wrote, as `mediaURL` decides it, or `undefined` not to
 * load anything. Renderers call it before they draw an image, video or sound.
 */
export const aiUIMediaSource = (
  value: unknown,
  mediaURL: AIUIMediaURL = aiUIPublicMediaURL,
): string | undefined => {
  if (typeof value !== "string" || value.trim() === "") return undefined;
  const decided = mediaURL(value.trim());
  return typeof decided === "string" && decided.trim() !== "" ? decided : undefined;
};
