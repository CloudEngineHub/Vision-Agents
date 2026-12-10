// What the person typed into a surface's obscured fields, such as a password, found so that none
// of it reaches the agent: not in an action, its words, the data model nor a tool's arguments.
import {
  type ComponentApi,
  type ComponentContext,
  type DataContext,
  ExpressionParser,
  type SurfaceModel,
} from "@a2ui/web_core";

import { isRecord } from "../internal/values.js";
import { textOf } from "./parts.js";

// A data model path as A2UI resolves it from where a component is drawn: an absolute one as it
// is, a relative one, such as in a list's row, under the row's path.
const resolvedPath = (base: string, path: string) => {
  if (path.startsWith("/")) return path;
  const parent = base === "/" ? "" : base.replace(/\/$/, "");
  return path === "" || path === "." ? parent || "/" : `${parent}/${path}`;
};

// Each component of a surface with the data path it is drawn at, from its root: a list's
// template once for each of the list's items, as A2UI draws them. A component nothing reaches
// is drawn at the root, if at all.
const placesOf = (surface: SurfaceModel<ComponentApi>) => {
  const places: Array<{ dataPath: string; id: string }> = [];
  const seen = new Set<string>();
  const visit = (id: string, dataPath: string) => {
    const key = `${id}\u0000${dataPath}`;
    const component = surface.componentsModel.get(id);
    if (!component || seen.has(key)) return;
    seen.add(key);
    places.push({ dataPath, id });
    // A component's children are ids in any of its properties, such as `child`, `children`
    // or a tab's `child`, or a template of a list in the data model.
    const children = (value: unknown): void => {
      if (typeof value === "string") return visit(value, dataPath);
      if (Array.isArray(value)) return value.forEach(children);
      if (!isRecord(value)) return;
      const { componentId, path } = value;
      if (typeof componentId === "string" && typeof path === "string") {
        const listPath = resolvedPath(dataPath, path);
        const items: unknown = surface.dataModel.get(listPath);
        if (Array.isArray(items)) {
          items.forEach((_, index) => visit(componentId, resolvedPath(listPath, `${index}`)));
        }
        return;
      }
      Object.values(value).forEach(children);
    };
    Object.values(component.properties as Record<string, unknown>).forEach(children);
  };
  visit(surface.rootId, "/");
  for (const component of surface.componentsModel.values) {
    if (!places.some(({ id }) => id === component.id)) visit(component.id, "/");
  }
  return places;
};

// The paths each surface's obscured fields write, as they resolved when they showed: inside a
// list, or with a variant bound to the data model, the components alone don't tell.
const shownSecretPaths = new WeakMap<object, Set<string>>();

/**
 * Keeps what is written at `path` of `surface`'s data model from the agent, such as a password:
 * called by the view of an obscured field as it shows, with the path it resolved.
 */
export const keepSecretPath = (surface: SurfaceModel<ComponentApi>, path: string) => {
  let paths = shownSecretPaths.get(surface);
  if (!paths) {
    paths = new Set();
    shownSecretPaths.set(surface, paths);
  }
  paths.add(path);
};

/**
 * The data model paths a surface's obscured TextFields write, such as a password's: those its
 * components name, whether or not they show, and those of the ones that showed.
 */
export const secretPathsOf = (surface: SurfaceModel<ComponentApi> | undefined) => {
  if (!surface) return [];
  const paths = new Set(shownSecretPaths.get(surface));
  for (const { dataPath, id } of placesOf(surface)) {
    const component = surface.componentsModel.get(id);
    const { value, variant } = (component?.properties ?? {}) as Record<string, unknown>;
    if (component?.type !== "TextField" || variant !== "obscured" || !isRecord(value)) continue;
    const path = value["@path"];
    if (typeof path === "string") paths.add(resolvedPath(dataPath, path));
  }
  return [...paths];
};

/** What the person typed into a surface's obscured TextFields. */
export const secretValuesOf = (surface: SurfaceModel<ComponentApi> | undefined): string[] =>
  secretPathsOf(surface).flatMap((path) => {
    const value: unknown = surface?.dataModel.get(path);
    return typeof value === "string" && value !== "" ? [value] : [];
  });

/** The keys of an action's context the agent bound to one of the surface's obscured fields. */
export const secretContextKeysOf = (
  surface: SurfaceModel<ComponentApi> | undefined,
  sourceComponentId: string,
) => {
  const secretPaths = secretPathsOf(surface);
  const action: unknown = surface?.componentsModel.get(sourceComponentId)?.properties.action;
  const context = isRecord(action) && isRecord(action.event) ? action.event.context : undefined;
  if (!isRecord(context) || !surface) return [];
  const dataPaths = placesOf(surface)
    .filter(({ id }) => id === sourceComponentId)
    .map(({ dataPath }) => dataPath);
  return Object.entries(context).flatMap(([key, value]) => {
    const path = isRecord(value) ? value["@path"] : undefined;
    if (typeof path !== "string") return [];
    return dataPaths.some((dataPath) => {
      const bound = resolvedPath(dataPath, path);
      return secretPaths.some((secret) => bound === secret || bound.startsWith(`${secret}/`));
    })
      ? [key]
      : [];
  });
};

