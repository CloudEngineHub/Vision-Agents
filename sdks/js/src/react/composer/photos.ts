/**
 * The size photos are sent at. A question takes a photo inline, as a data URI, and one straight
 * off a phone's camera is several megabytes, which is more than a model needs to read it.
 */

/** The longest side a photo is sent at, in pixels. */
export const LONGEST_PHOTO_SIDE = 1280;

/** The JPEG quality a photo is sent at. */
export const PHOTO_QUALITY = 0.7;

/** The size an image of `width` by `height` is drawn at, so that its longest side fits `longest`. */
export const fitWithin = (width: number, height: number, longest: number): { width: number; height: number } => {
  const scale = Math.min(1, longest / Math.max(width, height));
  return { width: Math.round(width * scale), height: Math.round(height * scale) };
};
