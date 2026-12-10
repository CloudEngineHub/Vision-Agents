import assert from "node:assert/strict";
import { describe, it, mock } from "node:test";

import { ComponentContext, type DataContext, type FunctionImplementation, type SurfaceModel } from "@a2ui/web_core";

import {
  type AIUIAction,
  type AIUIComponent,
  type AIUIComponentDefinition,
  type AIUIDocument,
  AIUIHost,
  type AIUIRenderer,
  parseAIUIComponentDefinition,
  withoutSecretValues,
} from "../src/react.js";
import {
  A2UI_DEFAULT_CATALOG_ID,
  A2UI_LEGACY_CATALOG_ID,
  A2UI_PROTOCOL_OVERVIEW,
  a2uiAccessibilityOf,
  a2uiBasicCatalogDocument,
  A2UIEngine,
  a2uiEngineKit,
  a2uiInstructions,
  A2UIInstructionsError,
  a2uiProblems,
  choiceOptionsOf,
  createA2UIRendererCore,
  withSecretsMasked,
} from "../src/react/a2ui.js";
import { A2UI_PROTOCOL } from "../src/generated/a2ui.js";
import { compileA2UIPrompt } from "../src/ui-a2ui.js";
import { a2uiAppCatalogDocument, a2uiAppCatalogIds, a2uiTypeName } from "../src/react/a2ui/app-catalog.js";
import { A2UI_BASIC_CATALOG_ID } from "../src/react/a2ui/basic-catalog.js";
import { A2UI_TOOL_TIMEOUT_MS, a2uiCatalogsOf } from "../src/react/a2ui/catalogs.js";
import { errorOf } from "../src/react/a2ui/errors.js";
import { withoutPaths } from "../src/react/a2ui/secrets.js";
import { a2uiMessagesIn, normalizeA2UIMessage, supportsA2UIVersion } from "../src/react/a2ui/stream.js";

// The assistant sample's "Plan a weekend in Ohrid" example, as its `a2ui/prompt.json` and
// `UIComponents.json` write it: the views' test data, built here again for the core's own tests.
const ohridLines = [
  '{"version":"1.0","createSurface":{"surfaceId":"ohrid-weekend","catalogId":"getstream.io:app-catalog","dataModel":{"pace":["relaxed"],"interests":[]}}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"root","component":"Column","children":["title","intro","map","calendar","days","tip","refine","next"]},{"id":"title","component":"Text","text":"## A weekend in Ohrid"},{"id":"intro","component":"Text","text":"Two easy days by the lake: the old town on Saturday, a boat to St. Naum on Sunday."}]}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"map","component":"TripMap","places":[{"name":"Church of St. John at Kaneo","latitude":41.1112,"longitude":20.7881},{"name":"Plaošnik","latitude":41.1131,"longitude":20.7903},{"name":"Monastery of Saint Naum","latitude":40.9139,"longitude":20.7406}]},{"id":"calendar","component":"CalendarCheck","start":"2026-11-14","end":"2026-11-15"}]}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"days","component":"Tabs","tabs":[{"title":"Saturday","child":"saturday"},{"title":"Sunday","child":"sunday"}]},{"id":"saturday","component":"Column","children":["saturday_plan","plaosnik","kaneo"]},{"id":"saturday_plan","component":"Text","text":"**Morning:** up through the old town to Plaošnik.\\n\\n**Sunset:** St. John at Kaneo."},{"id":"plaosnik","component":"PlaceCard","title":"Plaošnik","note":"1 hour"},{"id":"kaneo","component":"PlaceCard","title":"Church of St. John at Kaneo","note":"Best at sunset"}]}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"sunday","component":"Column","children":["sunday_plan","naum"]},{"id":"sunday_plan","component":"Text","text":"**Morning:** the boat to St. Naum."},{"id":"naum","component":"PlaceCard","title":"Monastery of Saint Naum","note":"Take the 10:00 boat"}]}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"tip","component":"Text","text":"> **Good to know:** book the St. Naum boat the day before."},{"id":"refine","component":"Card","child":"refine_form"},{"id":"refine_form","component":"Column","children":["pace","update"]},{"id":"pace","component":"ChoicePicker","label":"Pace","variant":"mutuallyExclusive","displayStyle":"chips","options":[{"label":"Relaxed","value":"relaxed"},{"label":"Packed","value":"packed"}],"value":{"@path":"/pace"}},{"id":"update","component":"Button","variant":"primary","child":"update_label","action":{"event":{"name":"update_plan","userMessage":"Update the plan","context":{"pace":{"@path":"/pace"}}}}},{"id":"update_label","component":"Text","text":"Update the plan"}]}}',
  '{"version":"1.0","updateComponents":{"surfaceId":"ohrid-weekend","components":[{"id":"next","component":"Column","children":["hotel"]},{"id":"hotel","component":"Button","variant":"borderless","child":"hotel_label","action":{"event":{"name":"ask","userMessage":"Find a hotel by the lake"}}},{"id":"hotel_label","component":"Text","text":"Find a hotel by the lake"}]}}',
];

const uiComponents = [
  {
    name: "place_card",
    description:
      "One place of a plan, with its photo and a short summary, which the phone loads from Wikipedia, so it needs no image URL. Use one per sight, beach, monastery, village or day trip.",
    parameters: {
      type: "object",
      properties: {
        title: { type: "string", description: "The place's exact English Wikipedia article title" },
        note: { type: "string", description: 'One short line about it, such as "2 hours"' },
      },
      required: ["title"],
      "x-order": ["title", "note"],
    },
    events: [{ name: "ask_about", description: "Tapping the card asks you about the place." }],
  },
  {
    name: "trip_map",
    description: "A map of a plan with a pin for each place, drawn on the phone.",
    parameters: {
      type: "object",
      properties: {
        places: {
          type: "array",
          description: "Every place of the plan, with its coordinates",
          items: {
            type: "object",
            properties: { name: { type: "string" }, latitude: { type: "number" }, longitude: { type: "number" } },
            required: ["name", "latitude", "longitude"],
            "x-order": ["name", "latitude", "longitude"],
          },
        },
      },
      required: ["places"],
      "x-order": ["places"],
    },
    events: [],
  },
  {
    name: "calendar_check",
    description:
      "The person's own calendar for the days of a plan, read on the phone. You never see it: use it whenever a plan has dates, so they can see what the trip would clash with.",
    parameters: {
      type: "object",
      properties: {
        start: { type: "string", format: "date", description: "The first day, as YYYY-MM-DD" },
        end: { type: "string", format: "date", description: "The last day, as YYYY-MM-DD" },
      },
      required: ["start", "end"],
      "x-order": ["start", "end"],
    },
    events: [],
  },
];

