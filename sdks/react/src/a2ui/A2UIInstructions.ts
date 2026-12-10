// What teaches an agent's model to write A2UI, loading the A2UI core as it is first asked for:
// importing it, or the renderer, loads neither the core nor the catalog.
import type {
  a2uiInstructions as writeA2UIInstructions,
  a2uiProblems as findA2UIProblems,
} from "@stream-io/stream-agents/react/a2ui";

/**
 * The instructions that teach an agent's model to write A2UI with the basic catalog and the
 * app's components, in Markdown: how a reply carries its UI, the protocol, the catalog's
 * guidelines and the catalog itself with the app's components, then what `config` adds. Give
 * them to the agent's backend, as the part of its instructions about UI. Rejects with an
 * `A2UIInstructionsError` when an example would not render. Loads the A2UI core the first time.
 */
export const a2uiInstructions: typeof writeA2UIInstructions = async (config = {}) =>
  (await import("./instructions.js")).a2uiInstructions(config);

/**
 * What is wrong with the A2UI messages of `text`, such as an agent's example, for the catalog
 * `config` makes, or nothing when they render as written. Loads the A2UI core the first time.
 */
export const a2uiProblems: typeof findA2UIProblems = async (text, config = {}) =>
  (await import("./instructions.js")).a2uiProblems(text, config);
