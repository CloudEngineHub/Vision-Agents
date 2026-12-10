import type { MessageAttachment } from "../../agent-session-state.js";
import type { CoreAgentStrings } from "../strings.js";

/** The last segment of a URL's path, without its query or fragment. */
function fileOf(url: string): string {
  return url.split(/[?#]/)[0]?.split("/").pop() ?? "";
}

/** The extension of its name, else of its URL; never of a data URL. */
function pathExtensionOf(attachment: MessageAttachment): string | undefined {
  for (const candidate of [attachment.name, attachment.url]) {
    if (!candidate || candidate.startsWith("data:")) {
      continue;
    }
    const file = fileOf(candidate);
    const dot = file.lastIndexOf(".");
    if (dot > 0 && dot < file.length - 1) {
      return file.slice(dot + 1);
    }
  }
  return undefined;
}

/** An attachment's file type as written: the extension of its name or URL, else its media subtype, such as `svg` of `image/svg+xml`. */
export function extensionOf(attachment: MessageAttachment): string | undefined {
  return pathExtensionOf(attachment) ?? attachment.mimeType?.split("/")[1]?.split(/[+;]/)[0];
}

/**
 * What to call an attachment: its name, else the file its URL names, else what kind it is.
 *
 * @param url The URL it shows from: its own, or what is left of it once a view checked it
 *   (`safeAttachmentUrl`), so a URL refused names nothing. A data URL names nothing either.
 */
export function attachmentDisplayName(
  attachment: MessageAttachment,
  strings: Pick<CoreAgentStrings, "image" | "file">,
  url: string | undefined,
): string {
  return (
    attachment.name ||
    (url && !url.startsWith("data:") ? fileOf(url) : undefined) ||
    (attachment.kind === "image" ? strings.image : strings.file)
  );
}

const FILE_SIZE_UNITS = ["B", "kB", "MB", "GB"];

/** A size in bytes to three significant digits, in units of 1024, such as "2.23 MB", as the Chat SDK writes it. */
export function formatFileSize(bytes: number): string {
  const exponent =
    bytes <= 0 ? 0 : Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), FILE_SIZE_UNITS.length - 1);
  const mantissa = bytes / 1024 ** exponent;
  // `toPrecision` turns exponential past three integer digits (1000–1023 of a unit).
  // Bytes are whole: "5 B", not "5.00 B".
  const formatted =
    exponent === 0 || mantissa >= 1000 ? Math.round(mantissa).toString() : mantissa.toPrecision(3);
  return `${formatted} ${FILE_SIZE_UNITS[exponent]}`;
}

/** An attachment's type and size, such as "PDF · 2.23 MB". Empty with neither. */
export function attachmentDetails(attachment: MessageAttachment): string {
  return [extensionOf(attachment)?.toUpperCase(), attachment.size === undefined ? undefined : formatFileSize(attachment.size)]
    .filter(Boolean)
    .join(" · ");
}

/** The icon of a file's type, by name: each view draws it with its own icon set. */
export type FileTypeIcon = "Archive" | "Audio" | "File" | "Image" | "Pdf" | "Video";

const ARCHIVE_EXTENSIONS = ["7z", "bz2", "gz", "rar", "tar", "tgz", "xz", "zip"];
const ARCHIVE_SUBTYPES = ["gzip", "vnd.rar", "x-7z-compressed", "x-bzip2", "x-rar-compressed", "x-tar", "zip"];
const AUDIO_EXTENSIONS = ["aac", "flac", "m4a", "mp3", "ogg", "opus", "wav"];
const IMAGE_EXTENSIONS = ["bmp", "gif", "heic", "heif", "jpeg", "jpg", "png", "svg", "webp"];
const VIDEO_EXTENSIONS = ["avi", "m4v", "mkv", "mov", "mp4", "webm"];

const KIND_ICONS: Partial<Record<MessageAttachment["kind"], FileTypeIcon>> = {
  audio: "Audio",
  image: "Image",
  video: "Video",
};

/**
 * The icon of a file's type, from its media type, else from the extension of its name or URL,
 * else from its kind.
 */
export function fileTypeIcon(attachment: MessageAttachment): FileTypeIcon {
  const [type, subtype] = attachment.mimeType?.toLowerCase().split(";")[0]?.trim().split("/") ?? [];
  const extension = pathExtensionOf(attachment)?.toLowerCase();
  const is = (wanted: string, extensions: string[]) =>
    type ? type === wanted : !!extension && extensions.includes(extension);
  if (type ? subtype === "pdf" : extension === "pdf") {
    return "Pdf";
  }
  if (is("image", IMAGE_EXTENSIONS)) {
    return "Image";
  }
  if (is("audio", AUDIO_EXTENSIONS)) {
    return "Audio";
  }
  if (is("video", VIDEO_EXTENSIONS)) {
    return "Video";
  }
  if (type ? !!subtype && ARCHIVE_SUBTYPES.includes(subtype) : !!extension && ARCHIVE_EXTENSIONS.includes(extension)) {
    return "Archive";
  }
  return (!type && !extension && KIND_ICONS[attachment.kind]) || "File";
}

/**
 * Whether an attachment of this media type is a picture: one of type `image/`, or one without a
 * type, as the photo pickers give them.
 */
export function isImageAttachment(mimeType: string | undefined): boolean {
  return !mimeType || mimeType.toLowerCase().startsWith("image/");
}
