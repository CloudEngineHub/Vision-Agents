/**
 * The words both the React and the React Native views show, in English: the counterpart of
 * `L10n` in iOS's `StreamAgentsUI`. A string that takes a value is a function of it. Each view
 * package adds its own platform's words to these as its `defaultAgentStrings`, and an app
 * changes any of them with that package's `AgentStringsProvider`.
 */
export const coreAgentStrings = {
  // The session.
  emptyStateTitle: "How can I help?",
  emptyStateMessage: "Ask anything to start the conversation.",
  connecting: "Connecting…",
  connectionFailedTitle: "Couldn't connect",
  offlineTitle: "You're offline",
  offlineMessage: "Check your connection and try again.",
  offlineBanner: "You're offline. Messages will send when you're back.",
  retry: "Retry",
  dismiss: "Dismiss",
  loadingOlderMessages: "Loading older messages",
  scrollToLatest: "Scroll to latest",
  suggestions: "Suggestions",

  // The composer.
  composerPlaceholder: "Ask anything",
  composerInput: "Message",
  send: "Send",
  stopGenerating: "Stop",
  addAttachments: "Add attachments",
  photos: "Photos",
  removeAttachment: (name: string) => `Remove ${name}`,
  unknownFileName: "Unknown file name",
  startDictation: "Start dictation",
  stopDictation: "Stop dictation",
  chatOptions: "Chat options",
  removeChatOption: (title: string) => `Remove ${title}`,
  thinkHarder: "Think harder",
  thinkHarderDescription: "Takes longer, for a more thorough answer.",
  editing: "Editing",
  cancelEditing: "Cancel editing",

  // Messages.
  image: "Image",
  file: "File",
  copy: "Copy",
  copied: "Copied",
  share: "Share",
  regenerate: "Regenerate",
  ratePositive: "Good response",
  rateNegative: "Bad response",
  edit: "Edit",
  cancel: "Cancel",
  previousVersion: "Previous version",
  nextVersion: "Next version",
  versionOf: (index: number, count: number) => `Version ${index} of ${count}`,
  replyActions: "Reply actions",
  search: "Search",
  close: "Close",
  sources: "Sources",
  chart: (series: readonly string[]) => (series.length ? `Chart: ${series.join(", ")}` : "Chart"),

  // Reasoning.
  thinking: "Thinking…",
  thinkingFor: (duration: string) => `Thinking… ${duration}`,
  thought: "Thought",
  thoughtFor: (duration: string) => `Thought for ${duration}`,
  thoughtProcess: "Thought process",

  // Tool calls.
  toolCallAwaitingApproval: "Waiting for approval",
  toolCallAwaitingAuthorization: "Waiting for you to sign in",
  toolCallFailed: "Didn't complete",
  toolCallCancelled: "Cancelled",
  toolCallDeclined: "Declined",
  allow: "Allow",
  dontAllow: "Don't Allow",
  answerNotSent: "Your answer couldn't be sent. Try again.",
  connect: "Connect",
  connectingAccount: "Connecting…",
  notNow: "Not now",
  connectedTo: (provider: string) => `Connected to ${provider}`,
  notConnected: "Not connected",
  signInExpired: "This sign-in has expired.",
  signInDidntComplete: "The sign-in didn't complete.",
  signInCouldntOpen: "The sign-in couldn't be opened. Try again.",
  tryAgain: "Try again",

  // Voice.
  voiceConnecting: "Connecting",
  voiceReady: "Ready",
  voiceListening: "Listening",
  voiceThinking: "Thinking",
  voiceSpeaking: "Speaking",
  voiceWorkingOn: (skills: readonly string[]) => `Working on ${skills.join(" and ")}`,
  talk: "Talk",
  startVoiceCall: "Start voice call",
  retryVoiceCall: "Retry voice call",
  muteMicrophone: "Mute microphone",
  unmuteMicrophone: "Unmute microphone",
  hangUp: "Hang up",
  agentCantHear: "The agent can't hear you right now: speech recognition isn't working.",
  agentCantAnswer: "The agent can't answer right now: its model isn't working.",
  agentCantSpeak: "The agent can't speak right now: its voice isn't working.",
  agentFailed: "Something went wrong on the agent's side.",
};

/** The words both views show: `coreAgentStrings`, or an app's own. */
export type CoreAgentStrings = {
  readonly [Key in keyof typeof coreAgentStrings]: (typeof coreAgentStrings)[Key];
};
