// A spoken conversation with an agent, over `VoiceState` from `@stream-io/stream-agents/video`:
// the counterpart of iOS's StreamAgentsVoice views. Needs `@stream-io/video-client`.

export {
  DefaultVoiceViewFactory,
  VoiceView,
  type VoiceViewFactory,
  type VoiceViewProps,
} from "./voice/VoiceView.js";
export { VoiceIndicator, type VoiceIndicatorProps } from "./voice/VoiceIndicator.js";
export { VoiceCaptions, type VoiceCaptionsProps } from "./voice/VoiceCaptions.js";
export { VoiceControls, type VoiceControlsProps } from "./voice/VoiceControls.js";
export { VoiceToolApprovalCard, type VoiceToolApprovalCardProps } from "./voice/VoiceToolApprovalCard.js";
export { VoiceGlow, type VoiceGlowProps } from "./voice/VoiceGlow.js";
export { VoiceWave, type VoiceWaveProps } from "./voice/VoiceWave.js";
export type { VoiceGlowRendering, VoiceVisualizationProps } from "./voice/types.js";
export { useAudioLevel } from "./voice/useAudioLevel.js";
export { CallAudio } from "./voice/CallAudio.js";

// What this package hands on from the views' shared core.
export * from "./shared/voice.js";
