import { LONGEST_PHOTO_SIDE, PHOTO_QUALITY } from "@stream-io/stream-agents/react";
import { PermissionsAndroid, Platform } from "react-native";

import type { ComposerAttachment } from "./MessageComposerState";

/** A photo the person picked or took, before the composer gives it an id. */
export type PickedPhoto = Omit<ComposerAttachment, "id">;

/**
 * The system's photo library and camera, through `react-native-image-picker` or
 * `expo-image-picker`, whichever the app has. Each reads the photo's bytes with it, so it can be
 * sent inline, at most 1280 points on its longer side where the picker can shrink it, at a JPEG
 * quality of 0.7.
 */
export type MediaPicker = {
  /** Photos from the library, up to `limit`. None when the person cancels or may not pick. */
  readonly pickPhotos: (limit: number) => Promise<PickedPhoto[]>;
  /** A photo from the camera. None when the person cancels or may not take one. */
  readonly takePhoto: () => Promise<PickedPhoto[]>;
};

// Only the parts of the optional pickers read here.
type ExpoAsset = {
  base64?: string | null;
  fileName?: string | null;
  fileSize?: number;
  height: number;
  mimeType?: string;
  uri: string;
  width: number;
};
type ExpoResult = { assets: ExpoAsset[] | null; canceled: boolean };
type ExpoPermission = { canAskAgain: boolean; granted: boolean };
type ExpoImagePicker = {
  getCameraPermissionsAsync: () => Promise<ExpoPermission>;
  getMediaLibraryPermissionsAsync: () => Promise<ExpoPermission>;
  launchCameraAsync: (options: Record<string, unknown>) => Promise<ExpoResult>;
  launchImageLibraryAsync: (options: Record<string, unknown>) => Promise<ExpoResult>;
  requestCameraPermissionsAsync: () => Promise<ExpoPermission>;
  requestMediaLibraryPermissionsAsync: () => Promise<ExpoPermission>;
};

type RNAsset = {
  base64?: string;
  fileName?: string;
  fileSize?: number;
  height?: number;
  type?: string;
  uri?: string;
  width?: number;
};
type RNResult = { assets?: RNAsset[]; didCancel?: boolean; errorCode?: string };
type RNImagePicker = {
  launchCamera: (options: Record<string, unknown>) => Promise<RNResult>;
  launchImageLibrary: (options: Record<string, unknown>) => Promise<RNResult>;
};

let expoImagePicker: ExpoImagePicker | undefined;
let rnImagePicker: RNImagePicker | undefined;

try {
  rnImagePicker = require("react-native-image-picker");
} catch {
  // `react-native-image-picker` is not installed.
}
try {
  expoImagePicker = require("expo-image-picker");
} catch {
  // `expo-image-picker` is not installed.
}

// A photo the camera took has no name of its own.
const cameraPhotoName = (uri: string) => {
  const clearFilter = new RegExp("[.:]", "g");
  const date = new Date().toISOString().replace(clearFilter, "_");
  return `image_${date}.${uri.split(".").pop()}`;
};

// What both pickers say of a photo, under the names Expo's has.
type Asset = {
  uri: string;
  base64?: string | null | undefined;
  fileName?: string | null | undefined;
  fileSize?: number | undefined;
  height?: number | undefined;
  mimeType?: string | undefined;
  width?: number | undefined;
};

const photoOf = (
  { base64, fileName, fileSize, height, mimeType, uri, width }: Asset,
  fromCamera: boolean,
): PickedPhoto => ({
  uri,
  name: fileName ?? (fromCamera ? cameraPhotoName(uri) : undefined),
  mimeType,
  width,
  height,
  size: fileSize,
  base64: base64 ?? undefined,
});

const expoPicker = (picker: ExpoImagePicker): MediaPicker => {
  // Whether the app may use what `get` asks about, asking the person when it can.
  const allowed = async (get: () => Promise<ExpoPermission>, request: () => Promise<ExpoPermission>) => {
    const current = await get();
    if (current.granted) return true;
    return current.canAskAgain ? (await request()).granted : false;
  };
  const photosOf = (result: ExpoResult, fromCamera: boolean) =>
    result.canceled || !result.assets ? [] : result.assets.map((asset) => photoOf(asset, fromCamera));
  return {
    pickPhotos: async (limit) => {
      try {
        if (
          Platform.OS === "ios" &&
          !(await allowed(picker.getMediaLibraryPermissionsAsync, picker.requestMediaLibraryPermissionsAsync))
        ) {
          return [];
        }
        const result = await picker.launchImageLibraryAsync({
          allowsMultipleSelection: true,
          base64: true,
          mediaTypes: "images",
          preferredAssetRepresentationMode: "current",
          quality: PHOTO_QUALITY,
          selectionLimit: limit,
        });
        return photosOf(result, false);
      } catch (error) {
        console.log("Error while picking image", error);
        return [];
      }
    },
    takePhoto: async () => {
      try {
        if (!(await allowed(picker.getCameraPermissionsAsync, picker.requestCameraPermissionsAsync))) {
          return [];
        }
        const result = await picker.launchCameraAsync({ base64: true, mediaTypes: "images", quality: PHOTO_QUALITY });
        // Only a single photo is supported, so only the first asset is read.
        return photosOf(result, true).slice(0, 1);
      } catch (error) {
        console.log(error);
        return [];
      }
    },
  };
};

const rnPicker = (picker: RNImagePicker): MediaPicker => {
  const options = {
    includeBase64: true,
    maxHeight: LONGEST_PHOTO_SIDE,
    maxWidth: LONGEST_PHOTO_SIDE,
    mediaType: "photo",
    quality: PHOTO_QUALITY,
  };
  const photosOf = (result: RNResult, fromCamera: boolean) =>
    result.didCancel || !result.assets
      ? []
      : result.assets.flatMap(({ type, uri, ...asset }) =>
          uri ? [photoOf({ ...asset, mimeType: type, uri }, fromCamera)] : [],
        );
  return {
    pickPhotos: async (limit) => {
      try {
        const result = await picker.launchImageLibrary({
          ...options,
          assetRepresentationMode: "current",
          selectionLimit: limit,
        });
        return photosOf(result, false);
      } catch (error) {
        console.log("Error picking image: ", error);
        return [];
      }
    },
    takePhoto: async () => {
      if (Platform.OS === "android") {
        const granted = await PermissionsAndroid.check(PermissionsAndroid.PERMISSIONS.CAMERA);
        if (
          !granted &&
          (await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.CAMERA)) !== PermissionsAndroid.RESULTS.GRANTED
        ) {
          return [];
        }
      }
      try {
        // Only a single photo is supported, so only the first asset is read.
        return photosOf(await picker.launchCamera(options), true).slice(0, 1);
      } catch {
        return [];
      }
    },
  };
};

/** The app's photo picker, or undefined when it has neither picker, and the composer offers no photos. */
export const mediaPicker: MediaPicker | undefined = rnImagePicker
  ? rnPicker(rnImagePicker)
  : expoImagePicker
    ? expoPicker(expoImagePicker)
    : undefined;
