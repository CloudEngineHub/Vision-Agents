import { skillWords } from "../../agent-messages.js";
import type { VoicePhase } from "../../voice-presence.js";
import type { CoreAgentStrings } from "../strings.js";

/**
 * What a voice agent is doing, which a voice visualization shows as motion.
 *
 * The states differ only in how a visualization moves, never in its colors, and changing the
 * state eases from one motion into the next.
 *
 * - `idle`: waiting to be spoken to, a calm, barely-there shimmer.
 * - `connecting`: not ready yet, a loader sweep with a pulsing breath.
 * - `listening`: hearing somebody, a gentle expand and contract.
 * - `thinking`: working on an answer, a slow turn or a travelling wave.
 * - `speaking`: talking, strong motion that ebbs and pauses like speech.
 */
export type VoiceAgentState = "idle" | "connecting" | "listening" | "thinking" | "speaking";

/** The words a voice view says what the agent is doing in. */
type VoiceStateStrings = Pick<
  CoreAgentStrings,
  "voiceConnecting" | "voiceReady" | "voiceListening" | "voiceThinking" | "voiceSpeaking"
>;

/** The words a voice view says where the call is in: what the agent is doing, or working on. */
type PhaseStrings = Pick<
  CoreAgentStrings,
  "voiceConnecting" | "voiceReady" | "voiceListening" | "voiceThinking" | "voiceSpeaking" | "voiceWorkingOn"
>;

/** The words a voice view says a failure of the agent's in. */
type TroubleStrings = Pick<CoreAgentStrings, "agentCantHear" | "agentCantAnswer" | "agentCantSpeak" | "agentFailed">;

/** What the glow is showing, in words. Nothing while there is no call, or it failed. */
export function phaseLabel(phase: VoicePhase, strings: PhaseStrings): string {
  switch (phase.kind) {
    case "idle":
    case "failed":
      return "";
    case "connecting":
      return strings.voiceConnecting;
    case "ready":
      return strings.voiceReady;
    case "listening":
      return strings.voiceListening;
    case "thinking":
      return strings.voiceThinking;
    case "working":
      return strings.voiceWorkingOn(phase.skills.map(skillWords));
    case "speaking":
      return strings.voiceSpeaking;
  }
}

/** The motion of a visualization for `phase`. */
export function visualizationState(phase: VoicePhase): VoiceAgentState {
  switch (phase.kind) {
    case "idle":
    case "failed":
    case "ready":
      return "idle";
    case "connecting":
      return "connecting";
    case "listening":
      return "listening";
    case "thinking":
    case "working":
      return "thinking";
    case "speaking":
      return "speaking";
  }
}

/** A visualization's state in words, for a screen reader: "Ready" while it is idle. */
export function voiceStateLabel(state: VoiceAgentState, strings: VoiceStateStrings): string {
  switch (state) {
    case "idle":
      return strings.voiceReady;
    case "connecting":
      return strings.voiceConnecting;
    case "listening":
      return strings.voiceListening;
    case "thinking":
      return strings.voiceThinking;
    case "speaking":
      return strings.voiceSpeaking;
  }
}

/** A failure of the agent's as the person needs to hear it, by the part of the agent that failed. */
export function troubleText(context: string, strings: TroubleStrings): string {
  switch (context) {
    case "stt":
      return strings.agentCantHear;
    case "llm":
    case "sts":
      return strings.agentCantAnswer;
    case "tts":
      return strings.agentCantSpeak;
    default:
      return strings.agentFailed;
  }
}

/**
 * What went wrong on a call, in words: the call's own error, or the part of the agent that failed.
 * `error` is `voice.state`'s `error`.
 */
export function troubleOf(
  error:
    | { readonly kind: "call"; readonly failure: { readonly message: string } }
    | { readonly kind: "agent"; readonly failure: { readonly context: string } }
    | undefined,
  strings: TroubleStrings,
): string | undefined {
  return error?.kind === "agent" ? troubleText(error.failure.context, strings) : error?.failure.message;
}
