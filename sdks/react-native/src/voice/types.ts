import type { VoiceAgentState } from "@stream-io/stream-agents/react";
import type { ViewProps } from "react-native";

import type { SharedValue } from "react-native-reanimated";

// The core's, named here too for the modules that draw it.
export type { VoiceAgentState };

export type VoiceVisualizationProps = Omit<ViewProps, "children"> & {
  /** What the agent is doing, which sets how the visualization moves. */
  state: VoiceAgentState;
  /**
   * The level of whoever is talking, from 0 to 1, read once a frame on the UI thread. Feed it at
   * 15 Hz or more for the visualization to move with the words; `null` animates speech on its own.
   * See `useDictationAudioLevel` for the level of the microphone while dictating.
   */
  audioLevel?: SharedValue<number | null> | undefined;
  /**
   * One to five colors. Past five are ignored, and colors that cannot be read are skipped. When
   * omitted or empty, the theme's `voiceVisualization.colors` are used.
   */
  colors?: string[] | undefined;
  /** From 0 to 2: how far and how fast it moves. Colors never change with it. Defaults to 1. */
  expressivity?: number | undefined;
  /**
   * What screen readers read as the value for each state, for example to translate them. Defaults
   * to "Ready", "Connecting", "Listening", "Thinking" and "Speaking". The label, "Voice agent", is
   * `accessibilityLabel`.
   */
  stateLabels?: Partial<Record<VoiceAgentState, string>> | undefined;
};

/** A color as hue (a fraction of a turn), saturation and value, each from 0 to 1. */
export type Hsv = { hue: number; saturation: number; value: number };
