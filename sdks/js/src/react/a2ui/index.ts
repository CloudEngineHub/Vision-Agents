// The A2UI runtime the React views share: reading a reply's messages, the catalogs and what an
// agent is told, the surfaces of each reply and what the person does in them, and what the
// views of the basic catalog's components read. Each platform draws the surfaces.
export { a2uiBasicCatalogDocument } from "./basic-catalog.js";
export { A2UI_DEFAULT_CATALOG_ID, A2UI_LEGACY_CATALOG_ID } from "./app-catalog.js";
export { type A2UICatalogsOptions } from "./catalogs.js";
export { A2UIEngineContext, A2UIReplyContext } from "./contexts.js";
export {
  A2UI_OPEN_URL_SCHEMES,
  A2UIEngine,
  type A2UIEngineOptions,
  type A2UIRendererCoreOptions,
  createA2UIRendererCore,
} from "./engine.js";
export { useReplyState, useSignalValue } from "./hooks.js";
export { type A2UIEngineKit, a2uiEngineKit } from "./kit.js";
export {
  A2UI_PROTOCOL_OVERVIEW,
  type A2UIInstructionsConfig,
  A2UIInstructionsError,
} from "./instructions.js";
export { a2uiInstructions, a2uiProblems } from "./instructions-text.js";
export {
  type A2UIAccessibility,
  a2uiAccessibilityOf,
  type A2UIChoiceOption,
  a2uiEmit,
  choiceOptionsOf,
  errorsOf,
  followUpPlaceOf,
  textOf,
} from "./parts.js";
export { type A2UIError, type RendererError } from "./errors.js";

export { keepSecretPath, withSecretsMasked } from "./secrets.js";
export { A2UI_VERSION } from "./stream.js";