const components: AIUIComponentDefinition[] = uiComponents.flatMap((json) => {
  const definition = parseAIUIComponentDefinition(json);
  return definition ? [definition] : [];
});

const definitionNamed = (name: string, json: Record<string, unknown> = {}): AIUIComponentDefinition => {
  const definition = parseAIUIComponentDefinition({
    description: `The app's own ${name}.`,
    events: [],
    name,
    parameters: { properties: { title: { type: "string" } }, required: ["title"], type: "object" },
    ...json,
  });
  assert.ok(definition);
  return definition;
};

// One of the app's components, with no view: the core's tests never draw it.
const componentNamed = (name: string): AIUIComponent => ({
  Component: () => null,
  definition: definitionNamed(name),
});

const line = (message: Record<string, unknown>) => JSON.stringify({ version: "1.0", ...message });

const surface = (parts: Record<string, unknown>[], dataModel?: Record<string, unknown>) => [
  line({
    createSurface: { catalogId: A2UI_DEFAULT_CATALOG_ID, surfaceId: "s", ...(dataModel ? { dataModel } : {}) },
  }),
  line({ updateComponents: { components: parts, surfaceId: "s" } }),
];

const example = (lines: string[]) =>
  [
    "Example — a weekend trip:",
    "A weekend in Ohrid by the lake: a map, your calendar and a plan for each day.",
    `\`\`\`ui:a2ui@1.0\n${lines.join("\n")}\n\`\`\``,
  ].join("\n\n");

// The basic catalog's part the assistant sample's `a2ui/prompt.json` keeps.
const keep = [
  "Text",
  "Icon",
  "Row",
  "Column",
  "List",
  "Card",
  "Tabs",
  "Divider",
  "Button",
  "TextField",
  "CheckBox",
  "ChoicePicker",
  "Slider",
  "DateTimeInput",
  "formatString",
  "formatDate",
  "formatNumber",
  "openUrl",
  "required",
];

/** The engine of a conversation with no view: its replies' surfaces, as a platform's engine keeps them. */
class TestEngine extends A2UIEngine {
  view() {
    return null;
  }

  protected engineKit() {
    return a2uiEngineKit;
  }
}

/** A conversation's host and engine, with what the person did and what went wrong. */
const conversation = (options: { components?: AIUIComponent[]; remove?: string[] } = {}) => {
  const sent: AIUIAction[] = [];
  const errors: string[] = [];
  const renderer: AIUIRenderer = createA2UIRendererCore({}, (host) => new TestEngine(host, {}), a2uiInstructions);
  const host = new AIUIHost(
    {
      components: options.components ?? [],
      renderers: [renderer],
      send: (action: AIUIAction) => {
        sent.push(action);
      },
    },
    () => undefined,
  );
  const engine = new TestEngine(host, {
    onError: (error) => errors.push(`${error.code} ${error.message}`),
    remove: options.remove,
  });
  return { engine, errors, host, sent };
};

const documentOf = (lines: string[], isStreaming = false): AIUIDocument => ({
  content: lines.join("\n"),
  format: "a2ui",
  isStreaming,
  version: "1.0",
});

// The reply's only surface, made with `lines`.
const shown = (engine: TestEngine, lines: string[]): SurfaceModel<never> => {
  const reply = engine.replyOf(documentOf(lines), "m1");
  const [made] = reply.surfaces();
  assert.ok(made, "the reply made a surface");
  return made as SurfaceModel<never>;
};

const settled = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

