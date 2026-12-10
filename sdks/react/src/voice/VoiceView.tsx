import {
  phaseLabel,
  shownOf,
  troubleOf,
  useAutoStartOnce,
  useStateStore,
  useVoiceViewFactory,
  visualizationState,
  type VoiceVisual,
} from "@stream-io/stream-agents/react";
import type { VoiceState } from "@stream-io/stream-agents/video";
import { type ComponentType, useMemo } from "react";

import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";
import { ToolCallsPanel, type ToolCallsPanelProps } from "../tools/ToolCallsPanel.js";
import { CallAudio } from "./CallAudio.js";
import { VoiceCaptions, type VoiceCaptionsProps } from "./VoiceCaptions.js";
import { VoiceControls, type VoiceControlsProps } from "./VoiceControls.js";
import { VoiceIndicator, type VoiceIndicatorProps } from "./VoiceIndicator.js";
import { VoiceToolApprovalCard, type VoiceToolApprovalCardProps } from "./VoiceToolApprovalCard.js";

/**
 * The views of a `VoiceView`, one per slot: the counterpart of iOS's `VoiceViewFactory`. Pass the
 * slots to change as `viewFactory`; the rest are `DefaultVoiceViewFactory`'s.
 */
export type VoiceViewFactory = {
  readonly TopBar: ComponentType;
  readonly Indicator: ComponentType<VoiceIndicatorProps>;
  /** The tools the agent calls in its latest answer, as the chat shows them. */
  readonly ToolCalls: ComponentType<ToolCallsPanelProps>;
  readonly ToolApproval: ComponentType<VoiceToolApprovalCardProps>;
  readonly Captions: ComponentType<VoiceCaptionsProps>;
  readonly Controls: ComponentType<VoiceControlsProps>;
};

/** The views a `VoiceView` shows unless told otherwise. */
export const DefaultVoiceViewFactory: VoiceViewFactory = Object.freeze({
  TopBar: () => null,
  Indicator: (props: VoiceIndicatorProps) => <VoiceIndicator {...props} />,
  ToolCalls: (props: ToolCallsPanelProps) => <ToolCallsPanel {...props} />,
  ToolApproval: (props: VoiceToolApprovalCardProps) => <VoiceToolApprovalCard {...props} />,
  Captions: (props: VoiceCaptionsProps) => <VoiceCaptions {...props} />,
  Controls: (props: VoiceControlsProps) => <VoiceControls {...props} />,
});

export type VoiceViewProps = {
  /**
   * The call with the agent: `VoiceState.forSession(state)` to carry a conversation on over its
   * call, or `VoiceState.create` over a `VoiceSession` of your own.
   */
  readonly voice: VoiceState;
  /** How the agent is drawn. `glow` by default. */
  readonly visual?: VoiceVisual | undefined;
  /**
   * Starts the call as the view shows. Off by default: a browser asks for the microphone and
   * plays the agent only after a click, such as on the Talk button.
   */
  readonly autoStart?: boolean | undefined;
  /** The visual's colors while the agent talks or works. The theme's accent color by default. */
  readonly indicatorColors?: readonly string[] | undefined;
  /** The visual's colors while the person talks. */
  readonly listeningColors?: readonly string[] | undefined;
  /** The views to change. The rest are `DefaultVoiceViewFactory`'s. */
  readonly viewFactory?: Partial<VoiceViewFactory> | undefined;
  /**
   * Called as the person hangs up, such as to close the screen. The voice of an
   * `AgentSessionState` takes the agent back to writing.
   */
  readonly onHangUp?: (() => void) | undefined;
  readonly className?: string | undefined;
};

/**
 * A spoken conversation with an agent: its glow or wave, moving with whoever talks, what it is
 * doing, the tools it calls, the captions, a tool's question, and the buttons to start, mute and
 * hang up. It plays the agent too. The counterpart of iOS's `VoiceView`.
 *
 * ```tsx
 * <VoiceView voice={VoiceState.forSession(state)} onHangUp={() => setVoiceShown(false)} />
 * ```
 */
export const VoiceView = ({
  autoStart = false,
  className,
  indicatorColors,
  listeningColors,
  onHangUp,
  viewFactory,
  visual = "glow",
  voice,
}: VoiceViewProps) => {
  const strings = useAgentStrings();
  const factory = useVoiceViewFactory(DefaultVoiceViewFactory, viewFactory);
  const { call, canStart, caption, error, isActive, isCallJoined, isMuted, pendingApproval, phase, toolCalls } = useStateStore(
    voice.state,
    shownOf,
  );
  const audioLevel = useMemo(() => () => voice.audioLevel(), [voice]);

  useAutoStartOnce(voice, autoStart);

  const reason = troubleOf(error, strings);

  return (
    <div className={cx("str-agents", "str-agents__voice", className)}>
      <factory.TopBar />
      <div className="str-agents__voice__stage">
        <factory.Indicator
          audioLevel={audioLevel}
          colors={indicatorColors}
          label={phaseLabel(phase, strings)}
          listeningColors={listeningColors}
          state={visualizationState(phase)}
          visual={visual}
        />
      </div>
      {reason && (
        <p className="str-agents__voice__failure" role="alert">
          {reason}
        </p>
      )}
      {toolCalls.length > 0 && <factory.ToolCalls className="str-agents__voice__tool-calls" toolCalls={toolCalls} />}
      {pendingApproval && (
        <factory.ToolApproval
          approval={pendingApproval}
          key={pendingApproval.request.id}
          onDecide={(allowed) => voice.decideTool(pendingApproval.request.id, allowed)}
        />
      )}
      <factory.Captions caption={isCallJoined ? caption : undefined} />
      <factory.Controls
        canMute={isCallJoined}
        canStart={canStart}
        failed={phase.kind === "failed"}
        isActive={isActive}
        isMuted={isMuted}
        onHangUp={() => {
          voice.hangUp();
          onHangUp?.();
        }}
        onStart={() => voice.start()}
        onToggleMute={() => voice.toggleMute()}
      />
      {call && <CallAudio call={call} />}
    </div>
  );
};
