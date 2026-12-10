import { useCallback, useEffect } from "react";
import { PermissionsAndroid, Platform } from "react-native";

import { useStateStore } from "@stream-io/state-store/react-bindings";
import { useStableCallback } from "@stream-io/stream-agents/react";

import { dictationStore, type DictationStoreState } from "./store";
import { nativeDictation } from "../native/dictation";
import type { DictationResult, DictationStartOptions } from "../native-specs/NativeStreamAgentsDictation";

// No `language`: the device's own language is used, as the person speaks it.
const DEFAULT_OPTIONS = {
  interimResults: true,
  silenceTimeoutMs: 2500,
};

const ensureAndroidRecordingPermissions = async (): Promise<boolean> => {
  if (Platform.OS !== "android") return true;

  const granted = await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.RECORD_AUDIO);

  return granted === PermissionsAndroid.RESULTS.GRANTED;
};

const selector = ({ isRecording }: DictationStoreState) => ({
  isRecording,
});

export type UseDictationOptions = {
  /**
   * Who is dictating, stored as the dictation store's `source` when dictation starts. A
   * `SpeechToTextButton` only passes on dictation whose source is its own, so dictation started
   * elsewhere (a voice mode, say) leaves the composer's text alone.
   */
  source?: string;
};

/**
 * Dictation with the platform's speech recognizer, kept in `dictationStore`: `start` asks for the
 * microphone where the platform needs it and listens, `stop` ends it with what was heard, `cancel`
 * drops it, and `toggle` starts or stops. `defaultOptions` are the recognizer's, each start's own
 * over them.
 */
export const useDictation = (
  defaultOptions: DictationStartOptions = DEFAULT_OPTIONS,
  { source }: UseDictationOptions = {},
) => {
  const { isRecording } = useStateStore(dictationStore, selector);

  useEffect(() => {
    const unsubscribeResult = nativeDictation.addResultListener((result: DictationResult) => {
      dictationStore.partialNext({
        transcript: result.text,
        ...(result.isFinal ? { isRecording: false, state: "idle" } : {}),
      });
    });

    const unsubscribeState = nativeDictation.addStateListener(({ state: next }) => {
      dictationStore.partialNext({
        state: next,
        isRecording: next === "listening" || next === "starting",
      });
    });

    const unsubscribeError = nativeDictation.addErrorListener((error) => {
      dictationStore.partialNext({ error, isRecording: false, state: "idle" });
    });

    return () => {
      unsubscribeResult();
      unsubscribeState();
      unsubscribeError();
    };
  }, []);

  const start = useCallback(
    async (override?: DictationStartOptions) => {
      const hasPermission = await ensureAndroidRecordingPermissions();
      if (!hasPermission) {
        dictationStore.partialNext({
          error: {
            code: "NO_PERMISSION",
            message: "Microphone permission not granted",
          },
          source: source ?? null,
        });
        return;
      }

      dictationStore.partialNext({ error: null, source: source ?? null, transcript: "" });

      const opts: DictationStartOptions = {
        ...defaultOptions,
        ...override,
      };

      nativeDictation.start(opts);
    },
    [defaultOptions, source],
  );

  const stop = useCallback(() => {
    nativeDictation.stop();
  }, []);

  const cancel = useCallback(() => {
    nativeDictation.cancel();
    // Idle at once: a hook cancelling as it unmounts has stopped listening for the native module's
    // own word of it.
    dictationStore.partialNext({ isRecording: false, state: "idle" });
  }, []);

  const toggle = useStableCallback(() => {
    if (isRecording) {
      stop();
    } else {
      void start();
    }
  });

  return {
    start,
    stop,
    toggle,
    cancel,
  };
};
