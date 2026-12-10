import type { ImageSource } from "@stream-io/stream-agents";
import { fitWithin, LONGEST_PHOTO_SIDE, PHOTO_QUALITY } from "@stream-io/stream-agents/react";

/**
 * Pictures from the composer, as the router takes them.
 *
 * The composer holds files; a question takes an image by URL, and a page has nowhere public to
 * put one. So each is shrunk and sent inline, as a data URI: a photo straight off a phone's
 * camera is several megabytes, which is more than a model needs to read it.
 */

const source = async (file: File): Promise<ImageSource | undefined> => {
  if (!file.type.startsWith("image/")) {
    return undefined;
  }
  // Turned the way the camera held it, as the phones do.
  const bitmap = await createImageBitmap(file, { imageOrientation: "from-image" });
  const size = fitWithin(bitmap.width, bitmap.height, LONGEST_PHOTO_SIDE);
  const canvas = document.createElement("canvas");
  canvas.width = size.width;
  canvas.height = size.height;
  canvas.getContext("2d")?.drawImage(bitmap, 0, 0, size.width, size.height);
  bitmap.close();
  return { url: canvas.toDataURL("image/jpeg", PHOTO_QUALITY) };
};

/** Each file that reads as a picture, ready to ask with. One that does not is left out. */
export const photoSources = async (files: readonly File[]): Promise<ImageSource[]> => {
  const sources = await Promise.all(files.map((file) => source(file).catch(() => undefined)));
  return sources.filter((each): each is ImageSource => each !== undefined);
};
