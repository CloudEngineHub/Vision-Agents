// What configures the A2UI instructions and says an example would not render, free of the A2UI
// core: the instructions themselves are written by `./instructions-text.js`, on the core, which a
// view that loads the core late imports only then.
import { A2UI_PROTOCOL } from "../../generated/a2ui.js";
import type { AIUIComponent } from "../generative-ui/component.js";
import type { AIUIComponentDefinition } from "../generative-ui/component-definition.js";
import type { AIUIClientToolDefinition } from "../generative-ui/tools.js";

/**
 * What an agent is told to write replies' UI in A2UI with: the basic catalog, or the part of it
 * `keep` names, with the app's components, and what the app adds. The same as the
 * `prompt.json` StreamChatA2UI's instructions are written from.
 */
export type A2UIInstructionsConfig = {
  /** The id of the catalog with the app's components, as the renderer names it. */
  catalogId?: string | undefined;
  /** The app's components, or their portable definitions, such as a `UIComponents.json`. */
  components?: (AIUIComponent | AIUIComponentDefinition)[] | undefined;
  /**
   * Replies with their UI, as the agent should write them. Each block must render with the
   * catalog, or no instructions are written: a broken example teaches the model broken UI.
   */
  examples?: string[] | undefined;
  /** The info string of a reply's UI block, as the agents router reads it. */
  fence?: string | undefined;
  /** The basic catalog's components and functions to describe; all of them when absent. */
  keep?: string[] | undefined;
  /** Guidance on using the app's components. */
  notes?: string[] | undefined;
  /** What the model is told first, such as which answers to write as UI. */
  preamble?: string | undefined;
  /**
   * The basic catalog's components and functions to leave out, after `keep`, such as those the
   * app's renderer leaves out. An app's component may then take the name of one it leaves out.
   */
  remove?: string[] | undefined;
  /** @deprecated The same as `remove`, its former name in React Native. */
  removing?: string[] | undefined;
  /** Rules added after the protocol's. */
  rules?: string[] | undefined;
  /**
   * The app's tools the agent can call from the UI it writes, as functions of the catalog, each
   * run on the person's device.
   */
  tools?: AIUIClientToolDefinition[] | undefined;
};

/** The A2UI an example holds that would not render, and why. */
export class A2UIInstructionsError extends Error {
  readonly problems: string[];

  constructor(problems: string[]) {
    super(`An example's A2UI would not render:\n${problems.join("\n")}`);
    this.name = "A2UIInstructionsError";
    this.problems = problems;
  }
}

/** A description of the A2UI v1.0 messages and the rules that keep what they make valid. */
export const A2UI_PROTOCOL_OVERVIEW = A2UI_PROTOCOL.trimEnd();