// Whether a value the agent wrote reads one of `secrets`, what is inside one or what holds one,
// resolved from where the part is drawn: bound to it, in a function's arguments, or in a
// `formatString` template.
const readsSecret = (dataContext: DataContext, written: unknown, secrets: readonly string[]): boolean => {
  if (Array.isArray(written)) return written.some((item) => readsSecret(dataContext, item, secrets));
  if (!isRecord(written) || "componentId" in written) return false;
  // A template's parts, as the expression parser writes them, bind with `path`.
  const path = written["@path"] ?? written.path;
  if (typeof path === "string") {
    const bound = dataContext.resolvePath(path);
    const holder = bound === "/" ? "/" : `${bound}/`;
    return secrets.some(
      (secret) => bound === secret || bound.startsWith(`${secret}/`) || secret.startsWith(holder),
    );
  }
  const call = written["@call"] ?? written.call;
  const { args } = written;
  if (call === "formatString" && isRecord(args) && typeof args.value === "string") {
    let parts: unknown[];
    try {
      parts = new ExpressionParser().parse(args.value);
    } catch {
      // A template the parser refuses formats nothing, so it shows nothing of a secret.
      return false;
    }
    return readsSecret(dataContext, parts, secrets);
  }
  return Object.values(written).some((item) => readsSecret(dataContext, item, secrets));
};

/**
 * A part's `props`, as its view reads them, with each text the agent bound to what the person
 * typed into an obscured field, such as a Button's label reading a password, as a bullet for each
 * character. The text a TextField edits stays as it is, so the obscured field itself still works.
 */
export const withSecretsMasked = <T extends Record<string, unknown>>(
  context: ComponentContext | undefined,
  props: T,
): T => {
  if (!context) return props;
  const written = context.componentModel.properties as Record<string, unknown>;
  let secrets: string[] | undefined;
  let masked: Record<string, unknown> | undefined;
  for (const [key, value] of Object.entries(props)) {
    if (typeof value !== "string" && typeof value !== "number") continue;
    if (key === "value" && context.componentModel.type === "TextField") continue;
    // Only a value the agent bound can read a secret, so most parts never look for one.
    if (!isRecord(written[key]) && !Array.isArray(written[key])) continue;
    secrets ??= secretPathsOf(context.dataContext.surface);
    if (!readsSecret(context.dataContext, written[key], secrets)) continue;
    masked ??= { ...props };
    masked[key] = "\u2022".repeat(textOf(value).length);
  }
  return (masked ?? props) as T;
};

// A JSON Pointer's segment as written: `~1` is a slash and `~0` a tilde.
const unescape = (segment: string) => segment.replace(/~1/g, "/").replace(/~0/g, "~");

/**
 * `value` without what is at each of `paths`, JSON Pointers such as `/account/password`. A list's
 * items are marked first and left out together at the end, so each path names the item it did
 * whatever else is taken out of the same list.
 */
export const withoutPaths = (value: unknown, paths: Iterable<string>): unknown => {
  const REMOVED = Symbol("removed");
  let result = value;
  for (const path of paths) {
    const segments = path.split("/").slice(1).map(unescape);
    if (segments.length === 0) return undefined;
    const remove = (node: unknown, index: number): unknown => {
      const key = segments[index]!;
      const last = index === segments.length - 1;
      if (Array.isArray(node)) {
        const at = Number(key);
        if (!Number.isInteger(at) || at < 0 || at >= node.length || node[at] === REMOVED) return node;
        return node.map((item, position) => (position !== at ? item : last ? REMOVED : remove(item, index + 1)));
      }
      if (!isRecord(node) || !(key in node)) return node;
      if (last) {
        const { [key]: _removed, ...rest } = node;
        return rest;
      }
      return { ...node, [key]: remove(node[key], index + 1) };
    };
    result = remove(result, 0);
  }
  // The marked items of each list left out, now that every path has found its own.
  const strip = (node: unknown): unknown => {
    if (Array.isArray(node)) return node.filter((item) => item !== REMOVED).map(strip);
    if (isRecord(node)) return Object.fromEntries(Object.entries(node).map(([key, item]) => [key, strip(item)]));
    return node;
  };
  return strip(result);
};
