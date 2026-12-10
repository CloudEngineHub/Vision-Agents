// The shared exports of `@stream-io/stream-agents/react/a2ui-engine` this package hands on for
// a2ui, without the A2UI core, which loads only once a reply shows A2UI.
export {
  A2UI_DEFAULT_CATALOG_ID,
  A2UI_LEGACY_CATALOG_ID,
  A2UI_PROTOCOL_OVERVIEW,
  A2UI_VERSION,
  type A2UIError,
  type A2UIInstructionsConfig,
  A2UIInstructionsError,
} from "@stream-io/stream-agents/react/a2ui-engine";

// Written on the A2UI core, which loads the first time they are asked for.
export { a2uiInstructions, a2uiProblems } from "../a2ui/A2UIInstructions.js";
