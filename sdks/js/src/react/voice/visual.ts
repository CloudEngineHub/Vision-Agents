import type { VoiceAgentState } from "./presence.js";

/** How a voice agent is drawn: as a glowing globe, or as a wave along a line. */
export type VoiceVisual = "glow" | "wave";

/** The colors the indicator takes while the person talks, as on iOS. */
export const DEFAULT_LISTENING_COLORS: readonly string[] = Object.freeze(["#ff5c3d", "#ff8a47", "#f5425c"]);

/** The most colors a voice visualization draws with: past these, the rest are ignored. */
export const MAXIMUM_COLORS = 5;

/** Used when neither the `colors` prop nor the theme gives a readable color. */
export const FALLBACK_COLOR = "#005fff";

/**
 * The colors a voice indicator draws in `state`: `listeningColors` while the person talks,
 * `DEFAULT_LISTENING_COLORS` when those are left out, and `colors` otherwise, where undefined
 * leaves them to the theme.
 */
export function voiceIndicatorColors(
  state: VoiceAgentState,
  colors: readonly string[] | undefined,
  listeningColors: readonly string[] = DEFAULT_LISTENING_COLORS,
): readonly string[] | undefined {
  return state === "listening" ? listeningColors : colors;
}
