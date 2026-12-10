// The shared exports of `@stream-io/stream-agents/react/a2ui` this package hands on for a2ui.
import { A2UI_LEGACY_CATALOG_ID } from "@stream-io/stream-agents/react/a2ui";

export {
  A2UI_DEFAULT_CATALOG_ID,
  A2UI_LEGACY_CATALOG_ID,
  A2UI_PROTOCOL_OVERVIEW,
  A2UI_VERSION,
  type A2UIError,
  type A2UIInstructionsConfig,
  A2UIInstructionsError,
  a2uiInstructions,
  a2uiProblems,
} from "@stream-io/stream-agents/react/a2ui";

/**
 * The id the web views named the catalog with the app's components by. A renderer on the
 * default id draws surfaces that name it too.
 *
 * @deprecated Use `A2UI_LEGACY_CATALOG_ID`, the same id.
 */
export const A2UI_WEB_CATALOG_ID = A2UI_LEGACY_CATALOG_ID;
