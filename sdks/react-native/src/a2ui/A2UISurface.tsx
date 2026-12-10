import React, {
  createContext,
  memo,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { type AccessibilityProps, View as RNView, type ViewProps } from "react-native";
import Animated from "react-native-reanimated";

import {
  type ComponentApi,
  type ComponentNode,
  isComponentNode,
  isWritable,
  NodeResolver,
  ResolvedBinding,
  type SurfaceModel,
} from "@a2ui/web_core";
import { AIUIComponentView, isRecord } from "@stream-io/stream-agents/react";
import {
  a2uiAccessibilityOf,
  a2uiEmit,
  A2UIEngineContext,
  A2UIReplyContext,
  keepSecretPath,
  useSignalValue,
  withSecretsMasked,
} from "@stream-io/stream-agents/react/a2ui";

import type { NativeA2UIEngine } from "./A2UIRenderer";

import { useAIUIComesIn, useAIUIEntrance } from "../generative-ui/AIUIEntrance";

const isPlainObject = (value: unknown): value is Record<string, unknown> => {
  if (!isRecord(value)) return false;
  const prototype = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
};

const viewValueOf = (value: unknown): unknown => {
  if (isComponentNode(value)) return value;
  if (value instanceof ResolvedBinding) return viewValueOf(value.value);
  if (Array.isArray(value)) return value.map(viewValueOf);
  if (isPlainObject(value)) return viewPropsOf(value);
  return value;
};

const noop = () => undefined;

// What a component's view reads: bindings as their values, with a setter for each one the person
// can change, named after it, such as `setValue` for `value`. Children stay nodes.
const viewPropsOf = (props: Record<string, unknown>) => {
  const view: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(props)) {
    if (value instanceof ResolvedBinding) {
      view[key] = viewValueOf(value.value);
      view[`set${key.charAt(0).toUpperCase()}${key.slice(1)}`] = isWritable(value)
        ? value.set
        : noop;
    } else view[key] = viewValueOf(value);
  }
  return view;
};

/** The engine of the surfaces below, as React Native draws them. */
export const useNativeA2UIEngine = () =>
  useContext(A2UIEngineContext) as NativeA2UIEngine | undefined;

/** The axis the parent of a part lays its children out on, which a part's weight grows along. */
export const A2UIAxisContext = createContext<"column" | "row">("column");

// What the agent tells assistive technology about a part, with its `accessibility`: what to call
// it, what more to say about it, whether to announce its changes, and whether to leave it out.
const accessibilityOf = (accessibility: unknown): AccessibilityProps => {
  const { description, hidden, label, live } = a2uiAccessibilityOf(accessibility);
  return {
    ...(label ? { accessibilityLabel: label } : {}),
    ...(description ? { accessibilityHint: description } : {}),
    ...(live ? { accessibilityLiveRegion: live } : {}),
    ...(hidden
      ? { accessibilityElementsHidden: true, importantForAccessibility: "no-hide-descendants" }
      : {}),
  };
};

// One of the app's components where the agent placed it, with the arguments it declares.
const PlacedComponent = ({
  node,
  props,
}: {
  node: ComponentNode;
  props: Record<string, unknown>;
}) => {
  const engine = useNativeA2UIEngine();
  const reply = useContext(A2UIReplyContext);
  const component = engine?.appComponent(node.type);
  const names = component?.definition.parameters.map(({ name }) => name);
  const args = useMemo(
    () =>
      Object.fromEntries(
        (names ?? []).filter((name) => name in props).map((name) => [name, props[name]]),
      ),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the names change with the component
    [component, props],
  );
  if (!engine || !reply || !component) return null;
  const { messageId } = reply;
  const { name } = component.definition;
  return (
    <AIUIComponentView
      args={args}
      component={component}
      context={{
        emit: a2uiEmit(engine.host, messageId, name),
        host: engine.host,
        isStreaming: reply.isStreaming,
        messageId,
      }}
    />
  );
};

/**
 * One part of a surface: its view from the basic catalog, or the app's component of its type,
 * coming in when it shows, with its weight and what the agent tells assistive technology. A part
 * whose type no catalog has, or that is still on its way, shows nothing, and one that holds other
 * parts, such as a card, shows once one of them does while the agent writes it.
 */
// The path of the data model a TextField writes what the person types to, when it is obscured,
// such as a password, which must never reach the agent.
const secretPathOf = (node: ComponentNode, resolved: Record<string, unknown>) => {
  if (node.type !== "TextField") return undefined;
  const variant =
    resolved.variant instanceof ResolvedBinding ? resolved.variant.value : resolved.variant;
  const { value } = resolved;
  return variant === "obscured" && value instanceof ResolvedBinding && isWritable(value)
    ? (node.context?.dataContext.resolvePath(value.path) ?? value.path)
    : undefined;
};

