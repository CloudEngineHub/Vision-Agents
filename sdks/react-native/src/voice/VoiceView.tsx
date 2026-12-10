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
import React, { type ComponentType, useCallback, useEffect, useRef, useState } from "react";
import { StyleSheet, Text, View, type ViewStyle } from "react-native";

import { type SharedValue, useSharedValue } from "react-native-reanimated";

import { primitives } from "../internal/tokens";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { ToolCallsPanel, type ToolCallsPanelProps } from "../tools/ToolCallsPanel";
import { requestMicrophone, startCallAudio, stopCallAudio } from "./callAudio";
import { VoiceCaptions, type VoiceCaptionsProps } from "./VoiceCaptions";
import { VoiceControls, type VoiceControlsProps } from "./VoiceControls";
import { VoiceIndicator, type VoiceIndicatorProps } from "./VoiceIndicator";
import { VoiceToolApprovalCard, type VoiceToolApprovalCardProps } from "./VoiceToolApprovalCard";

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
  Indicator: VoiceIndicator,
  ToolCalls: ToolCallsPanel,
  ToolApproval: VoiceToolApprovalCard,
  Captions: VoiceCaptions,
  Controls: VoiceControls,
});

export type VoiceViewProps = {
  /**
   * The call with the agent: `VoiceState.forSession(state)` to carry a conversation on over its
   * call, or `VoiceState.create` over a `VoiceSession` of your own.
   */
  readonly voice: VoiceState;
  /** How the agent is drawn. `glow` by default. */
  readonly visual?: VoiceVisual | undefined;
  /** Starts the call as the view shows, asking for the microphone first. Off by default. */
  readonly autoStart?: boolean | undefined;
  /** The visual's colors while the agent talks or works. The theme's by default. */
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
  readonly style?: ViewStyle | undefined;
};

/** How often the level of whoever talks is read into the visual: as often as it changes on a call. */
const LEVEL_INTERVAL_MS = 33;

/** The level of whoever talks on `voice`'s call, for the visual, while the call is up. */
const useVoiceAudioLevel = (voice: VoiceState, isActive: boolean): SharedValue<number | null> => {
  const level = useSharedValue<number | null>(null);
  useEffect(() => {
    if (!isActive) {
      level.value = null;
      return;
    }
    const timer = setInterval(() => {
      level.value = voice.audioLevel() ?? null;
    }, LEVEL_INTERVAL_MS);
    return () => {
      clearInterval(timer);
      level.value = null;
    };
  }, [isActive, level, voice]);
  return level;
};

/**
 * Plays `voice`'s next call on the speaker, and hands the audio back once that call is over, even
 * when the view has gone by then, such as to a minimized call.
 */
const routeCallAudio = (voice: VoiceState) => {
  startCallAudio();
  let joined = false;
  const unsubscribe = voice.state.subscribeWithSelector(
    ({ isActive }) => ({ isActive }),
    ({ isActive }) => {
      if (isActive) {
        joined = true;
      } else if (joined) {
        unsubscribe();
        stopCallAudio();
      }
    },
  );
};

/**
 * A spoken conversation with an agent: its glow or wave, moving with whoever talks, what it is
 * doing, the tools it calls, the captions, a tool's question, and the buttons to start, mute and
 * hang up. It asks for the microphone before the call, and plays the call on the speaker. The
 * counterpart of iOS's `VoiceView`.
 *
 * The call needs Stream's React Native video SDK, `@stream-io/video-react-native-sdk`, whose
 * `StreamVideoClient` the app gives the agents client.
 *
 * ```tsx
 * <VoiceView voice={VoiceState.forSession(state)} autoStart onHangUp={() => setVoiceShown(false)} />
 * ```
 */
export const VoiceView = ({
  autoStart = false,
  indicatorColors,
  listeningColors,
  onHangUp,
  style,
  viewFactory,
  visual = "glow",
  voice,
}: VoiceViewProps) => {
  const strings = useAgentStrings();
  const { colors } = useAgentTheme();
  const factory = useVoiceViewFactory(DefaultVoiceViewFactory, viewFactory);
  const { canStart, caption, error, isActive, isCallJoined, isMuted, pendingApproval, phase, toolCalls } = useStateStore(
    voice.state,
    shownOf,
  );
  const audioLevel = useVoiceAudioLevel(voice, isActive);
  const [microphoneRefused, setMicrophoneRefused] = useState(false);

  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const start = useCallback(async () => {
    setMicrophoneRefused(false);
    const allowed = await requestMicrophone();
    if (!mounted.current) {
      return;
    }
    if (!allowed) {
      setMicrophoneRefused(true);
      return;
    }
    const { canStart: startable, isActive: active } = voice.state.getLatestValue();
    if (startable && !active) {
      routeCallAudio(voice);
    }
    voice.start();
  }, [voice]);

  useAutoStartOnce({ start }, autoStart);

  const reason = microphoneRefused ? strings.microphoneNeeded : troubleOf(error, strings);

  return (
    <View style={[styles.container, style]}>
      <factory.TopBar />
      <View style={styles.stage}>
        <factory.Indicator
          audioLevel={audioLevel}
          colors={indicatorColors}
          label={phaseLabel(phase, strings)}
          listeningColors={listeningColors}
          state={visualizationState(phase)}
          visual={visual}
        />
      </View>
      {reason ? (
        <Text accessibilityRole="alert" style={[styles.failure, { color: colors.accent_red }]}>
          {reason}
        </Text>
      ) : null}
      {toolCalls.length > 0 ? (
        <View style={styles.inset}>
          <factory.ToolCalls toolCalls={toolCalls} />
        </View>
      ) : null}
      {pendingApproval ? (
        <View style={styles.inset}>
          <factory.ToolApproval
            approval={pendingApproval}
            key={pendingApproval.request.id}
            onDecide={(allowed) => voice.decideTool(pendingApproval.request.id, allowed)}
          />
        </View>
      ) : null}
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
        onStart={() => void start()}
        onToggleMute={() => voice.toggleMute()}
      />
    </View>
  );
};

const styles = StyleSheet.create({
  container: { flex: 1 },
  failure: {
    fontSize: primitives.typographyFontSizeSm,
    paddingHorizontal: primitives.spacingXl,
    paddingBottom: primitives.spacingXs,
    textAlign: "center",
  },
  inset: { paddingBottom: primitives.spacingSm, paddingHorizontal: primitives.spacingMd },
  stage: { alignItems: "center", flex: 1, justifyContent: "center" },
});
