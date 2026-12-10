// The catalogs a reply's surfaces are made with: the basic catalog, the app's components and its
// tools, with each platform's views of the components.
import {
  A2uiExpressionError,
  Catalog,
  type ComponentApi,
  createFunctionImplementation,
  type DataContext,
  type FunctionApi,
  type FunctionImplementation,
} from "@a2ui/web_core";

import type { AIUIComponent } from "../generative-ui/component.js";
import { withoutSecretValues } from "../generative-ui/helpers.js";
import type { AIUIClientToolDefinition } from "../generative-ui/tools.js";
import { A2UI_BASIC_CATALOG_ID, basicCatalogDefinitions } from "./basic-catalog.js";
import { basicFunctionsOf } from "./basic-functions.js";
import { a2uiAppCatalogDocument, a2uiAppCatalogIds, a2uiTypeName } from "./app-catalog.js";
import { secretValuesOf } from "./secrets.js";
import { A2UI_VERSION } from "./stream.js";

/** How long a reply's UI waits for one of the app's tools before it gives up on it. */
export const A2UI_TOOL_TIMEOUT_MS = 30_000;

export type A2UICatalogsOptions = {
  catalogId: string;
  components: AIUIComponent[];
  /** Tells the app that one of its components can't join the catalog. */
  onComponentError: (component: AIUIComponent, error: unknown) => void;
  /** Opens a link the agent's `openUrl` asks for, the way the host allows. */
  openUrl: (url: string) => void;
  /**
   * The only schemes `openUrl` passes to `openUrl`, refusing others as the A2UI core does, such as
   * the specification's `http`, `https`, `mailto` and `tel`. Every link reaches `openUrl` without.
   */
  openUrlSchemes?: readonly string[] | undefined;
  /**
   * One of the app's components as the platform draws it, from its definition in the catalog.
   * The definition itself, for a platform that draws it as it walks the surface, by default.
   */
  appComponent?: ((api: ComponentApi, component: AIUIComponent) => ComponentApi) | undefined;
  /**
   * One of the basic catalog's components as the platform draws it, from its definition. The
   * definition itself, for a platform that draws it as it walks the surface, by default.
   */
  basicComponent?: ((api: ComponentApi) => ComponentApi) | undefined;
  locale?: string | undefined;
  /** Tells the app that one of its tools can't join the catalog. */
  onToolError?: ((tool: AIUIClientToolDefinition, error: unknown) => void) | undefined;
  /** The basic catalog's components and functions to leave out. */
  remove?: string[] | undefined;
  /**
   * Runs one of the app's tools, which the agent calls from the UI as a function of the catalog,
   * `userInitiated` when the person started it, such as with a tap.
   */
  runTool?:
    | ((
        name: string,
        args: Record<string, unknown>,
        options: { userInitiated: boolean },
      ) => Promise<unknown>)
    | undefined;
  /** The app's tools the agent can call from the UI it writes. */
  tools?: AIUIClientToolDefinition[] | undefined;
};

// Runs a tool, giving up on it after `A2UI_TOOL_TIMEOUT_MS`.
const withTimeout = (name: string, running: Promise<unknown>) =>
  new Promise<unknown>((resolve, reject) => {
    const timer = setTimeout(
      () => reject(new Error(`${name} did not answer within ${A2UI_TOOL_TIMEOUT_MS / 1000}s`)),
      A2UI_TOOL_TIMEOUT_MS,
    );
    running.then(
      (value) => {
        clearTimeout(timer);
        resolve(value);
      },
      (error: unknown) => {
        clearTimeout(timer);
        reject(error);
      },
    );
  });

type Alternatives = { anyOf?: unknown; oneOf?: unknown };

// A schema of only keywords such as `required`, as an alternative often is, typed as the object
// it describes: the A2UI core reads one without a type or properties as a map of the arguments'
// own schemas.
const asObjectSchemas = (node: unknown): unknown => {
  if (Array.isArray(node)) return node.map(asObjectSchemas);
  if (typeof node !== "object" || node === null) return node;
  const schema = Object.fromEntries(Object.entries(node).map(([key, value]) => [key, asObjectSchemas(value)]));
  return Array.isArray(schema.required) && schema.type === undefined && schema.properties === undefined
    ? { ...schema, type: "object" }
    : schema;
};

/**
 * What is wrong with a tool's resolved arguments for the alternatives at the top of its input
 * schema, which the A2UI core lets through: they match exactly one of its `oneOf` and at least
 * one of its `anyOf`. Each alternative is checked with the rest of the schema, as the A2UI core
 * checks the schema itself. Nothing when the schema has neither.
 */