describe("a2uiMessagesIn", () => {
  it("reads the messages one per line, in an array, pretty-printed, or among words", () => {
    const one = '{"version":"1.0","deleteSurface":{"surfaceId":"a"}}';
    const two = '{"version":"1.0","deleteSurface":{"surfaceId":"b"}}';
    assert.deepEqual(a2uiMessagesIn(`${one}\n${two}`), [one, two]);
    assert.deepEqual(a2uiMessagesIn(`[${one},${two}]`), [one, two]);
    assert.deepEqual(a2uiMessagesIn(`Here it is:\n${one}\nand more.`), [one]);
    assert.equal(a2uiMessagesIn('{\n  "version": "1.0",\n  "deleteSurface": {"surfaceId": "a"}\n}').length, 1);
  });

  it("leaves out a message still being written", () => {
    assert.deepEqual(a2uiMessagesIn('{"version":"1.0"}\n{"version":"1.0","updateComp'), ['{"version":"1.0"}']);
  });

  it("is not misled by braces and quotes inside strings", () => {
    const tricky = '{"text":"a } and a \\" and a {"}';
    assert.deepEqual(a2uiMessagesIn(tricky), [tricky]);
  });

  const parsed = (message: string): unknown => {
    try {
      return JSON.parse(message);
    } catch {
      return undefined;
    }
  };

  const surfaceIdOf = (message: string) =>
    (parsed(message) as { createSurface: { surfaceId: string } }).createSurface.surfaceId;

  it("reads a pretty-printed message across its lines", () => {
    const text = [
      "{",
      '  "version": "1.0",',
      '  "updateComponents": {',
      '    "surfaceId": "s",',
      '    "components": [',
      '      {"id": "root", "component": "Column", "children": ["a"]},',
      "      {",
      '        "id": "a", "component": "Text", "text": "{ not a brace }"',
      "      }",
      "    ]",
      "  }",
      "}",
      '{"version": "1.0", "deleteSurface": {"surfaceId": "s"}}',
    ].join("\n");
    const messages = a2uiMessagesIn(text);
    assert.equal(messages.length, 2);
    assert.ok(messages.every((message) => typeof parsed(message) === "object"));
  });

  // Regression: the web's splitter read everything after a broken message as part of it, so one
  // stray quote lost the rest of the reply's UI. React Native's, which recovers, is the core's.
  it("ends a message with a stray quote at its line, and the messages after it still count", () => {
    const lines = [
      '{"version": "1.0", "createSurface": {"surfaceId": "a"}}',
      '{"version": "1.0", "updateComponents": {"surfaceId": "a", "components": [{"id": "t", "text">Day 1"}]}}',
      '{"version": "1.0", "createSurface": {"surfaceId": "b"}}',
      '{"version": "1.0", "createSurface": {"surfaceId": "c", "note": "a } and a \\" in a string"}}',
    ];
    const messages = a2uiMessagesIn(lines.join("\n"));
    assert.deepEqual(messages, lines);
    assert.equal(parsed(messages[1]!), undefined);
    assert.deepEqual(
      [0, 2, 3].map((index) => surfaceIdOf(messages[index]!)),
      ["a", "b", "c"],
    );
  });

  it("ends a message missing a brace where the next one starts", () => {
    const lines = [
      '{"version": "1.0", "createSurface": {"surfaceId": "a"}',
      '{"version": "1.0", "createSurface": {"surfaceId": "b"}}',
      '{"version": "1.0", "createSurface": {"surfaceId": "c"}}',
    ];
    const messages = a2uiMessagesIn(lines.join("\n"));
    assert.deepEqual(messages, lines);
    assert.equal(parsed(messages[0]!), undefined);
    assert.deepEqual(messages.slice(1).map(surfaceIdOf), ["b", "c"]);
  });

  it("skips the rest of a broken pretty-printed message instead of reading it as messages", () => {
    const broken = [
      '{"version": "1.0", "updateComponents": {"surfaceId": "a", "components": [',
      '  {"id": "t", "text">Day 1"},',
      '  {"id": "u", "component": "Text"},',
      '  {"id": "w", "component": "Text"}',
      "]}}",
    ].join("\n");
    const newline = [
      '{"version": "1.0", "updateComponents": {"surfaceId": "a", "components": [',
      '  {"id": "t", "component": "Text", "text": "Day 1',
      'Use {name} here"}',
      "]}}",
    ].join("\n");
    const next = '{"version": "1.0", "createSurface": {"surfaceId": "b"}}';
    for (const text of [broken, newline]) {
      const messages = a2uiMessagesIn(`${text}\n${next}`);
      assert.equal(messages.length, 2);
      assert.equal(parsed(messages[0]!), undefined);
      assert.equal(surfaceIdOf(messages[1]!), "b");
    }
  });

  it("keeps a missing comma between indented objects inside its message", () => {
    const text = [
      '{"version": "1.0", "updateComponents": {"surfaceId": "a", "components": [',
      '  {"id": "t", "component": "Text"}',
      '  {"id": "u", "component": "Text"}',
      "]}}",
      '{"version": "1.0", "createSurface": {"surfaceId": "b"}}',
    ].join("\n");
    const messages = a2uiMessagesIn(text);
    assert.equal(messages.length, 2);
    assert.equal(parsed(messages[0]!), undefined);
    assert.equal(surfaceIdOf(messages[1]!), "b");
  });

  it("leaves out the line still being written after a broken message", () => {
    const broken = '{"version": "1.0", "updateComponents": {"surfaceId": "a", "text">x"}}';
    const next = '{"version": "1.0", "createSurface": {"surfaceId": "b"}}';
    for (let length = 0; length < next.length; length++) {
      assert.deepEqual(a2uiMessagesIn(`${broken}\n${next.slice(0, length)}`), [broken]);
    }
    assert.deepEqual(a2uiMessagesIn(`${broken}\n${next}`), [broken, next]);
  });

  it("lets a string still being written hold braces and quotes", () => {
    const partial = '{"version": "1.0", "createSurface": {"surfaceId": "s", "note": "a { and a \\" so far';
    assert.deepEqual(a2uiMessagesIn(partial), []);
    assert.equal(a2uiMessagesIn(`${partial}"}}`).length, 1);
  });
});

