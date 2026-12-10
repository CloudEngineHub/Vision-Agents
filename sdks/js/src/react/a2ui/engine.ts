// What every platform's A2UI renderer is made of but its views: the engine that keeps each
// reply's surfaces, and the renderer that tells the agent's backend how to write them.
import type { Catalog, ComponentApi } from "@a2ui/web_core";
import type { ReactNode } from "react";

import type { AIUIComponent } from "../generative-ui/component.js";
import { type AIUIDocument, aiUIDocumentText } from "../generative-ui/documents.js";
import type { AIUIHost } from "../generative-ui/host.js";
import type { AIUIEngine, AIUIRenderer } from "../generative-ui/renderer.js";
import type { AIUIClientToolDefinition } from "../generative-ui/tools.js";
import { A2UI_DEFAULT_CATALOG_ID, a2uiTypeName } from "./app-catalog.js";
import type { A2UICatalogsOptions } from "./catalogs.js";
import { type A2UIError, reportA2UIError } from "./errors.js";
import type { a2uiInstructions } from "./instructions-text.js";
import type { A2UIEngineKit } from "./kit.js";
import type { A2UIReplyState } from "./reply-state.js";
import { A2UI_VERSION, supportsA2UIVersion } from "./stream.js";

/** What an A2UI engine is made with, whatever draws its surfaces. */
export type A2UIEngineOptions = {
  /**
   * The id the agent names the catalog with the app's components by. A surface naming the
   * basic catalog shows them too, and a surface naming none is made with this one.
   */
  catalogId?: string | undefined;
  /** The locale numbers and dates are formatted in. The device's by default. */
  locale?: string | undefined;
  /**
   * Tells the app what went wrong in a reply's A2UI, with the reply's id. What is wrong with
   * the renderer rather than a reply comes without an id. Logged by default.
   */
  onError?: ((error: A2UIError, messageId?: string) => void) | undefined;
  /** The basic catalog's components and functions the renderer leaves out. */
  remove?: string[] | undefined;
  /**
   * The only schemes the agent's `openUrl` may open, as `A2UI_OPEN_URL_SCHEMES` lists the
   * specification's. Without, every link goes to the host, which opens web and email links by
   * default and leaves the rest, such as the app's deep links, to the app's own `open`.
   */
  openUrlSchemes?: readonly string[] | undefined;
};

/**
 * Shows the A2UI of one conversation. Each reply's surfaces are its own, kept for as long as
 * the host keeps the engine, so what the person entered survives scrolling. Each platform
 * draws them with `view`, and may draw the catalog's components its own way with
 * `catalogViews`.
 */
export abstract class A2UIEngine implements AIUIEngine {
  readonly catalogId: string;
  readonly host: AIUIHost;
  /** Each reply's surfaces, by the reply's id. */
  readonly replies = new Map<string, A2UIReplyState>();

  private made?: Catalog<ComponentApi>[];
  private readonly engineOptions: A2UIEngineOptions;

  constructor(host: AIUIHost, options: A2UIEngineOptions) {
    this.host = host;
    this.engineOptions = options;
    this.catalogId = options.catalogId ?? A2UI_DEFAULT_CATALOG_ID;
  }

  /** The view of a reply's surfaces, or `null` to show its text. */
  abstract view(document: AIUIDocument, messageId: string): ReactNode | null;

  /**
   * The A2UI core the engine makes catalogs and replies' states with: `a2uiEngineKit`, from
   * `./kit.js`, imported where the platform loads it. Asked for only as a reply's surfaces are
   * made, so a platform that loads the core late gives it once loaded.
   */
  protected abstract engineKit(): A2UIEngineKit;

  /** The catalogs a reply's surfaces are made with, made once. */
  catalogs(): Catalog<ComponentApi>[] {
    this.made ??= this.engineKit().a2uiCatalogsOf({
      ...this.catalogViews(),
      catalogId: this.catalogId,
      components: this.host.components,
      locale: this.engineOptions.locale,
      onComponentError: (component, error) =>
        this.report({
          code: "CATALOG_ERROR",
          message: `The component ${component.definition.name} can't join the catalog: ${error instanceof Error ? error.message : String(error)}`,
        }),
      onToolError: (tool, error) =>
        this.report({
          code: "CATALOG_ERROR",
          message: `The tool ${tool.name} can't join the catalog: ${error instanceof Error ? error.message : String(error)}`,
        }),
      openUrl: (url) => this.host.open(url),
      openUrlSchemes: this.engineOptions.openUrlSchemes,
      remove: this.engineOptions.remove,
      runTool: (name, args, options) => this.host.runTool(name, args, options),
      tools: this.host.toolDefinitions,
    });
    return this.made;
  }

