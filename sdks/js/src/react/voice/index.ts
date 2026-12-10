// What the React views share for voice: the agent's presence in words and as motion, the
// indicator's colors, and a `VoiceView`'s view model. The animation stays with each view.
export {
  phaseLabel,
  troubleOf,
  troubleText,
  type VoiceAgentState,
  visualizationState,
  voiceStateLabel,
} from "./presence.js";
export { shownOf, useAutoStartOnce, useVoiceViewFactory, voiceToolApprovalOf } from "./view.js";
export {
  DEFAULT_LISTENING_COLORS,
  FALLBACK_COLOR,
  MAXIMUM_COLORS,
  type VoiceVisual,
  voiceIndicatorColors,
} from "./visual.js";
