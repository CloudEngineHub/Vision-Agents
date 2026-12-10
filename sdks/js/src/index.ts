/**
 * The JavaScript client for the Stream acceleration backend.
 *
 * Everything here runs in a browser and on a server. What only a server may do is not a
 * matter of which file it is in but of what it is authenticated as: a `Backend` holding an
 * API secret reaches every operation, and one holding a user's token reaches the
 * conversations that user owns and nothing about how an agent is configured.
 *
 * Reading an agent directory needs a filesystem, so `loadFolder` lives in
 * `@stream-io/stream-agents/node`.
 */

export {
  Backend,
  DEFAULT_URL,
  VERSION,
  type BackendOptions,
  type StreamCredentials,
  type StreamUser,
  type TokenSource,
  type UserTokenOptions,
  type VerifiedToken,
  type WebSocketConstructor,
  type WebSocketLike,
} from "./backend.js";

export {
  Client,
  type ClientOptions,
  type Method,
  type PathsWith,
  type RequestOptions,
  type Result,
  type Schemas,
} from "./client.js";

export {
  agentsLoggerSystem,
  LogLevelEnum,
  type AgentsLoggerScope,
  type ConfigureLoggersOptions,
  type LogLevel,
  type Sink,
} from "./logger.js";

export { AgentHandle } from "./handle.js";

export {
  Connections,
  type Authorization,
  type AuthorizationOptions,
  type Connection,
  type ConnectionFilter,
  type ConnectionOptions,
  type ConnectionUser,
} from "./connections.js";

export { Memories } from "./memories.js";

export { SimulationRuns, Simulations, type SimulationRunQuery } from "./simulations.js";
export { ScheduledTasks, type ScheduledTaskQuery } from "./scheduled-tasks.js";
export { Router, type RouterOptions } from "./router.js";

export {
  SpendLimits,
  type GrantFilter,
  type GrantSpec,
  type LimitFilter,
  type LimitInterval,
  type LimitLevel,
  type LimitReset,
  type LimitSpec,
  type LimitSubject,
  type LimitTarget,
  type SubjectIds,
} from "./spend-limits.js";
export { Teams, type TeamLimit, type TeamLimitTarget } from "./teams.js";
export { USD, type Amount } from "./usd.js";

export {
  Sessions,
  type CreateSessionOptions,
  type SessionFilter,
  type SessionQuery,
  type SessionSearch,
  type SessionSort,
  type SessionSortField,
  type SessionSpec,
} from "./sessions.js";

export {
  AgentResponse,
  Items,
  Responses,
  type AudioSource,
  type BranchResponseOptions,
  type Branching,
  type CreateResponseOptions,
  type ImageSource,
  type ResponseRef,
  type UIAction,
} from "./responses.js";

export {
  branchErrorOf,
  supportBranchOf,
  type BranchErrorCode,
  type RewoundTo,
  type SupportBranch,
} from "./branches.js";

export {
  browserStore,
  claimGuestUser,
  forgetGuest,
  guestUser,
  type Guest,
  type GuestStore,
  type GuestUserOptions,
} from "./guests.js";

export {
  CallFailedError,
  CallNotHeldError,
  ConfigurationError,
  EventsOverrunError,
  HostingRefusedError,
  NoCallError,
  NoFrames,
  RouterError,
  SocketClosedError,
  SocketSilentError,
  StreamAgentsError,
  ToolCallNotYoursError,
  UnnamedTurnError,
  type RouterErrorType,
} from "./errors/index.js";

export {
  Socket,
  flag,
  text,
  type Frame,
  type Message,
} from "./socket.js";

export {
  ToolCallContext,
  ToolOutput,
  type ToolOutputPart,
  Tools,
  type ParameterSchema,
  type StandardIssue,
  type StandardToolSchema,
  type Tool,
  type ToolApproval,
  type ToolCallFields,
  type ToolCallUpdate,
  type ToolConversation,
  type ToolLine,
  type ToolUser,
  type ToolsOptions,
} from "./tools.js";

export { LiveReasoning } from "./reasoning.js";
export {
  compileUIPrompt,
  uiPascalName,
  validateOpenUIProgram,
  type UIBlueprint,
  type UIDeclaration,
  type UIPortableComponent,
} from "./ui-catalog.js";

export {
  RECONNECT_DEFAULTS,
  setNetworkSource,
  type ConnectionState,
  type NetworkSource,
  type ReconnectOptions,
  type Resumption,
} from "./reconnect.js";
export { toolCallTitle, turnToolCalls, type ToolCallStatus } from "./tool-calls.js";
export { mergeOpenUIStatements } from "./openui-program.js";
export {
  type ReasoningStep,
  type ToolCallStep,
  type TranscriptCaptureStatus,
  type TranscriptFinality,
  type Turn,
  type TurnStep,
  type TurnUI,
} from "./conversation.js";
export { isLive } from "./session-state.js";
export type {
  AgentFailure,
  ClientState,
  DispatchState,
  SessionActivity,
  SessionState,
  ToolCall,
} from "./state-types.js";

export {
  CameraFrames,
  type CameraFrame,
  type CameraTrackSampler,
  registerCameraTrackSampler,
} from "./frames.js";

export type { ChatClient, StreamClients, VideoClient } from "./stream.js";

export {
  Session,
  Voice,
  connectorScopeRequiredOf,
  type ConnectorScopeRequired,
  type ForkOptions,
  type Participant,
  type AttachOptions,
  type ResumeOptions,
  type SessionChat,
  type SessionEvent,
  type SessionOptions,
  type SessionVideo,
  type ToolApprovalRequest,
  type ToolDecision,
} from "./session.js";

export {
  Speech,
  type HeardSpeech,
  type SpeechOptions,
  type SpeechSnapshot,
} from "./speech.js";

export {
  Agent,
  daytona,
  userIdOf,
  type AgentOptions,
  type CallOptions,
  type ChatOptions,
  type ConnectorDeclaration,
  type Declaration,
  type Folder,
  type Harness,
  type Pipeline,
  type Sandbox,
  type Skill,
  type SyncStamp,
} from "./agent.js";

export {
  DEFAULT_CALL_TYPE,
  DEFAULT_MONITOR_URL,
  Edge,
  type Call,
  type EdgeOptions,
  type User,
} from "./edge.js";

export type { InboundCall, InboundImage, InboundMessage } from "./inbound.js";

export {
  Dispatch,
  type CallHandler,
  type DispatchOptions,
  type HostOptions,
  type MessageHandler,
} from "./dispatch.js";