  /** The app's component the agent places by its A2UI type, such as `PlaceCard`. */
  appComponent(type: string): AIUIComponent | undefined {
    return this.host.components.find(
      (component) => a2uiTypeName(component.definition.name) === type,
    );
  }

  /**
   * Tells the app what went wrong, after the current render: a reply's messages are applied
   * as it first shows, and an app may set state when told.
   */
  report(error: A2UIError, messageId?: string) {
    queueMicrotask(() => reportA2UIError(this.engineOptions.onError, error, messageId));
  }

  /** The surfaces of a reply, made with its messages so far the first time they are asked for. */
  replyOf(document: AIUIDocument, messageId: string) {
    let reply = this.replies.get(messageId);
    if (!reply) {
      reply = new (this.engineKit().A2UIReplyState)(this, messageId);
      this.replies.set(messageId, reply);
      reply.update(aiUIDocumentText(document), document.isStreaming);
    }
    return reply;
  }

  /** Whether a finished reply's A2UI made no surface, so its text shows instead. */
  showsNothing(document: AIUIDocument, messageId: string) {
    return !document.isStreaming && this.replyOf(document, messageId).surfaces().length === 0;
  }

  remove(messageId: string) {
    this.replies.get(messageId)?.dispose();
    this.replies.delete(messageId);
  }

  /**
   * How the platform draws the catalog's components, the basic catalog's and the app's: their
   * definitions, which the platform draws as it walks a surface, by default.
   */
  protected catalogViews(): Pick<A2UICatalogsOptions, "appComponent" | "basicComponent"> {
    return {};
  }
}

/** The links the A2UI specification's `openUrl` opens: web, email and phone links. */
export const A2UI_OPEN_URL_SCHEMES: readonly string[] = ["http", "https", "mailto", "tel"];

/** What every platform's A2UI renderer is made with. */
export type A2UIRendererCoreOptions = A2UIEngineOptions & {
  /**
   * What the app tells the agent's model about writing its UI, such as when to answer with UI,
   * ahead of A2UI's own instructions in `capabilities`.
   */
  instructions?: string | undefined;
};

/**
 * The renderer of [A2UI](https://a2ui.org) 1.0 for `AIUIHost`, with each conversation's engine
 * made by `createEngine`, which draws its surfaces the platform's way, and its instructions
 * written by `writeInstructions`: `a2uiInstructions`, or, for a platform that loads the A2UI core
 * late, a function that loads it then calls that. It tells the agent's
 * backend the fence, the catalog and the instructions for both, with the app's own instructions
 * first, so its model writes UI this renderer shows: without the instructions, when they can't
 * be written, the rest still goes.
 */
export const createA2UIRendererCore = (
  options: A2UIRendererCoreOptions,
  createEngine: (host: AIUIHost) => AIUIEngine,
  writeInstructions: typeof a2uiInstructions,
): AIUIRenderer => {
  const catalogId = options.catalogId ?? A2UI_DEFAULT_CATALOG_ID;
  return {
    capabilities: async (components: AIUIComponent[], tools: AIUIClientToolDefinition[] = []) => {
      const fence = `ui:a2ui@${A2UI_VERSION}`;
      let instructions: string | undefined;
      try {
        instructions = await writeInstructions({
          catalogId,
          components,
          fence,
          ...(options.instructions?.trim() ? { preamble: options.instructions.trim() } : {}),
          remove: options.remove,
          tools,
        });
      } catch (error) {
        reportA2UIError(options.onError, {
          code: "EXECUTION_ERROR",
          message: `The A2UI instructions couldn't be written: ${error instanceof Error ? error.message : String(error)}`,
        });
      }
      return {
        catalog_id: catalogId,
        fence,
        ...(instructions === undefined ? {} : { instructions }),
      };
    },
    createEngine,
    format: "a2ui",
    supports: supportsA2UIVersion,
  };
};
