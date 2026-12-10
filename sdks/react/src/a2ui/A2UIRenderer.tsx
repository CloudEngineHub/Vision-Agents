import { type ComponentPropsWithoutRef, type ComponentType } from "react";
import type { AIUIDocument, AIUIRenderer } from "@stream-io/stream-agents/react";
import {
  A2UIEngine,
  type A2UIEngineKit,
  type A2UIError,
  createA2UIRendererCore,
} from "@stream-io/stream-agents/react/a2ui-engine";

import type { AIUIHost } from "../generative-ui/AIUIHost.js";
import {
  type AIUIMediaURL,
  aiUIPublicMediaURL,
} from "../generative-ui/AIUIMedia.js";
import {
  AIUIRuntimeLoader,
  AIUIRuntimeView,
} from "../generative-ui/AIUIRuntimeLoader.js";
import { a2uiInstructions } from "./A2UIInstructions.js";
import { A2UIPlaceholder } from "./A2UIPlaceholder.js";
// Types only: the runtime, with `@a2ui/react`, loads in the browser when a reply first shows
// A2UI.
import type { ReactA2uiComponentProps } from "@a2ui/react";
import type { A2UIRuntime } from "./runtime.js";

/** The components of A2UI's basic catalog, each of which an app can draw its own way or leave out. */
export type A2UIBasicComponentName =
  | "AudioPlayer"
  | "Button"
  | "Card"
  | "CheckBox"
  | "ChoicePicker"
  | "Column"
  | "DateTimeInput"
  | "Divider"
  | "Icon"
  | "Image"
  | "List"
  | "Modal"
  | "Row"
  | "Slider"
  | "Tabs"
  | "Text"
  | "TextField"
  | "Video";

/**
 * An app's view of one of the basic catalog's components, as `@a2ui/react` places it: with
 * `props` worked out from what the agent wrote, `buildChild` to place its children by id, and
 * the component's `context`.
 */
export type A2UIBasicComponent = ComponentType<
  ReactA2uiComponentProps<Record<string, unknown>>
>;

export type A2UIRendererOptions = {
  /**
   * The basic catalog's components to draw the app's way, by name, or `null` to leave one out
   * of the catalog and the agent's instructions, such as `{ Video: null }`.
   */
  basicComponents?: Partial<Record<A2UIBasicComponentName, A2UIBasicComponent | null>> | undefined;
  /**
   * The id the agent names the catalog with the app's components by. A surface naming the
   * basic catalog shows them too, and a surface naming none is made with this one.
   */
  catalogId?: string | undefined;
  /**
   * The icon font the page loads, such as `'Material Symbols Outlined'`, for the icons of A2UI's
   * Icon that neither `icons` nor the package draws. Without one, such an icon shows nothing.
   */
  iconFont?: string | undefined;
  /**
   * The app's icons for the names A2UI's Icon takes, such as `shoppingCart`, over the
   * package's own, which draw a dozen of the 60 names, such as `close`, `check` and `send`.
   */
  icons?: Partial<Record<string, ComponentType<ComponentPropsWithoutRef<"svg">>>> | undefined;
  /**
   * What the app tells the agent's model about writing its UI, such as when to answer with UI,
   * ahead of A2UI's own instructions in `capabilities`.
   */
  instructions?: string | undefined;
  /**
   * What an image, video or sound the agent links to loads: the URL, another, or `null` not to
   * load it. Public web links and the page's own site load by default (`aiUIPublicMediaURL`).
   */
  mediaUrl?: AIUIMediaURL | undefined;
  /**
   * Tells the app what went wrong in a reply's A2UI, such as a message that isn't JSON or a
   * component the catalog doesn't have, with the reply's id. The rest of the reply's UI still
   * shows. What is wrong with the renderer rather than a reply, such as an app's component that
   * can't join the catalog or a runtime that couldn't load, comes without an id. Logged by
   * default.
   */
  onError?: ((error: A2UIError, messageId?: string) => void) | undefined;
};

/**
 * Shows the A2UI of one conversation, with `@a2ui/react`, which loads when a reply first shows
 * A2UI. Each reply's surfaces are its own, kept for as long as the host keeps the engine, so what
 * the person entered survives scrolling.
 */
export class WebA2UIEngine extends A2UIEngine {
  readonly basicComponents: NonNullable<A2UIRendererOptions["basicComponents"]>;
  readonly iconFont?: string | undefined;
  readonly icons?: A2UIRendererOptions["icons"] | undefined;
  /** What an image, video or sound the agent links to loads. */
  readonly mediaURL: AIUIMediaURL;
  /** Loads the runtime, `@a2ui/react`, when a reply first shows A2UI. */
  readonly loader: AIUIRuntimeLoader<A2UIRuntime>;

  constructor(host: AIUIHost, options: A2UIRendererOptions) {
    super(host, {
      catalogId: options.catalogId,
      onError: options.onError,
      remove: removedOf(options),
    });
    this.basicComponents = options.basicComponents ?? {};
    this.iconFont = options.iconFont;
    this.icons = options.icons;
    this.mediaURL = options.mediaUrl ?? aiUIPublicMediaURL;
    this.loader = new AIUIRuntimeLoader(
      host,
      () => import("./runtime.js"),
      (error) =>
        this.report({
          code: "EXECUTION_ERROR",
          message: `The A2UI renderer couldn't load: ${String(error)}`,
        }),
    );
  }

  view(document: AIUIDocument, messageId: string) {
    if (this.loader.showsText(document)) return null;
    // A finished reply whose A2UI made no surface shows its text instead, once that is known.
    if (this.loader.runtime && this.showsNothing(document, messageId)) return null;
    return (
      <AIUIRuntimeView
        loader={this.loader}
        placeholder={<A2UIPlaceholder />}
        render={({ A2UIReplyContent }) => (
          <A2UIReplyContent document={document} engine={this} messageId={messageId} />
        )}
      />
    );
  }

  // The A2UI core, which loads with the runtime: the catalogs and a reply's surfaces are made
  // only once it has, as a reply's surfaces first show.
  protected override engineKit(): A2UIEngineKit {
    const runtime = this.loader.runtime;
    if (!runtime) throw new Error("A reply's A2UI was made before the A2UI runtime loaded");
    return runtime.a2uiEngineKit;
  }

  // The basic catalog's components and the app's as `@a2ui/react` draws them: the catalogs are
  // made once the runtime has loaded, as a reply's surfaces first show.
  protected override catalogViews() {
    return this.loader.runtime?.catalogViews(this) ?? {};
  }
}

// The basic catalog's components the app leaves out.
const removedOf = (options: A2UIRendererOptions) =>
  Object.entries(options.basicComponents ?? {})
    .filter(([, view]) => view === null)
    .map(([name]) => name);

/**
 * The renderer of [A2UI](https://a2ui.org) 1.0 for `AIUIHost`, on the official A2UI packages
 * (`@a2ui/web_core` and `@a2ui/react`, which the app installs). The app's components join its
 * catalog, so the agent places them like the basic catalog's own. The counterpart of
 * `A2UIRenderer` in StreamChatA2UI.
 */
export const createA2UIRenderer = (options: A2UIRendererOptions = {}): AIUIRenderer =>
  createA2UIRendererCore(
    {
      catalogId: options.catalogId,
      instructions: options.instructions,
      onError: options.onError,
      remove: removedOf(options),
    },
    (host) => new WebA2UIEngine(host as AIUIHost, options),
    a2uiInstructions,
  );
