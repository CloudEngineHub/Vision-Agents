// What a platform builds its A2UI renderer on without the A2UI core (`@a2ui/web_core`): the
// engine, the renderer's core, the catalog ids and the errors. A platform that loads the A2UI core
// late, as the web's does once a reply shows A2UI, imports this up front and `./react/a2ui`,
// which has the rest on the A2UI core, only then.
export { A2UI_DEFAULT_CATALOG_ID, A2UI_LEGACY_CATALOG_ID } from "./a2ui/app-catalog.js";
export { A2UIEngineContext, A2UIReplyContext } from "./a2ui/contexts.js";
export {
  A2UI_OPEN_URL_SCHEMES,
  A2UIEngine,
  type A2UIEngineOptions,
  type A2UIRendererCoreOptions,
  createA2UIRendererCore,
} from "./a2ui/engine.js";
export { type A2UIError, type RendererError } from "./a2ui/errors.js";
export {
  A2UI_PROTOCOL_OVERVIEW,
  type A2UIInstructionsConfig,
  A2UIInstructionsError,
} from "./a2ui/instructions.js";
export type { A2UIEngineKit } from "./a2ui/kit.js";
export { A2UI_VERSION } from "./a2ui/stream.js";
