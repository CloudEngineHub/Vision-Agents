// Reads the device's network from `@react-native-community/netinfo` when the app has it, as the
// main entry does, for an app that imports only this one.
import "./internal/network";
import { registerCameraFrames } from "./native/cameraFrames";

// The agent can look through the call's camera wherever this package is loaded, with nothing for
// the app to set up.
registerCameraFrames();

export { VoiceGlow, type VoiceGlowProps } from "./voice/VoiceGlow";
export { VoiceWave, type VoiceWaveProps } from "./voice/VoiceWave";
export type { VoiceVisualizationProps } from "./voice/types";
export { DefaultVoiceViewFactory, VoiceView, type VoiceViewFactory, type VoiceViewProps } from "./voice/VoiceView";
export { VoiceIndicator, type VoiceIndicatorProps } from "./voice/VoiceIndicator";
export { VoiceCaptions, type VoiceCaptionsProps } from "./voice/VoiceCaptions";
export { VoiceControls, type VoiceControlsProps } from "./voice/VoiceControls";
export { VoiceToolApprovalCard, type VoiceToolApprovalCardProps } from "./voice/VoiceToolApprovalCard";

// What this package hands on from the views' shared core.
export * from "./shared/voice";
