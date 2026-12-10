import { type VoiceAgentState, voiceStateLabel } from "@stream-io/stream-agents/react";

import { useAgentStrings } from "../strings.js";

/** The accessible name of a voice visualization: "Voice agent" and what it is doing. */
export const useVoiceStateLabel = (state: VoiceAgentState) => {
  const strings = useAgentStrings();
  return strings.voiceAgent(voiceStateLabel(state, strings));
};
