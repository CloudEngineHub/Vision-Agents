// What teaches an agent's model to write A2UI the renderer shows. It runs the A2UI core alone,
// without a platform's views, so it runs on a server, in a script or in a build too. A view that
// loads the core late, as the web's does, imports this only then.
import { Catalog, type ComponentApi, type FunctionImplementation } from "@a2ui/web_core";

import { A2UI_PROTOCOL, A2UI_WRITING } from "../../generated/a2ui.js";
import type { AIUIComponent } from "../generative-ui/component.js";
import type { AIUIComponentDefinition } from "../generative-ui/component-definition.js";
import type { AIUIClientToolDefinition } from "../generative-ui/tools.js";
import { isRecord } from "../internal/values.js";
import { basicCatalogDefinitions } from "./basic-catalog.js";
import { A2UI_DEFAULT_CATALOG_ID, a2uiAppCatalogDocument } from "./app-catalog.js";
import { a2uiProblemsWith } from "./checker.js";
import { A2UI_PROTOCOL_OVERVIEW, type A2UIInstructionsConfig, A2UIInstructionsError } from "./instructions.js";
import { A2UI_VERSION } from "./stream.js";

// How a reply carries its UI, as the renderers of every platform write it, under a heading of
// the level the client's instructions give their sections, in `fence` and naming `catalogId`.
const writing = (fence: string, catalogId: string) =>
  A2UI_WRITING.trimEnd()
    .replace(/^### /, "## ")
    .replace("`ui:a2ui@1.0`", () => `\`${fence}\``)
    .replace("`getstream.io:app-catalog`", () => `\`${catalogId}\``);

// A JSON value with its object keys sorted, so the same catalog always reads the same.
const sorted = (value: unknown): unknown =>
  Array.isArray(value)
    ? value.map(sorted)
    : isRecord(value)
      ? Object.fromEntries(
          Object.keys(value)
            .sort()
            .map((key) => [key, sorted(value[key])]),
        )
      : value;

const fenceOf = (fence?: string | undefined) => fence ?? `ui:a2ui@${A2UI_VERSION}`;

// The A2UI blocks of an example reply.
const blocksIn = (example: string, fence: string) =>
  example
    .split(`\`\`\`${fence}\n`)
    .slice(1)
    .map((block) => block.split("\n```")[0] ?? "");

const definitionOf = (component: AIUIComponent | AIUIComponentDefinition) =>
  "definition" in component ? component.definition : component;

/**
 * The catalog an agent writes with: the basic catalog, or what `keep` names of it less what
 * `remove` names, the app's components but one named like a basic component it keeps, and the
 * app's tools as functions but one named like a function of the basic catalog.
 */
export const a2uiCatalogFor = ({
  catalogId = A2UI_DEFAULT_CATALOG_ID,
  components = [],
  keep,
  remove,
  removing,
  tools = [],
}: Pick<
  A2UIInstructionsConfig,
  "catalogId" | "components" | "keep" | "remove" | "removing" | "tools"
> = {}): Catalog<ComponentApi> => {
  const basicCatalog = basicCatalogDefinitions();
  const kept = keep && new Set(keep);
  const removed = new Set(remove ?? removing);
  const ofBasic = (names: Iterable<string>) =>
    [...names].filter((name) => (!kept || kept.has(name)) && !removed.has(name));
  const basicComponents = ofBasic(basicCatalog.components.keys());
  const definitions = components.map(definitionOf);
  const app = definitions.length
    ? [
        ...Catalog.fromJson(
          a2uiAppCatalogDocument(catalogId, definitions, { bindings: false }),
          A2UI_VERSION,
        ).components.values(),
      ].filter(({ name }) => !basicComponents.includes(name))
    : [];
  const usable = tools.filter(({ name }) => !basicCatalog.functions.has(name));
  const toolFunctions = usable.length
    ? [
        ...Catalog.fromJson(
          a2uiAppCatalogDocument(catalogId, [], { bindings: false, tools: usable }),
          A2UI_VERSION,
        ).functions.values(),
      ]
    : [];
  // The catalog's guidelines, without its examples: they name the basic catalog rather than
  // this one, and components `keep` may leave out.
  const guidelines = basicCatalog.instructions?.split("\n## Examples")[0]?.trim();
  return (basicCatalog as unknown as Catalog<ComponentApi>).derive({
    catalogId,
    components: [...basicComponents, ...app],
    // Only described, never run: what the agent is told and what is checked needs no implementation.
    functions: [
      ...ofBasic(basicCatalog.functions.keys()),
      ...(toolFunctions as unknown as FunctionImplementation[]),
    ],
    ...(guidelines ? { instructions: guidelines } : {}),
  });
};

// The app's tools as the model is told them, each marked when it only reads, with the rule for
// where they run: the host runs a tool that changes something only when the person taps for it.
// Their arguments are in the catalog, as its functions.
const toolsSection = (tools: AIUIClientToolDefinition[]) => {
  if (!tools.length) return [];
  const lines = tools
    .slice()
    .sort((a, b) => a.name.localeCompare(b.name))
    .map(({ description, name, readOnly }) => {
      const marked = readOnly === true ? " (read-only)" : "";
      return `- \`${name}\`${marked}${description ? `: ${description}` : ""}`;
    });
  return [
    [
      "## The app's tools",
      "",
      'These run on the person\'s device. Call one with `{"@call": "<name>", "args": {...}}`. A read-only tool runs wherever you call it, such as to show its result in a Text. Any other runs only from a Button\'s `functionCall` action, when the person taps it.',
      "",
      ...lines,
    ].join("\n"),
  ];
};

// The instructions, written at once: `a2uiInstructions` hands them on as a promise.
const a2uiInstructionsText = (config: A2UIInstructionsConfig) => {
  const catalog = a2uiCatalogFor(config);
  const fence = fenceOf(config.fence);
  const broken = (config.examples ?? []).flatMap((example) =>
    blocksIn(example, fence).flatMap((block) =>
      a2uiProblemsWith(block, catalog).map((problem) => `example: ${problem}`),
    ),
  );
  if (broken.length) throw new A2UIInstructionsError(broken);
  const { instructions, ...document } = catalog.toJson() as Record<string, unknown>;
  const { examples = [], notes = [], preamble, rules = [] } = config;
  const basicFunctions = basicCatalogDefinitions().functions;
  return [
    ...(preamble ? [preamble] : []),
    writing(fence, catalog.id),
    A2UI_PROTOCOL_OVERVIEW,
    ...(typeof instructions === "string" && instructions ? [instructions] : []),
    ...(notes.length ? [`## The app's components\n\n${notes.join("\n")}`] : []),
    ...toolsSection((config.tools ?? []).filter(({ name }) => !basicFunctions.has(name))),
    `## The catalog \`${catalog.id}\`\n\n\`\`\`json\n${JSON.stringify(sorted(document))}\n\`\`\``,
    ...(rules.length
      ? [`## Rules\n\n${rules.map((rule, index) => `${index + 1}. ${rule}`).join("\n")}`]
      : []),
    ...(examples.length ? [`## Examples\n\n${examples.join("\n\n")}`] : []),
  ].join("\n\n");
};

/**
 * The instructions that teach an agent's model to write A2UI with the basic catalog and the
 * app's components, in Markdown, from the A2UI core's own catalog: how a reply carries its UI,
 * the protocol, the catalog's guidelines and the catalog itself with the app's components, then
 * what `config` adds. The counterpart of StreamChatA2UI's `A2UIInstructions`, from the same
 * configuration as its `prompt.json`. Give them to the agent's backend, as the part of its
 * instructions about UI. It runs on a server or in a build too, and rejects with an
 * `A2UIInstructionsError` when an example would not render.
 */
export const a2uiInstructions = (config: A2UIInstructionsConfig = {}) =>
  new Promise<string>((resolve) => resolve(a2uiInstructionsText(config)));

/**
 * What is wrong with the A2UI messages of `text`, such as an agent's example, for the catalog
 * `config` makes, or nothing when they render as written: messages the renderer can't read,
 * components it doesn't have or that don't fit their schemas, and references that lead nowhere.
 * The counterpart of StreamChatA2UI's `A2UIProgram.problems`.
 */
export const a2uiProblems = (
  text: string,
  config: Pick<
    A2UIInstructionsConfig,
    "catalogId" | "components" | "keep" | "remove" | "removing" | "tools"
  > = {},
) =>
  new Promise<string[]>((resolve) => resolve(a2uiProblemsWith(text, a2uiCatalogFor(config))));