// Tells the part around a part that it shows.
const A2UIPartShowsContext = createContext<(() => void) | undefined>(undefined);

// Whether a part's props hold other parts, as a card's child or a column's children do.
const holdsParts = (value: unknown): boolean =>
  isComponentNode(value) ||
  (Array.isArray(value)
    ? value.some(holdsParts)
    : isPlainObject(value) && Object.values(value).some(holdsParts));

const hiddenStyle = { display: "none" } as const;

const A2UINode = memo(({ node }: { node: ComponentNode }) => {
  const engine = useNativeA2UIEngine();
  const axis = useContext(A2UIAxisContext);
  const resolved = useSignalValue(node.props) as Record<string, unknown>;
  // A text bound to what the person typed into an obscured field, such as a password, shows as
  // bullets, whichever view draws the part.
  const props = useMemo(
    () => withSecretsMasked(node.context, viewPropsOf(resolved)),
    [node, resolved],
  );
  // Before the person can type: whichever view draws the field, what they type stays theirs.
  const secretPath = secretPathOf(node, resolved);
  const surface = node.context?.dataContext.surface;
  useLayoutEffect(() => {
    if (secretPath && surface) keepSecretPath(surface, secretPath);
  }, [secretPath, surface]);
  const View = engine?.components[node.type];
  const isApp = !View && !!engine?.appComponent(node.type);
  const isReady = !!engine && !node.isPlaceholder && node.state === "resolved" && (!!View || isApp);
  const holds = useMemo(() => holdsParts(props), [props]);
  const [hasShownPart, setHasShownPart] = useState(false);
  const isWritten = !useContext(A2UIReplyContext)?.isStreaming;
  const shows = isReady && (!holds || hasShownPart || isWritten);
  const partShows = useContext(A2UIPartShowsContext);
  useLayoutEffect(() => {
    if (shows) partShows?.();
  }, [partShows, shows]);
  const onPartShown = useCallback(() => setHasShownPart(true), []);
  const comesIn = useAIUIComesIn(shows);
  if (!isReady) return null;
  const content = (
    <A2UIPartShowsContext.Provider value={onPartShown}>
      {View ? <View node={node} props={props} /> : <PlacedComponent node={node} props={props} />}
    </A2UIPartShowsContext.Provider>
  );
  if (!shows) return <RNView style={hiddenStyle}>{content}</RNView>;
  // A weighted part shares the room its row leaves, as flex-grow from nothing does.
  const weight = typeof props.weight === "number" && axis === "row" ? props.weight : undefined;
  const Part = comesIn ? EnteringPart : ShownPart;
  return (
    <Part
      {...accessibilityOf(props.accessibility)}
      style={weight !== undefined ? { flexBasis: 0, flexGrow: weight } : undefined}
      testID={`a2ui-${node.componentId}`}
    >
      {content}
    </Part>
  );
});
A2UINode.displayName = "A2UINode";

type PartProps = ViewProps & { children: ReactNode };

// A part that comes in as it shows, such as while the agent writes it.
const EnteringPart = ({ children, style, ...props }: PartProps) => {
  const { scope, style: entrance } = useAIUIEntrance();
  return (
    <Animated.View {...props} style={[entrance, style]}>
      {scope(children)}
    </Animated.View>
  );
};

// A part that shows at once, such as one of a reply from history: a plain view, since nothing of
// it moves and a list that scrolls fast mounts it all the time.
const ShownPart = ({ children, ...props }: PartProps) => <RNView {...props}>{children}</RNView>;

/** A child of a part, as its view gets it: a node, or nothing while it is on its way. */
export const A2UIChild = ({ node }: { node: unknown }) =>
  isComponentNode(node) ? <A2UINode node={node} /> : null;

/** The children of a part, as its view gets them. */
export const A2UIChildren = ({ nodes }: { nodes: unknown }) => (
  <>
    {Array.isArray(nodes)
      ? nodes.map((node) =>
          isComponentNode(node) ? <A2UINode key={node.instanceId} node={node} /> : null,
        )
      : null}
  </>
);

const resolvers = new WeakMap<SurfaceModel<ComponentApi>, NodeResolver<ComponentApi>>();

const resolverOf = (surface: SurfaceModel<ComponentApi>) => {
  let resolver = resolvers.get(surface);
  if (!resolver) {
    resolver = new NodeResolver<ComponentApi>(surface, surface.defaultCatalog);
    resolvers.set(surface, resolver);
  }
  return resolver;
};

/** A surface of a reply: its tree of parts, from its root, as the agent writes them. */
export const A2UISurfaceView = ({ surface }: { surface: SurfaceModel<ComponentApi> }) => {
  const root = useSignalValue(resolverOf(surface).rootNode);
  return root ? <A2UINode node={root} /> : null;
};