describe("the A2UI versions and catalog it reads", () => {
  it("reads 1.0 in the spellings an agent writes, and no other version", () => {
    for (const version of [undefined, "1", "1.0", "1.0.0", "v1", "v1.0"]) {
      assert.equal(supportsA2UIVersion(version), true, String(version));
    }
    for (const version of ["0.9", "2.0", "v0.8"]) {
      assert.equal(supportsA2UIVersion(version), false, version);
    }
  });

  it("writes every message as 1.0, and names the app's catalog for a surface naming none", () => {
    assert.equal(normalizeA2UIMessage({ version: "v1.0" }, "app").version, "1.0");
    assert.deepEqual(normalizeA2UIMessage({ createSurface: { surfaceId: "s" }, version: "1.0" }, "app"), {
      createSurface: { catalogId: "app", surfaceId: "s" },
      version: "1.0",
    });
    assert.deepEqual(
      normalizeA2UIMessage({ createSurface: { catalogId: "other", surfaceId: "s" }, version: "1.0" }, "app")
        .createSurface,
      { catalogId: "other", surfaceId: "s" },
    );
  });

  it("describes the app's components to the agent", () => {
    assert.equal(a2uiTypeName("place_card"), "PlaceCard");
    const placeCard = components.find(({ name }) => name === "place_card")!;
    const document = a2uiAppCatalogDocument(A2UI_DEFAULT_CATALOG_ID, [placeCard]);
    const described = document.components["PlaceCard"] as { description: string; required: string[] };
    assert.equal(
      described.description,
      "One place of a plan, with its photo and a short summary, which the phone loads from Wikipedia, so it needs no image URL. Use one per sight, beach, monastery, village or day trip. Tapping the card asks you about the place.",
    );
    assert.deepEqual(described.required, ["component", "title"]);
  });

  it("names the catalog every platform announces by default, and shows the web's former one", () => {
    assert.equal(A2UI_DEFAULT_CATALOG_ID, "getstream.io:app-catalog");
    assert.equal(A2UI_LEGACY_CATALOG_ID, "stream-app-catalog");
    assert.deepEqual(a2uiAppCatalogIds(A2UI_DEFAULT_CATALOG_ID), [A2UI_DEFAULT_CATALOG_ID, A2UI_LEGACY_CATALOG_ID]);
    assert.deepEqual(a2uiAppCatalogIds("my-app-catalog"), ["my-app-catalog"]);
    assert.equal(A2UI_BASIC_CATALOG_ID, a2uiBasicCatalogDocument.catalogId);
  });

  // Regression: the web announced `stream-app-catalog`, which the agents router's own check of
  // an example rejects, so an agent configured from the web's instructions wrote UI it refused.
  it("announces the catalog id the agents router's check of an example accepts", async () => {
    const renderer = createA2UIRendererCore({}, (host) => new TestEngine(host, {}), a2uiInstructions);
    const { catalog_id: catalogId } = await renderer.capabilities!([], []);
    const written = [
      line({ createSurface: { catalogId, surfaceId: "s" } }),
      line({ updateComponents: { components: [{ component: "Text", id: "root", text: "Hi" }], surfaceId: "s" } }),
    ].join("\n");
    assert.doesNotThrow(() =>
      compileA2UIPrompt(
        { format: "a2ui" },
        [],
        [{ example: `\`\`\`ui:a2ui@1.0\n${written}\n\`\`\``, name: "greeting", order: ["Text"], when: "greeting" }],
        "test",
      ),
    );
  });
});

