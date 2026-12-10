// What the React views share for generative UI: the host, the formats' common types and checks,
// and the parts of a reply's UI that draw nothing of their own.
export {
  AI_UI_ACTION_MAX_BYTES,
  type AIUIAction,
  type AIUIActionJSON,
  aiUIActionJSON,
  aiUIActionProblem,
} from "./action.js";
export { decodeAIUIArguments } from "./arguments.js";
export {
  type AIUIComponent,
  type AIUIComponentContext,
  type AIUIComponentProps,
  AIUIComponentView,
  AIUIEntranceContext,
  defineAIUIComponent,
} from "./component.js";
export {
  type AIUIComponentDefinition,
  type AIUIComponentEvent,
  type AIUIJSONSchema,
  type AIUIParameter,
  AIUIParameterType,
  aiUIComponentDefinitionJSON,
  optionalAIUIParameter,
  parseAIUIComponentDefinition,
  requiredAIUIParameter,
} from "./component-definition.js";
export { type AIUIDocument, type AIUIFormat, aiUIDocumentOf, aiUIDocumentText } from "./documents.js";
export { AIUIErrorBoundary } from "./error-boundary.js";
export {
  aiUILinkScheme,
  aiUISentence,
  aiUITypeName,
  aiUIWords,
  isWebOrEmailLink,
  withoutSecretValues,
} from "./helpers.js";
export { AIUIHost, type AIUIHostOptions, useAIUIHostRefresh } from "./host.js";
export { aiUIMediaSource, aiUIPublicMediaURL, type AIUIMediaURL, isPublicWebURL } from "./media.js";
export { type AIUIEngine, type AIUIRenderer } from "./renderer.js";
export { AIUICascade, type AIUIStage, AIUIStageContext } from "./stage.js";
export {
  type AIUIClientTool,
  type AIUIClientToolDefinition,
  aiUIClientToolJSON,
  AIUIToolError,
} from "./tools.js";
