import React, { useEffect, useMemo, useState } from "react";
import { Pressable, StyleSheet, View } from "react-native";
import Animated, { ZoomIn, ZoomOut } from "react-native-reanimated";

import { useStateStore } from "@stream-io/state-store/react-bindings";
import { randomUUID, type SpeechToTextError, useStableCallback } from "@stream-io/stream-agents/react";

import { dictationStore, type DictationStoreState } from "../dictation/store";
import { useDictation } from "../dictation/useDictation";
import { Mic } from "../internal/icons/Mic";
import { isDictationAvailable, warnIfDictationUnavailable } from "../native/dictation";
import type { DictationError } from "../native-specs/NativeStreamAgentsDictation";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";

export type SpeechToTextButtonProps = {
  /** Called with all that was heard so far, as the person speaks. */
  readonly onTranscript: (text: string) => void;
  /** Called as the person starts dictating, before anything is heard, such as to keep what they typed. */
  readonly onStart?: (() => void) | undefined;
  /** Called when dictation fails or can't start. Logged by default. */
  readonly onError?: ((error: SpeechToTextError) => void) | undefined;
  /** The language listened for, such as `es-ES`. The device's own by default. */
  readonly lang?: string | undefined;
  readonly disabled?: boolean | undefined;
};

/**
 * Dictation into the composer, with the platform's speech recognizer: pressed, it listens, and
 * pressed again, it stops. Renders nothing in a build without the native dictation module. It
 * passes on only the dictation it started, and cancels that dictation when it unmounts.
 */
export const SpeechToTextButton = (props: SpeechToTextButtonProps) => {
  if (!isDictationAvailable()) {
    warnIfDictationUnavailable();
    return null;
  }

  return <AvailableSpeechToTextButton {...props} />;
};

const DEFAULT_OPTIONS = { interimResults: true, silenceTimeoutMs: 2500 };

const selector = ({ isRecording, source }: DictationStoreState) => ({ isRecording, source });

const AvailableSpeechToTextButton = ({
  disabled,
  lang,
  onError,
  onStart,
  onTranscript,
}: SpeechToTextButtonProps) => {
  const {
    colors: { accent_blue, grey },
    composer: { iconButton, micIcon },
  } = useAgentTheme();
  const strings = useAgentStrings();

  // This button's own dictation: a new source each time it mounts, so it never picks up what an
  // earlier one, or a voice mode, heard.
  const [source] = useState(() => `speech-to-text-${randomUUID()}`);
  const options = useMemo(() => (lang ? { ...DEFAULT_OPTIONS, language: lang } : DEFAULT_OPTIONS), [lang]);
  const { cancel, start, stop } = useDictation(options, { source });
  const { isRecording, source: listeningFor } = useStateStore(dictationStore, selector);
  const isListening = isRecording && listeningFor === source;

  const emitTranscript = useStableCallback((text: string) => onTranscript(text));
  const emitError = useStableCallback((error: DictationError) => {
    if (onError) {
      onError(error.code);
    } else if (__DEV__) {
      console.error(`Dictation stopped: ${error.code} ${error.message}`);
    }
  });

  useEffect(
    () =>
      dictationStore.subscribeWithSelector(
        ({ error, source: current, transcript }) => ({ error, source: current, transcript }),
        (next, previous) => {
          if (!previous || next.source !== source) return;
          if (next.transcript && next.transcript !== previous.transcript) {
            emitTranscript(next.transcript);
          }
          if (next.error && next.error !== previous.error) {
            emitError(next.error);
          }
        },
      ),
    [emitError, emitTranscript, source],
  );

  // Dictation this button started stops with it.
  useEffect(
    () => () => {
      const { isRecording: recording, source: current } = dictationStore.getLatestValue();
      if (recording && current === source) cancel();
    },
    [cancel, source],
  );

  const label = isListening ? strings.stopDictation : strings.startDictation;
  return (
    <Animated.View entering={ZoomIn.duration(250)} exiting={ZoomOut.duration(250)}>
      <Pressable
        accessibilityLabel={label}
        accessibilityRole="button"
        accessibilityState={{ disabled: !!disabled, selected: isListening }}
        disabled={disabled}
        onPress={
          isListening
            ? stop
            : () => {
                onStart?.();
                void start();
              }
        }
        style={[styles.iconButton, iconButton]}
      >
        <View style={[styles.micIcon, micIcon]}>
          <Mic size={32} viewBox={`0 0 ${32} ${28}`} fill={isListening ? accent_blue : grey} />
        </View>
      </Pressable>
    </Animated.View>
  );
};

const styles = StyleSheet.create({
  micIcon: {
    width: 32,
    height: 32,
    justifyContent: "center",
    alignItems: "center",
  },
  iconButton: {
    justifyContent: "center",
    alignItems: "center",
  },
});
