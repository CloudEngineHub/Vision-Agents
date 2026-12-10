// The part of the A2UI renderer that draws with `@a2ui/react`. It loads in the browser when a
// reply first shows A2UI, because the package's basic catalog defines custom elements, which a
// server cannot, and is of no use to an app whose agent never writes A2UI.
import { type ReactNode, useContext, useMemo, useSyncExternalStore } from "react";
import {
  A2uiSurface,
  createBinderlessComponentImplementation,
  createComponentImplementation,
  type ReactA2uiComponentProps,
} from "@a2ui/react";
import {
  type ComponentApi,
  type ComponentContext,
  effect,
  getValue,
  peekValue,
} from "@a2ui/web_core";
import { basicCatalog } from "@a2ui/web_core/catalogs/basic/v1";
import {
  type AIUIComponent,
  AIUIComponentView,
  type AIUIDocument,
  aiUIDocumentText,
  useIsomorphicLayoutEffect,
} from "@stream-io/stream-agents/react";
import {
  type A2UICatalogsOptions,
  a2uiEmit,
  A2UIEngineContext,
  a2uiEngineKit,
  A2UIReplyContext,
  withSecretsMasked,
} from "@stream-io/stream-agents/react/a2ui";

// The A2UI core the engine makes catalogs and replies' states with, loaded with this runtime.
export { a2uiEngineKit };

import { A2UIPlaceholder } from "./A2UIPlaceholder.js";
import type { WebA2UIEngine } from "./A2UIRenderer.js";
import { STREAM_BASIC_COMPONENTS } from "./basicComponents.js";

// The declared parameters of an app's component as the agent wrote them, bindings and functions
// worked out, following the data model and the component's updates.
const useResolvedArguments = (context: ComponentContext, names: string[]) => {
  const namesKey = names.join("\u0000");
  const store = useMemo(() => {
    const declared = namesKey.split("\u0000");
    const signalOf = () => {
      const { properties } = context.componentModel;
      const written = Object.fromEntries(
        declared
          .filter((name) => name in properties)
          .map((name) => [name, properties[name]]),
      );
      return context.dataContext.resolveSignal<Record<string, unknown>>(written);
    };
    let value: Record<string, unknown> = {};
    try {
      value = peekValue(signalOf()) ?? {};
    } catch {
      value = {};
    }
    return {
      get: () => value,
      subscribe: (onChange: () => void) => {
        let stop = () => undefined as void;
        const watch = () => {
          stop();
          try {
            const signal = signalOf();
            stop = effect(() => {
              value = getValue(signal) ?? {};
              onChange();
            });
          } catch {
            value = {};
            onChange();
          }
        };
        watch();
        const updates = context.componentModel.onUpdated.subscribe(watch);
        return () => {
          stop();
          updates.unsubscribe();
        };
      },
    };
  }, [context, namesKey]);
  return useSyncExternalStore(store.subscribe, store.get);
};

// One of the app's components where the agent placed it in a reply's surface.
const PlacedComponent = ({
  component,
  context,
  engine,
}: {
  component: AIUIComponent;
  context: ComponentContext;
  engine: WebA2UIEngine;
}) => {
  const reply = useContext(A2UIReplyContext);
  const args = withSecretsMasked(
    context,
    useResolvedArguments(
      context,
      component.definition.parameters.map(({ name }) => name),
    ),
  );
  if (!reply) return null;
  const { messageId } = reply;
  return (
    <AIUIComponentView
      args={args}
      component={component}
      context={{
        emit: a2uiEmit(engine.host, messageId, component.definition.name),
        host: engine.host,
        isStreaming: reply.isStreaming,
        messageId,
      }}
    />
  );
};

type BasicView = (rendered: ReactA2uiComponentProps<Record<string, unknown>>) => ReactNode;

// A basic component's view that shows none of what the person typed into an obscured field: a
// text the agent bound to one, such as a button's label reading a password, shows as bullets.
const showingNoSecrets =
  (View: BasicView): BasicView =>
  (rendered) => {
    const props = withSecretsMasked(rendered.context, rendered.props);
    if (props === rendered.props) return View(rendered);
    const masked = { buildChild: rendered.buildChild, context: rendered.context, props };
    // Read only if the view reads it, as `@a2ui/react` hands it over.
    Object.defineProperty(masked, "metadata", { enumerable: true, get: () => rendered.metadata });
    return View(masked);
  };

/**
 * The catalog's components as `@a2ui/react` draws them: each basic component the app's way
 * where it draws one, else Stream's where Stream draws it, else A2UI's own element, and the
 * app's components with their views.
 */
export const catalogViews = (
  engine: WebA2UIEngine,
): Pick<A2UICatalogsOptions, "appComponent" | "basicComponent"> => ({
  appComponent: (api, component) =>
    createBinderlessComponentImplementation(api as never, ({ context }) => (
      <PlacedComponent component={component} context={context} engine={engine} />
    )) as unknown as ComponentApi,
  basicComponent: (api) => {
    // A2UI's own, with the schema its element reads.
    const entry = (basicCatalog.components.get(api.name) as ComponentApi | undefined) ?? api;
    const view =
      (engine.basicComponents[api.name as never] as unknown) ?? STREAM_BASIC_COMPONENTS[api.name];
    return view
      ? (createComponentImplementation(
          entry as never,
          showingNoSecrets(view as BasicView) as never,
        ) as unknown as ComponentApi)
      : entry;
  },
});

/** A reply's surfaces, following its document as the agent writes it. */
export const A2UIReplyContent = ({
  document,
  engine,
  messageId,
}: {
  document: AIUIDocument;
  engine: WebA2UIEngine;
  messageId: string;
}) => {
  const reply = engine.replyOf(document, messageId);
  const source = aiUIDocumentText(document);
  const { isStreaming } = document;
  useIsomorphicLayoutEffect(() => {
    reply.update(source, isStreaming);
  }, [isStreaming, reply, source]);
  const surfaces = useSyncExternalStore(reply.subscribe, reply.surfaces);
  const replyContext = useMemo(
    () => ({ isStreaming, messageId }),
    [isStreaming, messageId],
  );
  if (surfaces.length === 0) return isStreaming ? <A2UIPlaceholder /> : null;
  return (
    <A2UIEngineContext.Provider value={engine}>
      <A2UIReplyContext.Provider value={replyContext}>
        <div className="str-agents__a2ui">
          {surfaces.map((surface) => (
            <div className="str-agents__a2ui__surface" key={surface.id}>
              <A2uiSurface surface={surface as never} />
            </div>
          ))}
        </div>
      </A2UIReplyContext.Provider>
    </A2UIEngineContext.Provider>
  );
};

/** What the renderer's entry reaches once the runtime loads. */
export type A2UIRuntime = {
  A2UIReplyContent: typeof A2UIReplyContent;
  a2uiEngineKit: typeof a2uiEngineKit;
  catalogViews: typeof catalogViews;
};
