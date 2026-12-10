// What an engine makes a reply's surfaces with: the A2UI core, behind the catalogs and each
// reply's state. A view package that loads the core late, as the web's does, reaches it only
// through its own lazily loaded module; one that doesn't mind loading it at once imports it here.
import { a2uiCatalogsOf } from "./catalogs.js";
import { A2UIReplyState } from "./reply-state.js";

/** The catalogs and each reply's state, on the A2UI core: what `A2UIEngine.engineKit` gives. */
export const a2uiEngineKit = { A2UIReplyState, a2uiCatalogsOf };

export type A2UIEngineKit = typeof a2uiEngineKit;
