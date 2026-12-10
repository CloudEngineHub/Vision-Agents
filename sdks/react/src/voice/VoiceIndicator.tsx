import { type VoiceAgentState, type VoiceVisual, voiceIndicatorColors } from "@stream-io/stream-agents/react";

import { cx } from "../internal/utils.js";
import { VoiceGlow } from "./VoiceGlow.js";
import { VoiceWave } from "./VoiceWave.js";

export type VoiceIndicatorProps = {
  /** What the agent is doing, which sets how the visual moves. */
  readonly state: VoiceAgentState;
  /** What it is doing, in words, under the visual: such as "Listening". Empty shows nothing. */
  readonly label: string;
  /** The level of whoever is talking, from 0 to 1, read once a frame. */
  readonly audioLevel?: (() => number | null | undefined) | undefined;
  readonly visual?: VoiceVisual | undefined;
  /** The visual's colors. The theme's accent color by default. */
  readonly colors?: readonly string[] | undefined;
  /** The visual's colors while the person talks. `DEFAULT_LISTENING_COLORS` by default. */
  readonly listeningColors?: readonly string[] | undefined;
  /** Whether the label shows. True by default. */
  readonly showStatusLabel?: boolean | undefined;
  readonly className?: string | undefined;
};

/** The agent on a call: its glow or wave, moving with whoever talks, and what it is doing in words. */
export const VoiceIndicator = ({
  audioLevel,
  className,
  colors,
  label,
  listeningColors,
  showStatusLabel = true,
  state,
  visual = "glow",
}: VoiceIndicatorProps) => {
  const shown = voiceIndicatorColors(state, colors, listeningColors);
  const props = {
    audioLevel,
    className: "str-agents__voice-indicator__visual",
    state,
    ...(shown ? { colors: [...shown] } : {}),
  };
  return (
    <div className={cx("str-agents__voice-indicator", className)}>
      {visual === "wave" ? <VoiceWave {...props} /> : <VoiceGlow {...props} />}
      {showStatusLabel && (
        // The line keeps its height, so the visual does not move as it changes.
        <p aria-live="polite" className="str-agents__voice-indicator__label">
          {label || " "}
        </p>
      )}
    </div>
  );
};