const alternativesCheckOf = (
  catalogId: string,
  tool: AIUIClientToolDefinition,
): ((args: Record<string, unknown>) => string | undefined) | undefined => {
  const document = asObjectSchemas(
    a2uiAppCatalogDocument(catalogId, [], { bindings: false, tools: [tool] }),
  ) as ReturnType<typeof a2uiAppCatalogDocument>;
  const call = document.functions?.[tool.name] as { properties: { args: Record<string, unknown> } } | undefined;
  if (!call) return undefined;
  const { anyOf, oneOf, ...rest } = call.properties.args as Record<string, unknown> & Alternatives;
  const checksOf = (alternatives: unknown) =>
    Array.isArray(alternatives)
      ? alternatives.map((alternative) => {
          const args = { allOf: [rest, alternative] };
          const api = Catalog.fromJson(
            { ...document, functions: { [tool.name]: { ...call, properties: { ...call.properties, args } } } } as never,
            A2UI_VERSION,
          ).functions.get(tool.name);
          return (value: Record<string, unknown>) => api?.schema.safeParse(value).success ?? true;
        })
      : undefined;
  const exactlyOne = checksOf(oneOf);
  const atLeastOne = checksOf(anyOf);
  if (!exactlyOne && !atLeastOne) return undefined;
  return (args) => {
    const matched = exactlyOne?.filter((matches) => matches(args)).length;
    if (matched !== undefined && matched !== 1) {
      return `${tool.name}'s arguments match ${matched} of its oneOf alternatives rather than one`;
    }
    if (atLeastOne && !atLeastOne.some((matches) => matches(args))) {
      return `${tool.name}'s arguments match none of its anyOf alternatives`;
    }
    return undefined;
  };
};

// The app's tools as functions of the catalog, each running the tool with none of what the person
// typed into an obscured field. One named like a function of the basic catalog is left out: the
// basic catalog's own come first.
const toolFunctionsOf = (
  catalogId: string,
  taken: Set<string>,
  {
    onToolError,
    runTool,
    tools = [],
  }: Pick<A2UICatalogsOptions, "onToolError" | "runTool" | "tools">,
): FunctionImplementation[] => {
  if (!runTool) return [];
  return tools.flatMap((tool) => {
    if (taken.has(tool.name)) {
      onToolError?.(tool, new Error(`${tool.name} is a function of the basic catalog`));
      return [];
    }
    try {
      const api = Catalog.fromJson(
        a2uiAppCatalogDocument(catalogId, [], { tools: [tool] }) as never,
        A2UI_VERSION,
      ).functions.get(tool.name);
      if (!api) return [];
      const alternativesProblem = alternativesCheckOf(catalogId, tool);
      return [
        createFunctionImplementation(
          api as never,
          (args: Record<string, unknown>, context?: DataContext) => {
            const problem = alternativesProblem?.(args ?? {});
            if (problem) throw new A2uiExpressionError(problem, tool.name);
            return withTimeout(
              tool.name,
              runTool(
                tool.name,
                withoutSecretValues(args ?? {}, secretValuesOf(context?.surface)),
                { userInitiated: context?.isUserActivated ?? false },
              ),
            );
          },
        ) as FunctionImplementation,
      ];
    } catch (error) {
      onToolError?.(tool, error);
      return [];
    }
  });
};

/**
 * The catalogs a reply's surfaces are made with: the basic catalog with the app's components,
 * under the renderer's catalog id (and the former default's, for the default) and under the
 * basic catalog's own, so a surface naming any of them shows them. Links open the way the host
 * allows. An app's component never takes the name of a basic component the catalog keeps: it
 * joins under that name only when the app removed the basic one.
 */
export const a2uiCatalogsOf = ({
  appComponent = (api) => api,
  basicComponent = (api) => api,
  catalogId,
  components: appComponents,
  locale,
  onComponentError,
  onToolError,
  openUrl,
  openUrlSchemes,
  remove = [],
  runTool,
  tools,
}: A2UICatalogsOptions): Catalog<ComponentApi>[] => {
  const definitions = basicCatalogDefinitions();
  const removed = new Set(remove);
  const functions = basicFunctionsOf(
    new Map([...definitions.functions].filter(([name]) => !removed.has(name))) as Map<
      string,
      FunctionApi
    >,
    { locale, openUrl, openUrlSchemes },
  );
  functions.push(
    ...toolFunctionsOf(catalogId, new Set(definitions.functions.keys()), {
      onToolError,
      runTool,
      tools,
    }),
  );
  const basic = [...definitions.components.values()].filter(({ name }) => !removed.has(name));
  const appApis: ComponentApi[] = [];
  for (const component of appComponents) {
    const type = a2uiTypeName(component.definition.name);
    if (basic.some(({ name }) => name === type)) {
      onComponentError(component, new Error(`it would replace the basic catalog's ${type}`));
      continue;
    }
    try {
      const api = Catalog.fromJson(
        a2uiAppCatalogDocument(catalogId, [component]) as never,
        A2UI_VERSION,
      ).components.get(type);
      if (api) appApis.push(appComponent(api as ComponentApi, component));
    } catch (error) {
      onComponentError(component, error);
    }
  }
  const all = [...basic.map((api) => basicComponent(api as ComponentApi)), ...appApis];
  const ids = new Set([...a2uiAppCatalogIds(catalogId), A2UI_BASIC_CATALOG_ID]);
  return [...ids].map((id) => new Catalog<ComponentApi>(id, A2UI_VERSION, all, functions));
};