describe("a2uiInstructions", () => {
  it("writes the protocol's overview and how a reply carries its UI as every platform does", async () => {
    assert.equal(A2UI_PROTOCOL_OVERVIEW, A2UI_PROTOCOL.trimEnd());
    const text = await a2uiInstructions({ catalogId: "my-$&-catalog", fence: "ui:custom" });
    assert.ok(text.startsWith("## Writing UI in A2UI\n"));
    assert.ok(text.includes("whose info string is `ui:custom`"));
    assert.ok(text.includes("the `catalogId` `my-$&-catalog`"));
    assert.ok(text.includes(`\n\n${A2UI_PROTOCOL_OVERVIEW}\n\n`));
  });

  it("writes the instructions from prompt.json, in its order", async () => {
    const text = await a2uiInstructions({
      components,
      examples: [example(ohridLines)],
      keep,
      notes: ["- PlaceCard, TripMap and CalendarCheck are the phone's own views."],
      preamble: "Some answers work better as interactive UI than as text.",
      rules: ["Never add images for places.", "Write the whole UI again."],
    });
    const headings = text.split("\n").filter((row) => /^#{1,2} /.test(row));
    assert.deepEqual(headings, [
      "## Writing UI in A2UI",
      "# Generating user interfaces with A2UI v1.0",
      "## Catalog Guidelines",
      "## The app's components",
      "## The catalog `getstream.io:app-catalog`",
      "## Rules",
      "## Examples",
    ]);
    assert.ok(text.startsWith("Some answers work better"));
    assert.ok(text.includes("whose info string is `ui:a2ui@1.0`"));
    assert.ok(text.includes("the `catalogId` `getstream.io:app-catalog`"));
    assert.ok(text.includes("1. Never add images for places.\n2. Write the whole UI again."));

    const catalog = JSON.parse((text.match(/```json\n(\{.*\})\n```/) ?? [])[1] ?? "{}") as {
      catalogId: string;
      components: Record<string, unknown>;
    };
    assert.equal(catalog.catalogId, A2UI_DEFAULT_CATALOG_ID);
    for (const name of ["PlaceCard", "TripMap", "CalendarCheck", "Text", "Tabs"]) {
      assert.ok(name in catalog.components, name);
    }
    assert.ok(!("Video" in catalog.components));
    assert.ok(!("Modal" in catalog.components));
    assert.deepEqual(catalog.components["CalendarCheck"], {
      description:
        "The person's own calendar for the days of a plan, read on the phone. You never see it: use it whenever a plan has dates, so they can see what the trip would clash with.",
      properties: {
        component: { const: "CalendarCheck" },
        end: { description: "The last day, as YYYY-MM-DD", format: "date", type: "string" },
        start: { description: "The first day, as YYYY-MM-DD", format: "date", type: "string" },
      },
      required: ["component", "end", "start"],
      type: "object",
    });
    assert.ok(JSON.stringify(catalog.components["PlaceCard"]).includes("Tapping the card asks you about the place."));
  });

  it("writes nothing when an example would not render, and says why", async () => {
    const broken = [
      ...ohridLines.slice(0, 2),
      line({ updateComponents: { components: [{ component: "Globe", id: "map" }], surfaceId: "ohrid-weekend" } }),
    ];
    await assert.rejects(a2uiInstructions({ components, examples: [example(broken)], keep }), (error: unknown) => {
      assert.ok(error instanceof A2UIInstructionsError);
      assert.ok(error.problems.some((problem) => /^example: map: .*Globe/.test(problem)), error.problems.join("\n"));
      return true;
    });
  });

  it("lists the app's tools, sorted, with their arguments in the catalog as its functions", async () => {
    const text = await a2uiInstructions({
      tools: [
        {
          description: "Today's weather.",
          inputSchema: { properties: { city: { type: "string" } }, type: "object" },
          name: "weather",
          readOnly: true,
        },
        { name: "book_table" },
        { name: "formatDate" },
      ],
    });
    assert.ok(text.includes("## The app's tools"));
    assert.ok(text.includes("- `book_table`\n- `weather` (read-only): Today's weather."));
    // One named like a function of the basic catalog is the basic catalog's.
    assert.ok(!text.includes("- `formatDate`"));
    const catalog = JSON.parse((text.match(/```json\n(\{.*\})\n```/) ?? [])[1] ?? "{}") as {
      functions: Record<string, { properties: { args: Record<string, unknown> } }>;
    };
    assert.deepEqual(catalog.functions["weather"]?.properties.args, {
      properties: { city: { type: "string" } },
      required: [],
      type: "object",
    });
    // A tool that declares no input takes any arguments.
    assert.equal(catalog.functions["book_table"]?.properties.args["additionalProperties"], true);
  });

  it("leaves out what `remove` names, and still reads React Native's `removing`", async () => {
    for (const config of [{ remove: ["Divider", "formatCurrency"] }, { removing: ["Divider", "formatCurrency"] }]) {
      const text = await a2uiInstructions(config);
      assert.ok(!text.includes('"Divider"'));
      assert.ok(!text.includes('"formatCurrency"'));
      assert.ok(text.includes('"Card"'));
    }
  });

  // Regression: React Native told the agent about an app's component named like a basic one the
  // catalog keeps, which the renderer then left out. Only one the app removed may take its name.
  it("describes an app's component named like a basic one only when the app removed that one", async () => {
    const card = definitionNamed("card");
    const catalogOf = async (config: { remove?: string[] }) => {
      const text = await a2uiInstructions({ components: [card], ...config });
      return JSON.parse((text.match(/```json\n(\{.*\})\n```/) ?? [])[1] ?? "{}") as {
        components: Record<string, { description?: string }>;
      };
    };
    assert.notEqual((await catalogOf({})).components["Card"]?.description, "The app's own card.");
    assert.equal((await catalogOf({ remove: ["Card"] })).components["Card"]?.description, "The app's own card.");
  });
});

describe("a2uiProblems", () => {
  it("finds nothing in the Ohrid plan", async () => {
    assert.deepEqual(await a2uiProblems(ohridLines.join("\n"), { components }), []);
  });

  it("says what doesn't fit the catalog: components, properties and their values", async () => {
    const problems = await a2uiProblems(
      surface([
        { children: ["title", "map", "go"], component: "Column", id: "root" },
        { component: "Text", id: "title", size: 3, text: "A weekend" },
        { component: "Globe", id: "map" },
        { child: "title", component: "Button", id: "go" },
      ]).join("\n"),
      { components },
    );
    assert.equal(problems.length, 3);
    assert.match(problems[0]!, /^go: .*action/);
    assert.match(problems[1]!, /^map: .*Globe/);
    assert.match(problems[2]!, /^title: .*size/);
  });

  it("says what the components make together: references, root, orphans, cycles and ids", async () => {
    assert.deepEqual(
      await a2uiProblems(
        surface([
          { children: ["a", "gone"], component: "Column", id: "root" },
          { component: "Text", id: "a", text: "Here" },
          { component: "Text", id: "lost", text: "Nobody holds this" },
        ]).join("\n"),
      ),
      ["root holds gone, which is not defined", "lost is defined but nothing holds it"],
    );
    assert.deepEqual(await a2uiProblems(surface([{ component: "Text", id: "top", text: "Hi" }]).join("\n")), [
      "surface s has no component with the id root",
    ]);
    const cycle = await a2uiProblems(
      surface([
        { children: ["loop"], component: "Column", id: "root" },
        { children: ["root"], component: "Column", id: "loop" },
      ]).join("\n"),
    );
    assert.equal(cycle.length, 1);
    assert.match(cycle[0]!, /holds itself through its children/);
    const named = await a2uiProblems(
      surface([
        { children: ["saturday-plan"], component: "Column", id: "root" },
        { component: "Text", id: "saturday-plan", text: "Morning" },
      ]).join("\n"),
    );
    assert.equal(named.length, 1);
    assert.match(named[0]!, /^saturday-plan: .*identifier/);
  });

  it("says what is wrong with the messages themselves", async () => {
    assert.deepEqual(
      await a2uiProblems(
        [
          "{not json}",
          line({ updateComponents: { components: [], surfaceId: "later" } }),
          line({ callRendererFunction: { name: "openUrl" } }),
          line({ createSurface: { catalogId: "someone-else", surfaceId: "s" } }),
          line({
            updateComponents: {
              components: [
                { component: "Text", id: "root", text: "One" },
                { component: "Text", id: "root", text: "Two" },
              ],
              surfaceId: "s",
            },
          }),
        ].join("\n"),
      ),
      [
        "this isn't JSON: {not json}",
        "surface later gets components before it is created",
        "a reply's UI calls no functions",
        "surface s names the catalog someone-else, not getstream.io:app-catalog",
        "surface s defines root more than once in one message",
      ],
    );
    const again = await a2uiProblems(
      [
        ...surface([{ component: "Text", id: "root", text: "One" }]),
        line({ createSurface: { catalogId: A2UI_DEFAULT_CATALOG_ID, surfaceId: "s" } }),
      ].join("\n"),
    );
    assert.equal(again.length, 1);
    assert.match(again[0]!, /^surface s is created again/);
    assert.deepEqual(
      await a2uiProblems(
        [
          line({ createSurface: { catalogId: A2UI_LEGACY_CATALOG_ID, surfaceId: "s" } }),
          line({ updateComponents: { components: [{ component: "Text", id: "root", text: "One" }], surfaceId: "s" } }),
        ].join("\n"),
      ),
      [],
    );
    assert.deepEqual(
      await a2uiProblems(
        [
          ...surface([{ component: "Text", id: "root", text: "One" }]),
          line({ deleteSurface: { surfaceId: "s" } }),
          ...surface([{ component: "Text", id: "root", text: "Two" }]),
        ].join("\n"),
      ),
      [],
    );
    assert.deepEqual(await a2uiProblems("Just words."), ["nothing renders: there is no createSurface"]);
  });
});

describe("withoutSecretValues and withoutPaths", () => {
  it("cut a secret out of every string, in objects and lists", () => {
    assert.deepEqual(
      withoutSecretValues({ a: "hunter22", b: ["x", "my hunter22"], c: { d: "keep", e: 1 } }, ["hunter22", ""]),
      { a: "", b: ["x", "my "], c: { d: "keep", e: 1 } },
    );
    assert.equal(withoutSecretValues("Signing in with abc", ["abc"]), "Signing in with ");
    assert.deepEqual(withoutSecretValues({ a: 1 }, []), { a: 1 });
  });

  it("remove what is at JSON Pointers, escaped segments and list items included", () => {
    assert.deepEqual(
      withoutPaths({ "a/b": 1, list: [1, 2, 3], nested: { keep: true, secret: "s" } }, [
        "/a~1b",
        "/list/1",
        "/nested/secret",
        "/missing/path",
      ]),
      { list: [1, 3], nested: { keep: true } },
    );
  });

  it("remove the items each path named from one list, whatever else goes from it", () => {
    assert.deepEqual(withoutPaths({ codes: ["c0", "c1", "c2", "c3"] }, ["/codes/0", "/codes/2"]), {
      codes: ["c1", "c3"],
    });
    assert.deepEqual(withoutPaths({ codes: ["c0", "c1", "c2"] }, ["/codes/2", "/codes/0", "/codes/0"]), {
      codes: ["c1"],
    });
    assert.deepEqual(withoutPaths({ rows: [{ pin: 1, name: "a" }, { pin: 2 }] }, ["/rows/0/pin", "/rows/1"]), {
      rows: [{ name: "a" }],
    });
  });
});

describe("what the person does in a reply's UI", () => {
  const signIn = (label: Record<string, unknown> | string) =>
    surface(
      [
        { children: ["pin", "go"], component: "Column", id: "root" },
        { component: "TextField", id: "pin", label: "PIN", value: { "@path": "/pin" }, variant: "obscured" },
        {
          action: { event: { context: { note: { "@path": "/note" } }, name: "sign_in" } },
          child: "go_label",
          component: "Button",
          id: "go",
        },
        { component: "Text", id: "go_label", text: label },
      ],
      { note: "", pin: "" },
    );

  // Regression: React Native sent the words of the button the person tapped as they showed, so a
  // button bound to what they typed in an obscured field sent it to the agent.
  it("never sends what the person typed into an obscured field in the button's words", async () => {
    const { engine, sent } = conversation();
    const made = shown(engine, signIn({ "@path": "/note" }));
    made.dataModel.set("/pin", "hunter22");
    made.dataModel.set("/note", "Sign in with hunter22");
    await made.dispatchAction({ event: { context: { note: "Sign in with hunter22" }, name: "sign_in" } }, "go");
    await settled();
    assert.equal(sent.length, 1);
    assert.equal(sent[0]?.label, "Sign in with");
    assert.ok(!JSON.stringify(sent[0]).includes("hunter22"), JSON.stringify(sent[0]));
  });

  it("names an action by its button's words, trimmed, else by its name in words", async () => {
    const { engine, sent } = conversation();
    const made = shown(engine, signIn("  Sign in  "));
    await made.dispatchAction({ event: { name: "sign_in" } }, "go");
    await made.dispatchAction({ event: { name: "show_more" } }, "root");
    await settled();
    assert.deepEqual(
      sent.map(({ label }) => label),
      ["Sign in", "Show more"],
    );
  });

  // Regression: the web took out an obscured field's value from the data model a surface sends
  // only at an object's key, so one in a list's row went to the agent as an empty string.
  it("leaves an obscured field of a list's row out of the data model a surface sends", async () => {
    const { engine, sent } = conversation();
    const lines = [
      line({
        createSurface: {
          catalogId: A2UI_DEFAULT_CATALOG_ID,
          dataModel: { accounts: [{ password: "", user: "ana" }] },
          sendDataModel: true,
          surfaceId: "s",
        },
      }),
      line({
        updateComponents: {
          components: [
            { children: ["rows", "go"], component: "Column", id: "root" },
            { children: { componentId: "row", path: "/accounts" }, component: "List", id: "rows" },
            { component: "TextField", id: "row", label: "Password", value: { "@path": "password" }, variant: "obscured" },
            { action: { event: { name: "save" } }, child: "go_label", component: "Button", id: "go" },
            { component: "Text", id: "go_label", text: "Save" },
          ],
          surfaceId: "s",
        },
      }),
    ];
    const made = shown(engine, lines);
    made.dataModel.set("/accounts/0/password", "hunter22");
    await made.dispatchAction({ event: { name: "save" } }, "go");
    await settled();
    assert.deepEqual((sent[0]?.payload as { dataModel: unknown }).dataModel, { accounts: [{ user: "ana" }] });
  });
});

describe("withSecretsMasked", () => {
  // A sign-in card whose parts show the password as an agent may bind it: a Text, a template,
  // a function's argument, and a row of a list.
  const card = () => {
    const made = shown(
      conversation().engine,
      surface(
        [
          { children: ["password", "said", "hint", "number", "name", "rows"], component: "Column", id: "root" },
          { component: "TextField", id: "password", label: "Password", value: { "@path": "/account/password" }, variant: "obscured" },
          { component: "Text", id: "said", text: { "@path": "/account/password" } },
          {
            component: "Text",
            id: "hint",
            text: { "@call": "formatString", args: { value: "Signing in with ${/account/password}" } },
          },
          { component: "Text", id: "number", text: { "@call": "formatNumber", args: { value: { "@path": "/account" } } } },
          { component: "Text", id: "name", text: { "@path": "/account/name" } },
          { children: { componentId: "pin", path: "/cards" }, component: "List", id: "rows" },
          { children: ["pin_field", "pin_said"], component: "Row", id: "pin" },
          { component: "TextField", id: "pin_field", label: "PIN", value: { "@path": "pin" }, variant: "obscured" },
          { component: "Text", id: "pin_said", text: { "@path": "pin" } },
        ],
        { account: { name: "Ana", password: "hunter22" }, cards: [{ pin: "4821" }] },
      ),
    );
    return (id: string, path = "/") => new ComponentContext(made as never, id, path);
  };

  it("shows a text bound to an obscured field's path as bullets, however the agent reads it", () => {
    const at = card();
    assert.deepEqual(withSecretsMasked(at("said"), { text: "hunter22" }), { text: "••••••••" });
    assert.deepEqual(withSecretsMasked(at("hint"), { text: "Signing in with hunter22" }), {
      text: "••••••••••••••••••••••••",
    });
    // Inside a function's arguments, the secret's parent included.
    assert.deepEqual(withSecretsMasked(at("number"), { text: "x" }), { text: "•" });
    assert.deepEqual(withSecretsMasked(at("pin_said", "/cards/0"), { text: "4821" }), { text: "••••" });
  });

  it("leaves what reads no secret, and the obscured field's own value, as they are", () => {
    const at = card();
    const name = { text: "Ana" };
    assert.equal(withSecretsMasked(at("name"), name), name);
    const field = { label: "Password", value: "hunter22" };
    assert.equal(withSecretsMasked(at("password"), field), field);
    assert.deepEqual(withSecretsMasked(at("pin_field", "/cards/0"), { value: "4821" }), { value: "4821" });
    assert.deepEqual(withSecretsMasked(undefined, { text: "hunter22" }), { text: "hunter22" });
  });
});

describe("a2uiCatalogsOf", () => {
  const catalogsWith = (options: Partial<Parameters<typeof a2uiCatalogsOf>[0]> = {}) => {
    const errors: string[] = [];
    const catalogs = a2uiCatalogsOf({
      catalogId: A2UI_DEFAULT_CATALOG_ID,
      components: [],
      onComponentError: (component, error) => errors.push(`${component.definition.name}: ${String(error)}`),
      onToolError: (tool, error) => errors.push(`${tool.name}: ${String(error)}`),
      openUrl: () => undefined,
      ...options,
    });
    return { catalogs, errors };
  };

  it("names the app's catalog, the former default's and the basic catalog's", () => {
    const { catalogs } = catalogsWith();
    assert.deepEqual(
      catalogs.map(({ id }) => id),
      [A2UI_DEFAULT_CATALOG_ID, A2UI_LEGACY_CATALOG_ID, A2UI_BASIC_CATALOG_ID],
    );
  });

  // Regression: React Native left out an app's component named like any basic one, even one the
  // app removed; the web let it take a removed one's name, which the core keeps.
  it("lets an app's component take a basic component's name only when the app removed that one", () => {
    const card = componentNamed("card");
    const kept = catalogsWith({ components: [card] });
    assert.equal(kept.errors.length, 1);
    assert.match(kept.errors[0]!, /^card: .*Card/);
    const removed = catalogsWith({ components: [card], remove: ["Card"] });
    assert.deepEqual(removed.errors, []);
    const entry = removed.catalogs[0]?.components.get("Card") as unknown as { schema: { shape: Record<string, unknown> } };
    assert.ok("title" in entry.schema.shape);
  });

  it("draws the catalog's components the platform's way", () => {
    const card = componentNamed("place_card");
    const { catalogs } = catalogsWith({
      appComponent: (api, component) => ({ ...api, view: component.definition.name }) as never,
      basicComponent: (api) => ({ ...api, view: "basic" }) as never,
      components: [card],
    });
    const views = catalogs[0]!.components;
    assert.equal((views.get("PlaceCard") as unknown as { view: string }).view, "place_card");
    assert.equal((views.get("Text") as unknown as { view: string }).view, "basic");
  });

  it("runs an app's tool as a function of the catalog, without what the person typed in secret", async () => {
    const ran: unknown[] = [];
    const { catalogs, errors } = catalogsWith({
      runTool: async (name, args, options) => {
        ran.push({ args, name, options });
        return "Sunny";
      },
      tools: [{ inputSchema: { properties: { city: { type: "string" } }, type: "object" }, name: "weather" }, { name: "formatDate" }],
    });
    assert.deepEqual(errors, ["formatDate: Error: formatDate is a function of the basic catalog"]);
    const weather = catalogs[0]!.functions.get("weather") as FunctionImplementation;
    const context = { isUserActivated: true, surface: undefined } as unknown as DataContext;
    assert.equal(await weather.execute({ city: "Ohrid" }, context), "Sunny");
    assert.deepEqual(ran, [{ args: { city: "Ohrid" }, name: "weather", options: { userInitiated: true } }]);
  });

  it("checks a tool's arguments against its whole input schema, its own definitions included", () => {
    const { catalogs, errors } = catalogsWith({
      runTool: async () => "Booked",
      tools: [
        {
          inputSchema: {
            $defs: { Address: { properties: { city: { type: "string" } }, required: ["city"], type: "object" } },
            properties: { to: { $ref: "#/$defs/Address" } },
            required: ["to"],
            type: "object",
          },
          name: "book",
        },
        {
          // Another tool's definition of the same name stays its own.
          inputSchema: {
            $defs: { Address: { type: "string" } },
            properties: { from: { $ref: "#/$defs/Address" } },
            type: "object",
          },
          name: "route",
        },
      ],
    });
    assert.deepEqual(errors, []);
    const book = catalogs[0]!.functions.get("book") as FunctionImplementation;
    assert.equal(book.schema.safeParse({ to: { city: "Ohrid" } }).success, true);
    assert.equal(book.schema.safeParse({ to: { town: "Ohrid" } }).success, false);
    assert.equal(book.schema.safeParse({}).success, false);
    const route = catalogs[0]!.functions.get("route") as FunctionImplementation;
    assert.equal(route.schema.safeParse({ from: "Ohrid" }).success, true);
  });

  it("runs a tool only with arguments matching exactly one of its oneOf, and one of its anyOf", async () => {
    const ran: unknown[] = [];
    const { catalogs, errors } = catalogsWith({
      runTool: async (name, args) => {
        ran.push({ args, name });
        return "Found";
      },
      tools: [
        {
          inputSchema: {
            oneOf: [{ required: ["id"] }, { required: ["name"] }],
            properties: { id: { type: "string" }, name: { type: "string" } },
            type: "object",
          },
          name: "find",
        },
        {
          inputSchema: {
            anyOf: [{ required: ["city"] }, { $ref: "#/$defs/Near" }],
            $defs: { Near: { required: ["lat", "lng"] } },
            properties: { city: { type: "string" }, lat: { type: "number" }, lng: { type: "number" } },
            type: "object",
          },
          name: "weather",
        },
      ],
    });
    assert.deepEqual(errors, []);
    const context = { isUserActivated: true, surface: undefined } as unknown as DataContext;
    const find = catalogs[0]!.functions.get("find") as FunctionImplementation;
    await assert.rejects(async () => find.execute({}, context), /match 0 of its oneOf/);
    await assert.rejects(async () => find.execute({ id: "23", name: "Ohrid" }, context), /match 2 of its oneOf/);
    assert.equal(await find.execute({ name: "Ohrid" }, context), "Found");
    const weather = catalogs[0]!.functions.get("weather") as FunctionImplementation;
    await assert.rejects(async () => weather.execute({ lat: 41.1 }, context), /none of its anyOf/);
    assert.equal(await weather.execute({ lat: 41.1, lng: 20.8 }, context), "Found");
    assert.equal(await weather.execute({ city: "Ohrid", lat: 41.1, lng: 20.8 }, context), "Found");
    assert.deepEqual(ran, [
      { args: { name: "Ohrid" }, name: "find" },
      { args: { lat: 41.1, lng: 20.8 }, name: "weather" },
      { args: { city: "Ohrid", lat: 41.1, lng: 20.8 }, name: "weather" },
    ]);
  });

  it("resolves a tool's reference to its own property, as within its schema", () => {
    const { catalogs, errors } = catalogsWith({
      runTool: async () => "Routed",
      tools: [
        {
          inputSchema: {
            properties: {
              destination: { $ref: "#/properties/origin" },
              origin: { properties: { city: { type: "string" } }, required: ["city"], type: "object" },
            },
            required: ["origin", "destination"],
            type: "object",
          },
          name: "route",
        },
      ],
    });
    assert.deepEqual(errors, []);
    const route = catalogs[0]!.functions.get("route") as FunctionImplementation;
    assert.equal(
      route.schema.safeParse({ destination: { city: "Struga" }, origin: { city: "Ohrid" } }).success,
      true,
    );
    assert.equal(route.schema.safeParse({ destination: { town: "Struga" }, origin: { city: "Ohrid" } }).success, false);
  });

  it("tells the agent a tool's whole input schema, with its definitions and its alternatives", () => {
    const document = a2uiAppCatalogDocument("app", [], {
      bindings: false,
      tools: [
        {
          inputSchema: {
            $defs: { Id: { type: "string" } },
            oneOf: [{ required: ["id"] }, { required: ["name"] }],
            properties: { id: { $ref: "#/$defs/Id" }, name: { type: "string" } },
            type: "object",
          },
          name: "find",
        },
      ],
    }) as { $defs?: unknown; functions?: Record<string, { properties: { args: Record<string, unknown> } }> };
    const args = document.functions!.find!.properties.args;
    assert.deepEqual(args.oneOf, [{ required: ["id"] }, { required: ["name"] }]);
    assert.deepEqual(args.properties, { id: { $ref: "#/$defs/find/$defs/Id" }, name: { type: "string" } });
    assert.deepEqual(Object.keys(document.$defs as object), ["find"]);
  });

  it("gives up on a tool that doesn't answer in time", async () => {
    mock.timers.enable({ apis: ["setTimeout"] });
    try {
      const { catalogs } = catalogsWith({ runTool: () => new Promise(() => undefined), tools: [{ name: "slow" }] });
      const slow = catalogs[0]!.functions.get("slow") as FunctionImplementation;
      const running = slow.execute({}, { isUserActivated: false } as unknown as DataContext) as Promise<unknown>;
      mock.timers.tick(A2UI_TOOL_TIMEOUT_MS);
      await assert.rejects(running, /slow did not answer within 30s/);
    } finally {
      mock.timers.reset();
    }
  });
});

describe("what the views of the basic catalog read", () => {
  it("normalises a ChoicePicker's options: a string value each, its label else its value", () => {
    assert.deepEqual(
      choiceOptionsOf([{ label: "Relaxed", value: "relaxed" }, { value: "packed" }, { label: "No value" }, { value: 3 }, "x"]),
      [
        { label: "Relaxed", value: "relaxed" },
        { label: "packed", value: "packed" },
      ],
    );
    assert.deepEqual(choiceOptionsOf(undefined), []);
  });

  it("reads what the agent tells assistive technology", () => {
    assert.deepEqual(a2uiAccessibilityOf({ description: "More", hidden: true, label: "", live: "polite" }), {
      description: "More",
      hidden: true,
      live: "polite",
    });
    assert.deepEqual(a2uiAccessibilityOf({ live: "loud" }), {});
    assert.deepEqual(a2uiAccessibilityOf("label"), {});
  });

  it("reads an error of the A2UI core whatever it holds", () => {
    assert.deepEqual(errorOf({ code: "VALIDATION_FAILED", message: "bad", path: "/a", surfaceId: "s" }), {
      code: "VALIDATION_FAILED",
      message: "bad",
      path: "/a",
      surfaceId: "s",
    });
    assert.deepEqual(errorOf({ message: 3 }), { code: "EXECUTION_ERROR", message: "3" });
  });
});
