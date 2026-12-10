import React, { useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { StyleSheet, View } from "react-native";

import {
  type AIUIDocument,
  aiUIDocumentText,
  type AIUIHost,
  aiUIMediaSource,
  type AIUIMediaURL,
  aiUIPublicMediaURL,
  type AIUIRenderer,
} from "@stream-io/stream-agents/react";
import {
  A2UI_OPEN_URL_SCHEMES,
  A2UIEngine,
  A2UIEngineContext,
  a2uiEngineKit,
  type A2UIEngineKit,
  type A2UIError,
  a2uiInstructions,
  A2UIReplyContext,
  createA2UIRendererCore,
} from "@stream-io/stream-agents/react/a2ui";

import { A2UIPlaceholder } from "./A2UIPlaceholder";
import { A2UISurfaceView } from "./A2UISurface";
import { A2UI_BASIC_COMPONENTS } from "./components/basicComponents";
import type { A2UIComponents, A2UIIcons } from "./components/types";

import { primitives } from "../internal/tokens";
import { useAgentTheme } from "../theme";

export type A2UIRendererOptions = {
  /**
   * The id the agent names the catalog with the app's components by. A surface naming the
   * basic catalog shows them too, and a surface naming none is made with this one.
   */
  catalogId?: string;
  /**
   * The views of the basic catalog's components to use instead of the default ones, by their
   * A2UI type, such as `{ Card: MyCard }`. Each gets what the agent wrote for it, resolved.
   */
  components?: A2UIComponents;
  /**
   * The app's icons for the names A2UI's Icon takes, such as `{ shoppingCart: MyCartIcon }`, over
   * the Material icons it draws by default. An app's own names work too, when its agent is told
   * them.
   */
  icons?: A2UIIcons;
  /**
   * What the app tells the model before A2UI's own instructions in `capabilities`, such as which
   * answers to write as UI.
   */
  instructions?: string;
  /** The locale numbers and dates are formatted in. The device's by default. */
  locale?: string;
  /**
   * Decides what an Image, Video or AudioPlayer loads for the link the agent wrote: the address
   * to load, or `null` not to load it. By default only public web links load, never addresses on
   * the person's network, such as `192.168.1.1` or `localhost`.
   */
  mediaUrl?: AIUIMediaURL;
  /**
   * The basic catalog's components and functions this renderer leaves out, such as `['Video']`.
   * The agent's instructions leave them out too, and a reply that places one shows the rest. An
   * app's component may then take the name of one it leaves out.
   */
  removing?: string[];
  /**
   * Tells the app what went wrong in a reply's A2UI, such as a message that isn't JSON or a
   * component the catalog doesn't have, with the reply's id. The rest of the reply's UI still
   * shows. What is wrong with the renderer rather than a reply, such as an app's component that
   * can't join the catalog, comes without an id. Logged by default.
   */
  onError?: (error: A2UIError, messageId?: string) => void;
};

/** A reply's surfaces, following its document as the agent writes it. */
const A2UIReplyContent = ({
  document,
  engine,
  messageId,
}: {
  document: AIUIDocument;
  engine: NativeA2UIEngine;
  messageId: string;
}) => {
  const reply = engine.replyOf(document, messageId);
  const source = aiUIDocumentText(document);
  const { isStreaming } = document;
  useLayoutEffect(() => {
    reply.update(source, isStreaming);
  }, [isStreaming, reply, source]);
  const surfaces = useSyncExternalStore(reply.subscribe, reply.surfaces);
  const theme = useAgentTheme();
  const replyContext = useMemo(() => ({ isStreaming, messageId }), [isStreaming, messageId]);
  if (surfaces.length === 0) return isStreaming ? <A2UIPlaceholder /> : null;
  return (
    <A2UIEngineContext.Provider value={engine}>
      <A2UIReplyContext.Provider value={replyContext}>
        <View style={[styles.surfaces, theme.a2ui?.surfaces]}>
          {surfaces.map((surface) => (
            <A2UISurfaceView key={surface.id} surface={surface} />
          ))}
        </View>
      </A2UIReplyContext.Provider>
    </A2UIEngineContext.Provider>
  );
};

/** The engine of a conversation's A2UI, drawing the basic catalog's components natively. */
export class NativeA2UIEngine extends A2UIEngine {
  readonly components: A2UIComponents;
  readonly icons: A2UIIcons;
  readonly mediaUrl: AIUIMediaURL;

  constructor(host: AIUIHost, options: A2UIRendererOptions) {
    super(host, {
      catalogId: options.catalogId,
      locale: options.locale,
      onError: options.onError,
      // Native links open only as the specification lists them, the app's `open` included.
      openUrlSchemes: A2UI_OPEN_URL_SCHEMES,
      remove: options.removing,
    });
    // The basic catalog's views, the app's own over them.
    this.components = { ...A2UI_BASIC_COMPONENTS, ...options.components };
    this.icons = options.icons ?? {};
    this.mediaUrl = options.mediaUrl ?? aiUIPublicMediaURL;
  }

  // React Native loads the A2UI core with the renderer.
  protected override engineKit(): A2UIEngineKit {
    return a2uiEngineKit;
  }

  /** The address an Image, Video or AudioPlayer loads for a link the agent wrote, if any. */
  mediaSource(value: unknown) {
    return aiUIMediaSource(value, this.mediaUrl);
  }

  view(document: AIUIDocument, messageId: string) {
    // A finished reply whose A2UI made no surface shows its text instead, once that is known.
    if (this.showsNothing(document, messageId)) return null;
    return <A2UIReplyContent document={document} engine={this} messageId={messageId} />;
  }
}

/**
 * The renderer of [A2UI](https://a2ui.org) 1.0 for `AIUIHost`, on the A2UI core
 * (`@a2ui/web_core`), with the basic catalog's components drawn natively. The app's components
 * join its catalog, so the agent places them like the basic catalog's own.
 */
export const createA2UIRenderer = (options: A2UIRendererOptions = {}): AIUIRenderer =>
  createA2UIRendererCore(
    {
      catalogId: options.catalogId,
      instructions: options.instructions,
      onError: options.onError,
      remove: options.removing,
    },
    (host) => new NativeA2UIEngine(host, options),
    a2uiInstructions,
  );

const styles = StyleSheet.create({
  surfaces: { gap: primitives.spacingSm },
});
