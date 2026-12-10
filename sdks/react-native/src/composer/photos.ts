import type { ImageSource } from "@stream-io/stream-agents";
import { isImageAttachment } from "@stream-io/stream-agents/react";

import type { ComposerAttachment } from "./MessageComposerState";

/**
 * Pictures from the composer, as the router takes them.
 *
 * A question takes an image by URL, and a photo on the device has none the router can reach. So
 * each is sent inline, as a data URI of the bytes the pickers read with it, at the size and
 * quality they were asked for. A photo at a web URL is sent by its URL.
 */

// An attachment without a type is a photo, as the pickers give them.
const isImage = (attachment: ComposerAttachment) => isImageAttachment(attachment.mimeType);

const source = (attachment: ComposerAttachment): ImageSource | undefined => {
  if (!isImage(attachment)) {
    return undefined;
  }
  if (attachment.base64) {
    return { url: `data:${attachment.mimeType ?? "image/jpeg"};base64,${attachment.base64}` };
  }
  return /^https?:\/\//i.test(attachment.uri) ? { url: attachment.uri } : undefined;
};

/**
 * Each attachment that is a picture the router can read, ready to ask with. One that is not, such
 * as a local file read without its bytes, is left out.
 */
export const photoSources = (attachments: readonly ComposerAttachment[]): Promise<ImageSource[]> =>
  Promise.resolve(attachments.map(source).filter((each): each is ImageSource => each !== undefined));
