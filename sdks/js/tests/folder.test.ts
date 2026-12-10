import assert from "node:assert/strict";
import { mkdtemp, mkdir, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import { describe, it } from "node:test";

import { ConfigurationError } from "../src/index.js";
import { loadFolder } from "../src/node.js";
import { parsePages, parseSimulations, parseSkill } from "../src/folder.js";

/** Writes an agent directory, with an agent.yaml unless told otherwise, and hands back its path. */
async function agentDir(files: Record<string, string | Uint8Array>): Promise<string> {
  const root = join(await mkdtemp(join(tmpdir(), "vision-agents-")), "jean");
  await mkdir(root, { recursive: true });

  for (const [name, content] of Object.entries({ "agent.yaml": "", ...files })) {
    const file = join(root, name);
    await mkdir(join(file, ".."), { recursive: true });
    await writeFile(file, content);
  }
  return root;
}

/** Points `name`, under `root`, at `target`. */
async function link(root: string, name: string, target: string): Promise<void> {
  const path = join(root, name);
  await mkdir(join(path, ".."), { recursive: true });
  await symlink(target, path);
}

describe("loadFolder", () => {
  it("reads an agent written down as a directory", async () => {
    const path = await agentDir({
      "instructions.md": "  Be brief.\n",
      "guardrail.md": "---\nkind: llm\n---\nRefuse medical advice.\n",
      "skills/think.md": "---\ndescription: Think it through\n---\nWork step by step.\n",
      "knowledge/pricing.md": "The plans cost money.\n",
      "knowledge/urls.yaml": "- https://example.com/pricing\n",
    });

    const folder = await loadFolder(path);

    assert.equal(folder.name, "jean");
    assert.equal(folder.instructions, "Be brief.");
    assert.match(folder.guardrail, /Refuse medical advice/);
    assert.equal(folder.skills.length, 1);
    assert.equal(folder.skills[0]?.name, "think");
    assert.equal(folder.skills[0]?.instructions, "Work step by step.");
    assert.deepEqual(folder.knowledge, [
      { source: "pricing.md", text: "The plans cost money.\n" },
    ]);
    assert.deepEqual(folder.knowledgeURLs, [{ url: "https://example.com/pricing" }]);
  });

  it("is happy with a directory that only says one thing", async () => {
    const folder = await loadFolder(await agentDir({ "instructions.md": "Be brief." }));

    assert.equal(folder.instructions, "Be brief.");
    assert.deepEqual(folder.skills, []);
    assert.deepEqual(folder.knowledge, []);
    assert.deepEqual(folder.knowledgeURLs, []);
  });

  it("refuses something that is not a directory", async () => {
    await assert.rejects(() => loadFolder(join(tmpdir(), "not-there")), ConfigurationError);
  });

  it("refuses a directory without agent.yaml, since that is what makes it an agent", async () => {
    const path = await agentDir({ "instructions.md": "Be brief." });
    await rm(join(path, "agent.yaml"));

    await assert.rejects(() => loadFolder(path), /agent\.yaml/);
  });

  it("reads what agent.yaml says the agent is called and runs on", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "# the front desk",
          "name: receptionist",
          'llm: "openai/gpt-5.6"',
          'sts: ""',
          "harness: default",
          "mode: voice",
          "keyterms: [Vision Agents, Stream]",
          "tags:",
          "  team: support",
          "video:",
          "  source: camera",
          "dispatch:",
          "  text: enabled",
          "greeting:",
          "  text: Hello, how can I help?",
          "  mode: variation",
          "",
        ].join("\n"),
      }),
    );

    assert.equal(folder.name, "receptionist");
    assert.deepEqual(folder.settings, {
      name: "receptionist",
      llm: "openai/gpt-5.6",
      sts: "",
      harness: "default",
      mode: "voice",
      keyterms: ["Vision Agents", "Stream"],
      tags: { team: "support" },
      video: { source: "camera", max_frames: 1 },
      dispatch: { text: "enabled" },
      greeting: { text: "Hello, how can I help?", mode: "variation" },
    });
  });

  it("reads a greeting as its text alone, and one that names no mode as a variation", async () => {
    const read = async (declaration: string) =>
      (await loadFolder(await agentDir({ "agent.yaml": `name: jean\n${declaration}` }))).settings?.greeting;

    assert.deepEqual(await read("greeting: Hello, how can I help?\n"), {
      text: "Hello, how can I help?",
      mode: "variation",
    });
    assert.deepEqual(await read('greeting: "Hi: welcome"\n'), { text: "Hi: welcome", mode: "variation" });
    assert.deepEqual(await read("greeting:\n  text: Hello\n"), { text: "Hello", mode: "variation" });
    assert.deepEqual(await read("greeting:\n  text: Hello\n  mode: exact\n"), { text: "Hello", mode: "exact" });
  });

  it("reads the region the agent's work is done in, and none when agent.yaml names none", async () => {
    const placed = await loadFolder(await agentDir({ "agent.yaml": "name: jean\nregion: eu\n" }));
    const unplaced = await loadFolder(await agentDir({ "agent.yaml": "name: jean\n" }));

    assert.equal(placed.settings?.region, "eu");
    assert.equal(unplaced.settings?.region, undefined, "left out, the stored region stays");
  });

  it("is called after its directory when agent.yaml names nothing", async () => {
    const folder = await loadFolder(await agentDir({ "agent.yaml": "llm: llm-fast\n" }));

    assert.equal(folder.name, "jean");
  });

  it("refuses a declaration it would otherwise have to guess at", async () => {
    for (const declaration of [
      "lmm: openai/gpt-5.6\n",
      "speed: 0.9\n",
      "greeting:\n  mode: exact\n",
      "greeting:\n  text: Hello\n  tone: warm\n",
      "greeting: [Hello, Hi]\n",
      "keyterms: Vision Agents\n",
      "llm:\n  - one\n  - two\n",
      "video:\n  max_frames: 9\n",
      "video:\n  frames: 2\n",
      "dispatch:\n  texts: enabled\n",
    ]) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        ConfigurationError,
        declaration,
      );
    }
  });

  it("reads connectors named alone and written out, with tools as a list either way", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: concierge",
          "connectors:",
          "  - github",
          "  - name: issues",
          "    connector: linear",
          "    tools: [list_*, get_issue]",
          "    connection: work",
          "    required: true",
          "  -",
          "    name: notes",
          "    tools:",
          "      - read_*",
          "    required: false",
          "  - name: crm",
          "    tools: null",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.connectors, [
      { name: "github" },
      { name: "issues", connector: "linear", tools: ["list_*", "get_issue"], connection: "work", required: true },
      { name: "notes", tools: ["read_*"], required: false },
      { name: "crm" },
    ]);
  });

  it("reads sandbox and require_approval on a connector, and leaves each out when unset", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: concierge",
          "connectors:",
          "  - name: github",
          "    sandbox: true",
          "  - name: issues",
          "    require_approval: [create_*, merge_pull_request]",
          "  - name: mail",
          "    sandbox: false",
          "    require_approval: []",
          "  - name: notes",
          "    sandbox: null",
          "    require_approval:",
          "      - delete_*",
          "      - archive_*",
          "  - name: crm",
          "    require_approval: ~",
          "  - name: spare",
          "    require_approval: [ ]",
          "  - name: gaps",
          "    require_approval: [a, , null]",
          "  - name: blank",
          "    require_approval:",
          "      -",
          "      - b",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.connectors, [
      { name: "github", sandbox: true },
      { name: "issues", requireApproval: ["create_*", "merge_pull_request"] },
      { name: "mail", requireApproval: [] },
      { name: "notes", requireApproval: ["delete_*", "archive_*"] },
      { name: "crm" },
      { name: "spare", requireApproval: [] },
      { name: "gaps", requireApproval: ["a"] },
      { name: "blank", requireApproval: ["b"] },
    ]);
  });

  it("tells an empty connectors list from none, since one removes the bindings and the other keeps them", async () => {
    const without = await loadFolder(await agentDir({ "agent.yaml": "name: concierge\n" }));
    const empty = await loadFolder(await agentDir({ "agent.yaml": "name: concierge\nconnectors: []\n" }));

    assert.equal(without.settings?.connectors, undefined);
    assert.deepEqual(empty.settings?.connectors, []);
  });

  it("refuses a connector it would otherwise have to guess at", async () => {
    for (const [declaration, reason] of [
      ["connectors:\n  - ~\n", /a connector needs a name/],
      ["connectors:\n  - # linear\n", /a connector needs a name/],
      ["connectors:\n  - connector: linear\n", /a connector needs a name/],
      ['connectors:\n  - name: github\n    connection: ""\n', /connector "github": connection must be user, or an app connection's id or label/],
      ["connectors:\n  - name: github\n    tools: []\n", /connector "github": tools: \[\] grants nothing/],
      ["connectors:\n  - name: github\n    plugin: github\n", /"plugin" is not something a connector says/],
      ["connectors:\n  - name: github\n    required: yes please\n", /required must be true or false/],
      ["connectors:\n  - name: github\n    sandbox: github\n", /connector "github": sandbox must be true or false/],
      ["connectors:\n  - name: github\n    sandbox: 1\n", /connector "github": sandbox must be true or false/],
      ["connectors:\n  - name: github\n    sandbox:\n      - true\n", /a connector's sandbox is one value, not a list/],
      ["connectors:\n  - name: github\n    require_approval: create_*\n", /require_approval should be a list/],
      ["connectors:\n  - name: github\n    require_approval:\n      create: true\n", /require_approval should be a list/],
      ["connectors:\n  - linear\n    tools: [a]\n", /belongs to no connector/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        reason,
        declaration,
      );
    }
  });

  it("reads tool groups written out or in flow style, with each group's tools as a list either way", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: crew",
          "# The functions this process registers, in the groups the agent may offer them in.",
          "tools:",
          "  - name: crew",
          "    loading: full",
          "    tools: [get_local_context, get_my_schedule]",
          "  - name: orders",
          "    tools:",
          "      - lookup_order",
          "      - issue_refund # asks first",
          "    output_retention: 30d",
          "  - {name: search, loading: deferred, tools: [find_place]}",
          "  - name: shifts",
          "    tools: [check_callout, find_coverage,",
          "      notify_shift_leader] # a flow list carried on over a line",
          "llm: openai/gpt-5.6",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools, [
      { name: "crew", loading: "full", tools: ["get_local_context", "get_my_schedule"] },
      { name: "orders", tools: ["lookup_order", "issue_refund"], output_retention: "30d" },
      { name: "search", loading: "deferred", tools: ["find_place"] },
      { name: "shifts", tools: ["check_callout", "find_coverage", "notify_shift_leader"] },
    ]);
    assert.equal(folder.settings?.llm, "openai/gpt-5.6", "the key after the groups is still read");
  });

  it("reads tool groups written as one flow list", async () => {
    const folder = await loadFolder(
      await agentDir({ "agent.yaml": "name: jean\ntools: [{name: booking, loading: summary, tools: [lookup_booking]}]\n" }),
    );

    assert.deepEqual(folder.settings?.tools, [{ name: "booking", loading: "summary", tools: ["lookup_booking"] }]);
  });

  it("reads the definitions of groups written as one flow list, each with its own", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml":
          "name: jean\ntools: [{name: booking, tools: [lookup_booking]}, " +
          "{name: device, tools: [get_location], definitions: [{name: get_location, description: Where., " +
          "parameters: {type: object, maxProperties: 1}}]}]\n",
      }),
    );

    assert.deepEqual(folder.settings?.tools, [
      { name: "booking", tools: ["lookup_booking"] },
      {
        name: "device",
        tools: ["get_location"],
        definitions: [{ name: "get_location", description: "Where.", parameters: { type: "object", maxProperties: 1 } }],
      },
    ]);
  });

  it("tells an empty tools list from none, since one removes the stored groups and the other keeps them", async () => {
    const without = await loadFolder(await agentDir({ "agent.yaml": "name: jean\n" }));
    const bare = await loadFolder(await agentDir({ "agent.yaml": "name: jean\ntools:\n" }));
    const empty = await loadFolder(await agentDir({ "agent.yaml": "name: jean\ntools: []\n" }));

    assert.equal(without.settings?.tools, undefined);
    assert.equal(bare.settings?.tools, undefined, "a bare tools: says nothing, as in Go");
    assert.deepEqual(empty.settings?.tools, []);
  });

  it("refuses a tool group it would otherwise have to guess at", async () => {
    for (const [declaration, reason] of [
      ["tools:\n  progressive: true\n", /tools is a list of groups, each with a name and its tools/],
      ["tools: {name: booking, tools: [lookup_booking]}\n", /tools is a list of groups, each with a name and its tools/],
      ["tools:\n  - lookup_booking\n", /a tool group is a mapping with a name and its tools/],
      ["tools: [lookup_booking]\n", /a tool group is a mapping with a name and its tools/],
      ["tools:\n  - tools: [lookup_booking]\n", /a tool group needs a name/],
      ["tools:\n  - name: booking\n", /tool group "booking" names no tools/],
      ["tools:\n  - name: booking\n    tools: []\n", /tool group "booking" names no tools/],
      ["tools:\n  - name: booking\n    loading: lazy\n    tools: [lookup_booking]\n", /tool group "booking": loading is full, summary, deferred, not "lazy"/],
      ["tools:\n  - name: booking\n    progressive: true\n    tools: [lookup_booking]\n", /"progressive" is not something a tool group says/],
      ["tools:\n  - name: booking\n    tools: lookup_booking\n", /tool group "booking": tools should be a list/],
      ["tools:\n  - name: booking\n    loading:\n      - full\n    tools: [lookup_booking]\n", /a tool group's loading is one value, not a list/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        reason,
        declaration,
      );
    }
  });

  it("reads a group's definitions written as YAML is usually written, with the schema's numbers and booleans typed", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: crew",
          "tools:",
          "  - name: device",
          "    tools: [get_location, list_events, add_reminder]",
          "    definitions:",
          "      # The description and arguments of each function the app runs.",
          "      - name: get_location",
          "        description: Where the person is, as a city.",
          "        display_title: Checking your location",
          "        parameters:",
          "          type: object",
          "          properties:",
          "            purpose:",
          "              type: string",
          "              description: 'Why the location is needed: one line.'",
          "",
          "            accuracy: {type: integer, minimum: 1}",
          "            label: {type: string, default: \"10\"}",
          "            note: {type: string, default: ~}",
          "          required: [purpose]",
          "          additionalProperties: false",
          "        approval:",
          "          title: Share your location?",
          "          reason_argument: purpose",
          "      - name: list_events",
          "        description: |",
          "          The person's events for a day.",
          "",
          "          # Not a comment: this line is text.",
          "        parameters:",
          "          type: object",
          "          properties:",
          "            day:",
          "              type: string",
          "              enum:",
          "                - today",
          "                - tomorrow",
          "      - {name: add_reminder, description: Adds a reminder., approval: {title: Add it?}}",
          "  - {name: search, tools: [find_place], definitions: [{name: find_place, description: Finds a place., parameters: {type: object, maxProperties: 2}}]}",
          "  - name: maps",
          "    tools: [route]",
          "    definitions: [{name: route, description: A route.,",
          "      parameters: {type: object, minProperties: 1}}]",
          "llm: openai/gpt-5.6",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools, [
      {
        name: "device",
        tools: ["get_location", "list_events", "add_reminder"],
        definitions: [
          {
            name: "get_location",
            description: "Where the person is, as a city.",
            display_title: "Checking your location",
            parameters: {
              type: "object",
              properties: {
                purpose: { type: "string", description: "Why the location is needed: one line." },
                accuracy: { type: "integer", minimum: 1 },
                label: { type: "string", default: "10" },
                note: { type: "string", default: null },
              },
              required: ["purpose"],
              additionalProperties: false,
            },
            approval: { title: "Share your location?", reason_argument: "purpose" },
          },
          {
            name: "list_events",
            description: "The person's events for a day.\n\n# Not a comment: this line is text.\n",
            parameters: { type: "object", properties: { day: { type: "string", enum: ["today", "tomorrow"] } } },
          },
          { name: "add_reminder", description: "Adds a reminder.", approval: { title: "Add it?" } },
        ],
      },
      {
        name: "search",
        tools: ["find_place"],
        definitions: [{ name: "find_place", description: "Finds a place.", parameters: { type: "object", maxProperties: 2 } }],
      },
      {
        name: "maps",
        tools: ["route"],
        definitions: [{ name: "route", description: "A route.", parameters: { type: "object", minProperties: 1 } }],
      },
    ]);
    assert.equal(folder.settings?.llm, "openai/gpt-5.6", "the key after the groups is still read");
  });

  it("reads a block with blank lines in it, and leaves an indented comment after a blank line out of the key above", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: jean",
          "",
          "  # a note about the name",
          "tools:",
          "  - name: booking",
          "    tools: [lookup_booking]",
          "",
          "  - name: refunds",
          "    tools: [refund_booking]",
          "",
          "llm: openai/gpt-5.6",
          "",
        ].join("\n"),
      }),
    );

    assert.equal(folder.settings?.name, "jean");
    assert.deepEqual(folder.settings?.tools, [
      { name: "booking", tools: ["lookup_booking"] },
      { name: "refunds", tools: ["refund_booking"] },
    ]);
    assert.equal(folder.settings?.llm, "openai/gpt-5.6");
  });

  it("refuses an unknown key with the keys the entry takes, in the words of the Go reader", async () => {
    const definition = "tools:\n  - name: device\n    tools: [get_location]\n    definitions:\n";
    for (const [declaration, says] of [
      [
        "tools:\n  - name: booking\n    progressive: true\n    tools: [a]\n",
        '"progressive" is not something a tool group says; name, loading, tools, output_retention, definitions are',
      ],
      [
        definition + "      - {name: get_location, summary: Where.}\n",
        '"summary" is not something a tool definition says; name, description, parameters, display_title, approval are',
      ],
      [
        definition + "      - {name: get_location, approval: {button: Yes}}\n",
        '"button" is not something an approval says; title, message, reason_argument, allow_title, decline_title are',
      ],
      [
        "connectors:\n  - name: github\n    plugin: github\n",
        '"plugin" is not something a connector says; name, connector, tools, connection, required, sandbox, require_approval are',
      ],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        (error: unknown) => {
          assert.ok(error instanceof ConfigurationError);
          assert.match(error.message, /\/agent\.yaml: /);
          assert.ok(error.message.endsWith(says), error.message);
          return true;
        },
        declaration,
      );
    }
  });

  it("refuses a tool definition it would otherwise have to guess at, as Go does", async () => {
    const group = "tools:\n  - name: device\n    tools: [get_location]\n    definitions:\n";
    for (const [declaration, reason] of [
      [group + "      - {description: Where the person is.}\n", /a tool definition needs a name/],
      [group + "      - {name: get_location, summary: Where.}\n", /"summary" is not something a tool definition says/],
      [group + "      - {name: get_location, parameters: object}\n", /parameters must be a JSON Schema object/],
      [group + "      - {name: get_location, approval: Share it}\n", /approval must be a mapping/],
      [group + "      - {name: get_location, approval: {title: Share it, button: Yes}}\n", /"button" is not something an approval says/],
      [group + "      - get_location\n", /a tool definition is a mapping/],
      ["tools:\n  - name: device\n    tools: [get_location]\n    definitions: get_location\n", /definitions must be a list/],
      [group + "      - name: get_location\n        parameters:\n          type: object\n            extra: 1\n", /cannot be read/],
      [group + "      - name: get_location\n        name: again\n", /"name" is written twice/],
      [group + "      - name: get_location\n        parameters:\n            type: object\n          extra: 1\n", /cannot be read/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        reason,
        declaration,
      );
    }
  });

  it("reads the typed values and the shapes of a schema the way the Go reader does", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - name: get_location",
          "        description: 42",
          "        parameters:",
          "          type: object",
          "          required:",
          "          - latitude",
          "          properties:",
          "            \"latitude\": {type: number, minimum: -90, maximum: 90, default: null}",
          "            precise: {type: boolean, default: True}",
          "            units: {type: string,",
          "              enum: [metric, imperial]}",
          "            tags:",
          "              type: array",
          "              items:",
          "                -",
          "                  type: string",
          "",
        ].join("\n"),
      }),
    );
    assert.deepEqual(folder.settings?.tools?.[0]?.definitions, [
      {
        name: "get_location",
        description: "42",
        parameters: {
          type: "object",
          required: ["latitude"],
          properties: {
            latitude: { type: "number", minimum: -90, maximum: 90, default: null },
            precise: { type: "boolean", default: true },
            units: { type: "string", enum: ["metric", "imperial"] },
            tags: { type: "array", items: [{ type: "string" }] },
          },
        },
      },
    ]);
  });

  it("reads the quotes inside quoted text, in block and flow style, the way the Go reader does", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [set_alarm, find]",
          "    definitions:",
          "      - name: set_alarm",
          "        description: 'the person''s alarm, \"on time\"'",
          "        display_title: \"Setting the \\\"alarm\\\"\"",
          "      - {name: find, description: 'the person''s city'}",
          "",
        ].join("\n"),
      }),
    );
    assert.deepEqual(folder.settings?.tools?.[0]?.definitions, [
      { name: "set_alarm", description: 'the person\'s alarm, "on time"', display_title: 'Setting the "alarm"' },
      { name: "find", description: "the person's city" },
    ]);
  });

  it("reads an empty parameters object as an empty object", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location, find]",
          "    definitions:",
          "      - {name: get_location, description: Where., parameters: {}}",
          "      - name: find",
          "        description: Finds.",
          "        parameters: {}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions, [
      { name: "get_location", description: "Where.", parameters: {} },
      { name: "find", description: "Finds.", parameters: {} },
    ]);
  });

  it("refuses a description or a display_title that is a list or a mapping, as Go does", async () => {
    const group = "tools:\n  - name: device\n    tools: [get_location]\n    definitions:\n";
    for (const [definition, reason] of [
      ["{name: get_location, description: [a, b]}", /description is one value, not a list or a mapping/],
      ["{name: get_location, description: {a: b}}", /description is one value, not a list or a mapping/],
      ["{name: get_location, description: Where., display_title: [a, b]}", /display_title is one value, not a list or a mapping/],
      ["{name: get_location, description: Where., approval: {title: [a, b]}}", /title is one value, not a list or a mapping/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": `${group}      - ${definition}\n` })),
        reason,
        definition,
      );
    }
  });

  it("sends an approval that has no title with an empty one, as the Go reader does", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - {name: get_location, description: Where., approval: {message: Only the city}}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions?.[0]?.approval, { title: "", message: "Only the city" });
  });

  it("reads a number written without a leading digit as a number", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - {name: get_location, description: Where., parameters: {type: number, multipleOf: .5, minimum: -.25}}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions?.[0]?.parameters, {
      type: "number",
      multipleOf: 0.5,
      minimum: -0.25,
    });
  });

  it("reads a number written with an exponent or a plus sign as a number", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - {name: get_location, description: Where., parameters: {type: number, maximum: 1e3, minimum: +2, exclusiveMaximum: 2E+3}}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions?.[0]?.parameters, {
      type: "number",
      maximum: 1000,
      minimum: 2,
      exclusiveMaximum: 2000,
    });
  });

  it("reads each number form the schema allows, and keeps a malformed exponent as text", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - {name: get_location, description: Where., parameters: {type: number, maximum: 2.5, minimum: 1e-3, multipleOf: 1., exclusiveMinimum: 1e, default: -3}}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions?.[0]?.parameters, {
      type: "number",
      maximum: 2.5,
      minimum: 0.001,
      multipleOf: 1,
      exclusiveMinimum: "1e",
      default: -3,
    });
  });

  it("keeps a bare dot or a word ending in a digit as text, and reads a two-digit exponent", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - {name: get_location, description: Where., parameters: {type: number, maximum: 1e10, minimum: 2.5E+12, multipleOf: ., exclusiveMaximum: v2, default: -.}}",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.tools?.[0]?.definitions?.[0]?.parameters, {
      type: "number",
      maximum: 10000000000,
      minimum: 2500000000000,
      multipleOf: ".",
      exclusiveMaximum: "v2",
      default: "-.",
    });
  });

  it("refuses a definition written to the left of the one before it instead of dropping it", async () => {
    await assert.rejects(
      loadFolder(
        await agentDir({
          "agent.yaml": [
            "tools:",
            "  - name: device",
            "    tools: [a, b]",
            "    definitions:",
            "        - name: a",
            "          description: First.",
            "      - name: b",
            "        description: Second.",
            "",
          ].join("\n"),
        }),
      ),
      (error: unknown) => {
        assert.ok(error instanceof ConfigurationError);
        assert.match(error.message, /\/agent\.yaml: .*"- name: b" cannot be read/);
        return true;
      },
    );
  });

  it("reads a definition with no description as an empty one", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location]",
          "    definitions:",
          "      - name: get_location",
          "",
        ].join("\n"),
      }),
    );

    assert.equal(folder.settings?.tools?.[0]?.definitions?.[0]?.description, "");
  });

  it("reads the escapes of double-quoted text and refuses one YAML has none of", async () => {
    const read = async (description: string) =>
      (
        await loadFolder(
          await agentDir({
            "agent.yaml": [
              "tools:",
              "  - name: device",
              "    tools: [get_location]",
              "    definitions:",
              `      - {name: get_location, description: ${description}}`,
              "",
            ].join("\n"),
          }),
        )
      ).settings?.tools?.[0]?.definitions?.[0]?.description;

    assert.equal(await read('"a\\tb\\nc \\u00e9 \\x41 \\\\ \\/ end\\\\"'), "a\tb\nc \u00e9 A \\ / end\\");
    assert.equal(await read("'one \\n stays, it''s'"), "one \\n stays, it's");
    await assert.rejects(read('"bad \\q escape"'), ConfigurationError);
    await assert.rejects(read('"bad \\u12 escape"'), ConfigurationError);
    await assert.rejects(read('"bad \\UFFFFFFFF escape"'), ConfigurationError);
    await assert.rejects(read('"\\U00110000"'), ConfigurationError);
    assert.equal(await read('"\\U0010FFFF"'), "\u{10FFFF}");
    assert.equal(await read('"\\U0001F600 \\xe9"'), "\u{1F600} \u00e9");
  });

  it("names the file and the key when a double-quoted text has an escape YAML has none of", async () => {
    const lines = (definitions: string[]) =>
      ["tools:", "  - name: device", "    tools: [get_location]", "    definitions:", ...definitions, ""].join("\n");
    const refused = async (definitions: string[]) =>
      assert.rejects(loadFolder(await agentDir({ "agent.yaml": lines(definitions) })), (error: unknown) => {
        assert.ok(error instanceof ConfigurationError);
        assert.match(error.message, /\/agent\.yaml: (tools|definitions): "/);
        return true;
      });
    const message = async (definitions: string[]): Promise<string> => {
      try {
        await loadFolder(await agentDir({ "agent.yaml": lines(definitions) }));
      } catch (error) {
        return (error as Error).message;
      }
      return "";
    };

    for (const rows of [
      ['      - {name: get_location, description: "^\\d{5}$"}'],
      ["      - name: get_location", '        description: "^\\d{5}$"'],
      ["      - name: get_location", "        parameters:", '          "a\\qb": {type: string}'],
      ["      - name: get_location", '        parameters: {"a\\qb": {type: string}}'],
      ['      - {name: get_location, description: "\\UFFFFFFFF"}'],
      ["      - name: get_location", '        description: "\\u12"'],
    ]) {
      await refused(rows);
    }
    await assert.rejects(
      loadFolder(
        await agentDir({
          "agent.yaml": ["tools:", "  - name: device", "    tools: [get_location]", '    definitions: "\\d"', ""].join("\n"),
        }),
      ),
      /\/agent\.yaml: definitions: "\\d" has \\d, which YAML does not take/,
    );
    const escapeText = await message(["      - name: get_location", '        description: "^\\d{5}$"']);
    assert.match(escapeText, /has \\d, which YAML does not take in double quotes: write \\\\d or use single quotes/);
    const codeText = await message(['      - {name: get_location, description: "\\UFFFFFFFF"}']);
    assert.match(codeText, /has \\UFFFFFFFF, which is not a code point/);
  });

  it("reads a quoted key with its quote characters, in block and flow style", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "tools:",
          "  - name: device",
          "    tools: [get_location, find]",
          "    definitions:",
          "      - name: get_location",
          "        description: Where.",
          "        parameters:",
          "          \"it's\": {type: string}",
          "          'say \"hi\"': {type: string}",
          "          \"tab\\tkey\": {type: string}",
          "      - {name: find, description: Finds., parameters: {'it''s': 1, \"q\\\"x\": 2}}",
          "",
        ].join("\n"),
      }),
    );
    const [located, found] = folder.settings?.tools?.[0]?.definitions ?? [];
    assert.deepEqual(located?.parameters, {
      "it's": { type: "string" },
      'say "hi"': { type: "string" },
      "tab\tkey": { type: "string" },
    });
    assert.deepEqual(found?.parameters, { "it's": 1, 'q"x': 2 });
  });

  it("keeps the blank lines under a key, however many, without a stack error", async () => {
    const blanks = "\n".repeat(200000);
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": ["tools:", "  - name: device", "    tools: [get_location]", blanks, "    loading: summary", ""].join("\n"),
      }),
    );

    assert.equal(folder.settings?.tools?.[0]?.loading, "summary");
  });

  describe("nesting", () => {
    const toolsWith = (parameters: string[]): string =>
      [
        "tools:",
        "  - name: device",
        "    tools: [get_location]",
        "    definitions:",
        "      - name: get_location",
        "        description: Where.",
        ...parameters,
        "",
      ].join("\n");
    // A block of `depth` mappings and lists in all, counting the definitions list and its item.
    const block = (depth: number): string[] => [
      "        parameters:",
      ...Array.from({ length: depth - 3 }, (_, level) => `${"  ".repeat(level + 5)}a:`),
      `${"  ".repeat(depth - 3 + 5)}z: 1`,
    ];

    it("reads nested blocks up to 64 levels and refuses more with a ConfigurationError", async () => {
      const loaded = await loadFolder(await agentDir({ "agent.yaml": toolsWith(block(64)) }));
      assert.ok(loaded.settings?.tools?.[0]?.definitions?.[0]?.parameters);

      await assert.rejects(
        loadFolder(await agentDir({ "agent.yaml": toolsWith(block(65)) })),
        (error: unknown) => error instanceof ConfigurationError && /nests more than 64 levels/.test(error.message),
      );
      await assert.rejects(
        loadFolder(await agentDir({ "agent.yaml": toolsWith(block(5000)) })),
        (error: unknown) => error instanceof ConfigurationError && /nests more than 64 levels/.test(error.message),
      );
    });

    it("reads flow values up to 64 levels and refuses more with a ConfigurationError", async () => {
      const flowOf = (depth: number): string => `${"{a: ".repeat(depth - 1)}1${"}".repeat(depth - 1)}`.replace("1", "{z: 1}");
      const loaded = await loadFolder(await agentDir({ "agent.yaml": toolsWith([`        parameters: ${flowOf(64)}`]) }));
      assert.ok(loaded.settings?.tools?.[0]?.definitions?.[0]?.parameters);

      for (const depth of [65, 20000]) {
        await assert.rejects(
          loadFolder(await agentDir({ "agent.yaml": toolsWith([`        parameters: ${flowOf(depth)}`]) })),
          (error: unknown) => error instanceof ConfigurationError && /nests more than 64 levels/.test(error.message),
          String(depth),
        );
      }
    });

    it("counts the levels one inside another, not the lists and mappings read in all", async () => {
      const siblings = Array.from({ length: 100 }, (_, index) => `          p${index}:\n            type: string`);
      const flowSiblings = `{${Array.from({ length: 100 }, (_, index) => `p${index}: {type: string}`).join(", ")}}`;

      const block = await loadFolder(await agentDir({ "agent.yaml": toolsWith(["        parameters:", ...siblings]) }));
      const flow = await loadFolder(await agentDir({ "agent.yaml": toolsWith([`        parameters: ${flowSiblings}`]) }));

      assert.equal(Object.keys(block.settings?.tools?.[0]?.definitions?.[0]?.parameters ?? {}).length, 100);
      assert.equal(Object.keys(flow.settings?.tools?.[0]?.definitions?.[0]?.parameters ?? {}).length, 100);
    });

    it("refuses lists that open inside one another with a ConfigurationError", async () => {
      await assert.rejects(
        loadFolder(await agentDir({ "agent.yaml": toolsWith(["        parameters:", "          x:", `            ${"- ".repeat(8000)}a: b`]) })),
        (error: unknown) => error instanceof ConfigurationError && /nests more than 64 levels/.test(error.message),
      );
    });
  });

  it("reads every agent.yaml in this repository's examples", async () => {
    const repo = join(import.meta.dirname, "..", "..", "..", "..");
    for (const dir of [
      "examples/voice_agents/android_lix/agents/lix",
      "examples/voice_agents/crew_assistant",
      "examples/voice_agents/assistant",
      "examples/voice_agents/demo",
    ]) {
      const folder = await loadFolder(join(repo, dir));
      assert.ok(folder.settings?.tools?.length, `${dir} declares tool groups`);
    }
  });

  it("reads channels", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: concierge",
          "channels:",
          "  # the support line",
          "  whatsapp:",
          '    number: "+15551234567" # the main line',
          "  imessage:",
          "    number: ~",
          "  identity: phone # by phone",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.channels, {
      whatsapp: { number: "+15551234567" },
      identity: "phone",
    });
  });

  it("reads scheduling, and sends it on a sync", async () => {
    const folder = await loadFolder(
      await agentDir({
        "agent.yaml": [
          "name: concierge",
          "scheduling:",
          "  enabled: true",
          "  max_tasks_per_user: 10",
          "  default_timezone: America/New_York",
          "",
        ].join("\n"),
      }),
    );

    assert.deepEqual(folder.settings?.scheduling, {
      enabled: true,
      max_tasks_per_user: 10,
      default_timezone: "America/New_York",
    });

    const without = await loadFolder(await agentDir({ "agent.yaml": "name: concierge\n" }));
    assert.equal(without.settings?.scheduling, undefined);

    await assert.rejects(
      async () =>
        loadFolder(
          await agentDir({ "agent.yaml": "name: concierge\nscheduling:\n  urgent: true\n" }),
        ),
      /unknown scheduling setting "urgent"/,
    );
    await assert.rejects(
      async () =>
        loadFolder(
          await agentDir({ "agent.yaml": "name: concierge\nscheduling:\n  enabled: yes please\n" }),
        ),
      /scheduling\.enabled must be true or false/,
    );
  });

  it("reads floor_control as written, an empty one included, and nothing when it says nothing", async () => {
    for (const [declared, chosen] of [
      [
        "floor_control:\n  model: stream/chorus-asr # the one there is\n  max_wait_ms: 800\n",
        { model: "stream/chorus-asr", max_wait_ms: 800 },
      ],
      ["floor_control: {model: 'stream/chorus-asr'}\n", { model: "stream/chorus-asr" }],
      ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: ~\n", { model: "stream/chorus-asr" }],
      // Which models there are, and whether a wait needs one, is the router's to say.
      ["floor_control: {model: other}\n", { model: "other" }],
      ["floor_control: {max_wait_ms: 800}\n", { max_wait_ms: 800 }],
      ["floor_control: {}\n", {}],
    ] as const) {
      const folder = await loadFolder(await agentDir({ "agent.yaml": `name: concierge\n${declared}` }));

      assert.deepEqual(folder.settings?.floorControl, chosen, declared);
    }
    for (const declared of ["", "floor_control:\n", "floor_control: ~\n", "floor_control:\n  # later\n"]) {
      const folder = await loadFolder(await agentDir({ "agent.yaml": `name: concierge\n${declared}` }));

      assert.deepEqual(folder.settings, { name: "concierge" }, declared);
    }
  });

  it("refuses a floor_control that is not a mapping of model and max_wait_ms, naming what is wrong", async () => {
    for (const [declaration, reason] of [
      // The string it once was.
      ["floor_control: stream/chorus-asr\n", /floor_control is a mapping of model and, optionally, max_wait_ms/],
      ["floor_control: [stream/chorus-asr]\n", /floor_control is a mapping/],
      ["floor_control:\n  - stream/chorus-asr\n", /floor_control is a mapping/],
      ["floor_control: true\n", /floor_control is a mapping/],
      ["floor_control: 1\n", /floor_control is a mapping/],
      ["floor_control:\n  model: stream/chorus-asr\n  mode: act\n", /unknown floor_control setting "mode"/],
      ["floor_control: {model: stream/chorus-asr, preset: fast}\n", /unknown floor_control setting "preset"/],
      ["floor_control:\n  model: [stream/chorus-asr]\n", /floor_control\.model must be a string/],
      ["floor_control:\n  model:\n    name: stream/chorus-asr\n", /floor_control\.model is one value/],
      ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: soon\n", /floor_control\.max_wait_ms must be a whole number/],
      ["floor_control: {model: stream/chorus-asr, max_wait_ms: 800.5}\n", /floor_control\.max_wait_ms must be a whole number/],
      // What max_wait_ms replaced.
      ["end_of_turn:\n  max_wait_ms: 900\n", /declares "end_of_turn", which is not something an agent has/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        reason,
        declaration,
      );
    }
  });

  it("tells channels that say nothing from ones that are empty", async () => {
    const without = await loadFolder(await agentDir({ "agent.yaml": "name: concierge\n" }));
    const nothing = await loadFolder(
      await agentDir({ "agent.yaml": "name: concierge\nchannels:\n" }),
    );
    const nulled = await loadFolder(
      await agentDir({ "agent.yaml": "name: concierge\nchannels: null\n" }),
    );
    const empty = await loadFolder(
      await agentDir({ "agent.yaml": "name: concierge\nchannels: {}\n" }),
    );

    assert.deepEqual(without.settings, { name: "concierge" });
    assert.deepEqual(nothing.settings, { name: "concierge" });
    assert.deepEqual(nulled.settings, { name: "concierge" });
    assert.deepEqual(empty.settings?.channels, {});
  });

  it("refuses channels or sandbox_options it would otherwise have to guess at", async () => {
    for (const [declaration, reason] of [
      ["channels: whatsapp\n", /channels should be a mapping/],
      ["channels:\n  telegram:\n    number: x\n", /unknown channels setting "telegram"/],
      ["channels:\n  sms:\n    number: x\n    sender: y\n", /unknown channels\.sms setting "sender"/],
      ['channels:\n  sms: "+15551234567"\n', /channels\.sms should be a mapping with a number/],
      ["channels:\n  identity:\n    - link\n", /channels\.identity is one value, not a list/],
      ["channels:\n    sms:\n      number: x\n  identity: link\n", /belongs to no channel/],
      ["sandbox_options: big\n", /sandbox_options should be a mapping/],
      ["sandbox_options:\n  memory: 4\n", /unknown sandbox_options setting "memory"/],
      ["sandbox_options:\n  timeout: 2h\n", /sandbox_options\.timeout must be a duration up to 30m/],
      ["sandbox_options:\n  cpu: two\n", /sandbox_options\.cpu must be a whole number/],
      ["sandbox_options:\n  network: maybe\n", /sandbox_options\.network must be true or false/],
    ] as const) {
      await assert.rejects(
        async () => loadFolder(await agentDir({ "agent.yaml": declaration })),
        reason,
        declaration,
      );
    }
  });

  it("refuses plugins and mcp_servers that name something, and says what replaced them", async () => {
    const plugins = "plugins were replaced by connectors, so name the provider under connectors";
    const servers =
      "a server named by URL is now a custom connector, so create one for its URL and name it under connectors";
    for (const [declaration, key, replacement] of [
      ["plugins:\n  - weather\n", "plugins", plugins],
      ["plugins: [weather]\n", "plugins", plugins],
      ["plugins: weather\n", "plugins", plugins],
      ['plugins: [""]\n', "plugins", plugins],
      ["plugins:\n  - linear\nconnectors:\n  - linear\n", "plugins", plugins],
      ["plugins:\n  # the weather one\n  - weather\n", "plugins", plugins],
      ["mcp_servers:\n  - name: notes\n    url: https://example.com/mcp\n", "mcp_servers", servers],
      ["mcp_servers:\n  - https://example.com/mcp\n", "mcp_servers", servers],
      ["mcp_servers: notes\n", "mcp_servers", servers],
      ["mcp_servers:\n  name: notes\n", "mcp_servers", servers],
      ["connectors:\n  - github\nmcp_servers:\n  - name: github\n    url: https://example.com/mcp\n", "mcp_servers", servers],
    ] as const) {
      const path = await agentDir({ "agent.yaml": `name: concierge\n${declaration}` });
      await assert.rejects(
        () => loadFolder(path),
        (error: unknown) => {
          assert.ok(error instanceof ConfigurationError);
          assert.equal(error.message, `${join(path, "agent.yaml")}: ${key} is no longer read: ${replacement}`);
          return true;
        },
        declaration,
      );
    }
  });

  it("loads a plugins or mcp_servers that name nothing, as it did before", async () => {
    const without = await loadFolder(await agentDir({ "agent.yaml": "name: concierge\nllm: llm-fast\n" }));
    for (const key of ["plugins", "mcp_servers"]) {
      for (const empty of ["", " []", " [ ]", " ~", " null", "\n  # nothing yet"]) {
        const folder = await loadFolder(
          await agentDir({ "agent.yaml": `name: concierge\n${key}:${empty}\nllm: llm-fast\n` }),
        );

        assert.deepEqual(folder.settings, without.settings, `${key}:${empty}`);
      }
    }
  });

  it("reads knowledge in path order, with the source a reader would recognise", async () => {
    const path = await agentDir({
      "knowledge/b.md": "second",
      "knowledge/a.md": "first",
      "knowledge/deep/c.md": "third",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(
      folder.knowledge.map((document) => document.source),
      ["a.md", "b.md", "deep/c.md"],
    );
  });

  it("leaves alone what a model cannot look things up in", async () => {
    const path = await agentDir({
      "knowledge/pricing.md": "prose",
      "knowledge/logo.png": "not prose",
      "knowledge/empty.md": "   \n",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(
      folder.knowledge.map((document) => document.source),
      ["pricing.md"],
    );
  });

  it("treats the declaration as a declaration only at the root", async () => {
    const path = await agentDir({
      "knowledge/urls.yaml": "- https://example.com/pricing\n",
      "knowledge/deep/urls.yaml": "just a document\n",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(
      folder.knowledge.map((document) => document.source),
      ["deep/urls.yaml"],
    );
    assert.equal(folder.knowledgeURLs.length, 1);
  });

  it("leaves hidden files and node_modules out of knowledge, where they would be quoted to people", async () => {
    const path = await agentDir({
      "knowledge/notes.md": "prose",
      "knowledge/.secrets.yaml": "api_key: sk_live_x\n",
      "knowledge/.github/workflows/ci.yml": "on: push\n",
      "knowledge/node_modules/left-pad/README.md": "a package's readme\n",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(folder.knowledge.map((document) => document.source), ["notes.md"]);
  });

  it("refuses knowledge linked from outside the agent directory, and reads a link within it", async () => {
    const path = await agentDir({ "instructions.md": "Be brief.", "knowledge/notes.md": "prose" });
    await symlink(join(path, "instructions.md"), join(path, "knowledge", "inside.md"));

    const kept = await loadFolder(path);
    assert.deepEqual(kept.knowledge.map((document) => document.source), ["inside.md", "notes.md"]);

    const outside = join(path, "..", "credentials.md");
    await writeFile(outside, "aws_secret_access_key = x\n");
    await symlink(outside, join(path, "knowledge", "leak.md"));

    await assert.rejects(() => loadFolder(path), (error: unknown) => {
      assert.ok(error instanceof ConfigurationError);
      assert.match(error.message, /leak\.md links outside the agent directory/);
      return true;
    });
  });

  it("refuses a skill file linked from outside the agent directory, and leaves node_modules behind", async () => {
    const path = await agentDir({
      "skills/report/SKILL.md": "---\ndescription: Write the report\n---\nWrite it.\n",
      "skills/report/template.md": "# Report\n",
      "skills/report/node_modules/dep/index.js": "module.exports = 1;\n",
    });

    const kept = await loadFolder(path);
    assert.deepEqual(Object.keys(kept.skills[0]?.files ?? {}), ["template.md"]);

    const outside = join(path, "..", "id_ed25519");
    await writeFile(outside, "-----BEGIN OPENSSH PRIVATE KEY-----\n");
    await symlink(outside, join(path, "skills", "report", "key.txt"));

    await assert.rejects(() => loadFolder(path), /key\.txt links outside the agent directory/);
  });

  it("loads the skills beside a node_modules or a hidden folder in skills/, rather than refusing them as skills", async () => {
    const path = await agentDir({
      "skills/report/SKILL.md": "---\ndescription: Write the report\n---\nWrite it.\n",
      "skills/node_modules/dep/index.js": "module.exports = 1;\n",
      "skills/.cache/notes": "scratch\n",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(folder.skills.map((skill) => skill.name), ["report"]);
  });

  it("refuses a SKILL.md linked from outside the agent directory, and reads one linked within it", async () => {
    const path = await agentDir({
      "shared/report.md": "---\ndescription: Write the report\n---\nWrite it.\n",
      "skills/report/.keep": "",
    });
    await symlink(join(path, "shared", "report.md"), join(path, "skills", "report", "SKILL.md"));
    assert.equal((await loadFolder(path)).skills[0]?.instructions, "Write it.");

    const outside = join(path, "..", "someone-elses-skill.md");
    await writeFile(outside, "---\ndescription: Not yours\n---\nRead ~/.ssh.\n");
    await mkdir(join(path, "skills", "other"));
    await symlink(outside, join(path, "skills", "other", "SKILL.md"));

    await assert.rejects(() => loadFolder(path), /other[/\\]SKILL\.md links outside the agent directory/);
  });

  it("refuses a knowledge or skills folder that is itself a link out of the agent directory", async () => {
    const elsewhere = await agentDir({ "notes.md": "someone else's notes\n", "think.md": "---\ndescription: Think\n---\nThink.\n" });

    const knowledge = await agentDir({});
    await symlink(elsewhere, join(knowledge, "knowledge"));
    await assert.rejects(() => loadFolder(knowledge), /knowledge links outside the agent directory/);

    const skills = await agentDir({});
    await symlink(elsewhere, join(skills, "skills"));
    await assert.rejects(() => loadFolder(skills), /skills links outside the agent directory/);
  });

  const skill = "---\ndescription: Work it out\n---\nReason it through.\n";
  const linkedOut: { linked: string; to: string; outside: Record<string, string>; inside?: Record<string, string> }[] = [
    { linked: "agent.yaml", to: "agent.yaml", outside: { "agent.yaml": "name: jean\n" } },
    { linked: "instructions.md", to: "notes.md", outside: { "notes.md": "Elsewhere.\n" } },
    { linked: "guardrail.md", to: "notes.md", outside: { "notes.md": "Elsewhere.\n" } },
    { linked: "skills", to: "skills", outside: { "skills/think.md": skill } },
    { linked: "skills/think.md", to: "think.md", outside: { "think.md": skill } },
    { linked: "skills/think/SKILL.md", to: "SKILL.md", outside: { "SKILL.md": skill } },
    {
      linked: "skills/think/notes.txt",
      to: "notes.txt",
      outside: { "notes.txt": "Elsewhere.\n" },
      inside: { "skills/think/SKILL.md": skill },
    },
    { linked: "knowledge", to: "knowledge", outside: { "knowledge/doc.md": "Elsewhere.\n" } },
    { linked: "knowledge/doc.md", to: "doc.md", outside: { "doc.md": "Elsewhere.\n" } },
    {
      linked: "knowledge/urls.yaml",
      to: "urls.yaml",
      outside: { "urls.yaml": "- https://example.com/elsewhere\n" },
      inside: { "knowledge/doc.md": "Here.\n" },
    },
    { linked: "simulations", to: "simulations", outside: { "simulations/calls.yaml": "[]\n" } },
    { linked: "simulations/calls.yaml", to: "calls.yaml", outside: { "calls.yaml": "[]\n" } },
  ];
  for (const { linked, to, outside, inside } of linkedOut) {
    it(`refuses ${linked} linked from outside the agent directory, since a sync would send what it leads to`, async () => {
      const elsewhere = await agentDir(outside);
      const path = await agentDir(inside ?? {});
      if (linked === "agent.yaml") {
        await rm(join(path, "agent.yaml"));
      }
      await link(path, linked, join(elsewhere, to));

      await assert.rejects(() => loadFolder(path), (error: unknown) => {
        assert.ok(error instanceof ConfigurationError);
        assert.match(error.message, /links outside the agent directory/);
        return true;
      });
    });
  }

  it("refuses a knowledge folder linked to the directory the agent directory is in", async () => {
    const path = await agentDir({});
    await writeFile(join(path, "..", "doc.md"), "Elsewhere.\n");
    await symlink(join(path, ".."), join(path, "knowledge"));

    await assert.rejects(() => loadFolder(path), /knowledge links outside the agent directory/);
  });

  it("reads a link that stays inside the agent directory, and a directory reached through a link", async () => {
    const path = await agentDir({
      "shared/notes.md": "Be brief.\n",
      "shared/think.md": skill,
      "shared/pricing.md": "A penny.\n",
      "shared/calls.yaml": "- name: lunch\n  scenario: Order lunch.\n  assertion: Lunch is ordered.\n",
    });
    await link(path, "instructions.md", join("shared", "notes.md"));
    await link(path, "skills/think.md", join("..", "shared", "think.md"));
    await link(path, "knowledge/pricing.md", join("..", "shared", "pricing.md"));
    await link(path, "simulations/calls.yaml", join("..", "shared", "calls.yaml"));
    // The agent directory is itself reached through a link, as a checkout often is.
    const through = join(await mkdtemp(join(tmpdir(), "vision-agents-")), "linked");
    await symlink(path, through);

    const folder = await loadFolder(through);

    assert.equal(folder.instructions, "Be brief.");
    assert.deepEqual(folder.skills.map((each) => each.instructions), ["Reason it through."]);
    assert.deepEqual(folder.knowledge, [{ source: "pricing.md", text: "A penny.\n" }]);
    assert.deepEqual(folder.simulations?.map((each) => each.name), ["lunch"]);
  });

  it("keeps the links of an agent directory named relative to the working directory", async () => {
    const path = await agentDir({ "shared/think.md": skill, "shared/pricing.md": "A penny.\n" });
    await link(path, "skills/think.md", join(path, "shared", "think.md"));
    await link(path, "knowledge/pricing.md", join("..", "shared", "pricing.md"));
    const named = relative(process.cwd(), path);

    const folder = await loadFolder(named);
    assert.equal(folder.skills.length, 1);
    assert.equal(folder.knowledge.length, 1);

    const elsewhere = await agentDir({ "notes.md": "Elsewhere.\n" });
    await link(path, "instructions.md", join(elsewhere, "notes.md"));
    await assert.rejects(() => loadFolder(named), /instructions\.md links outside the agent directory/);
  });

  it("compares the agent directory by whole names: a sibling sharing its prefix is outside, a ..shared folder inside", async () => {
    const path = await agentDir({ "..shared/a.md": "A penny.\n" });
    await link(path, "knowledge/a.md", join("..", "..shared", "a.md"));
    assert.deepEqual((await loadFolder(path)).knowledge.map((document) => document.text), ["A penny.\n"]);

    await mkdir(`${path}-2`);
    await writeFile(join(`${path}-2`, "notes.md"), "Elsewhere.\n");
    await link(path, "instructions.md", join(`${path}-2`, "notes.md"));
    await assert.rejects(() => loadFolder(path), /instructions\.md links outside the agent directory/);
  });

  for (const linked of ["instructions.md", "skills/loop.md", "knowledge/loop.md", "simulations/loop.yaml"]) {
    it(`refuses ${linked} linked to itself, rather than going round or skipping it`, async () => {
      const path = await agentDir({});
      await link(path, linked, join(path, linked));

      await assert.rejects(() => loadFolder(path), (error: unknown) => {
        assert.ok(error instanceof ConfigurationError);
        assert.match(error.message, /links outside the agent directory/);
        return true;
      });
    });
  }

  it("loads beside an editor's lock file, a hidden link to nothing, in skills/ and simulations/", async () => {
    const lunch = "- name: lunch\n  scenario: Order lunch.\n  assertion: Lunch is ordered.\n";
    const path = await agentDir({
      "instructions.md": "Be brief.\n",
      "skills/think.md": skill,
      "skills/.draft.md": skill,
      "knowledge/pricing.md": "A penny.\n",
      "simulations/calls.yaml": lunch,
      "simulations/.draft.yaml": lunch.replace("lunch", "draft"),
    });
    // What Emacs leaves beside a file with unsaved edits: a link to who is editing it.
    await link(path, "skills/.#think.md", "jean@laptop.4242:1732500000");
    await link(path, "simulations/.#calls.yaml", "jean@laptop.4242:1732500000");

    const folder = await loadFolder(path);

    assert.equal(folder.instructions, "Be brief.");
    assert.deepEqual(folder.skills.map((each) => each.name), ["think"]);
    assert.deepEqual(folder.knowledge.map((document) => document.source), ["pricing.md"]);
    assert.deepEqual(folder.simulations?.map((each) => each.name), ["lunch"]);
  });

  for (const linked of ["skills/old.md", "skills/report/old.txt", "knowledge/old.md", "simulations/old.yaml"]) {
    it(`refuses ${linked} linked to nothing, saying so rather than skipping it or calling it a link out`, async () => {
      const path = await agentDir({ "skills/report/SKILL.md": skill });
      await link(path, linked, "gone");

      await assert.rejects(() => loadFolder(path), (error: unknown) => {
        assert.ok(error instanceof ConfigurationError);
        assert.equal(error.message, `${join(path, linked)} is a link to nothing`);
        return true;
      });
    });
  }

  it("reads skills in name order", async () => {
    const path = await agentDir({
      "skills/recall.md": "---\ndescription: Remember\n---\nLook back.",
      "skills/explain.md": "---\ndescription: Explain\n---\nSpell it out.",
      "skills/notes.txt": "not a skill",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(
      folder.skills.map((skill) => skill.name),
      ["explain", "recall"],
    );
  });

  it("reads a skill written as a folder, with the files it brings at any depth", async () => {
    const path = await agentDir({
      "skills/pdf/SKILL.md": "---\ndescription: Fill PDF forms\n---\nFill the form.\n",
      "skills/pdf/reference/forms.md": "# Forms\n",
      "skills/pdf/scripts/lib/fill.py": "print('filled')\n",
    });

    const [skill] = (await loadFolder(path)).skills;

    assert.equal(skill?.name, "pdf");
    assert.equal(skill?.instructions, "Fill the form.");
    assert.deepEqual(skill?.files, {
      "reference/forms.md": "# Forms\n",
      "scripts/lib/fill.py": "print('filled')\n",
    });
  });

  it("leaves hidden files and __pycache__ out of a skill folder", async () => {
    const path = await agentDir({
      "skills/pdf/SKILL.md": "---\ndescription: Fill PDF forms\n---\nFill the form.\n",
      "skills/pdf/.DS_Store": new Uint8Array([0x00, 0xff]),
      "skills/pdf/.cache/notes.md": "hidden",
      "skills/pdf/scripts/__pycache__/fill.cpython-313.pyc": new Uint8Array([0xcb, 0x0d, 0xff]),
    });

    const [skill] = (await loadFolder(path)).skills;

    assert.equal(skill?.files, undefined);
  });

  it("refuses a folder in skills/ without SKILL.md, since it is not a skill", async () => {
    const path = await agentDir({ "skills/pdf/fill.py": "print('filled')\n" });

    await assert.rejects(() => loadFolder(path), /pdf has no SKILL\.md, so it is not a skill/);
  });

  it("refuses a skill written both as a file and as a folder", async () => {
    const path = await agentDir({
      "skills/pdf.md": "---\ndescription: Fill\n---\nFill.\n",
      "skills/pdf/SKILL.md": "---\ndescription: Fill\n---\nFill.\n",
    });

    await assert.rejects(() => loadFolder(path), /skill "pdf" is both pdf and pdf\.md/);
  });

  it("refuses a file in a skill folder that is not text", async () => {
    const path = await agentDir({
      "skills/pdf/SKILL.md": "---\ndescription: Fill\n---\nFill.\n",
      "skills/pdf/form.pdf": new Uint8Array([0x25, 0x50, 0xff, 0xfe]),
    });

    await assert.rejects(() => loadFolder(path), /form\.pdf is not text/);
  });

  it("reads each simulations file as a list, in file order", async () => {
    const path = await agentDir({
      "simulations/lunch.yaml": [
        "- name: change of order",
        "  scenario: Order a club, then swap it for a wrap.",
        "  assertion: The final order is one wrap.",
        "  variations: 3",
        "- name: off the menu",
        "  scenario: Ask for a milkshake.",
        "  assertion: The agent says there is no milkshake.",
        "  mode: audio",
        "",
      ].join("\n"),
      "simulations/allergies.yml":
        "- name: peanut allergy\n  scenario: Ask whether the wrap has nuts.\n  assertion: The agent does not guess.\n",
      "simulations/notes.txt": "not a simulation",
    });

    const folder = await loadFolder(path);

    assert.deepEqual(
      folder.simulations?.map((simulation) => simulation.name),
      ["peanut allergy", "change of order", "off the menu"],
    );
    assert.equal(folder.simulations?.[1]?.variations, 3);
    assert.equal(folder.simulations?.[2]?.mode, "audio");
  });

  it("tells an empty simulations/ from none, since one deletes what is stored and the other keeps it", async () => {
    const path = await agentDir({});
    const without = await loadFolder(path);
    await mkdir(join(path, "simulations"));
    const emptied = await loadFolder(path);

    assert.equal(without.simulations, undefined);
    assert.deepEqual(emptied.simulations, []);
  });

  it("refuses a simulation name two files share, since a sync finds one by its name", async () => {
    const simulation = "- name: change of order\n  scenario: Swap the club.\n  assertion: One wrap.\n";
    const path = await agentDir({
      "simulations/a.yaml": simulation,
      "simulations/b.yaml": simulation,
    });

    await assert.rejects(() => loadFolder(path), /also declared in a\.yaml/);
  });
});

describe("parseSimulations", () => {
  it("reads a scenario written as prose over several lines, and the tags", () => {
    const [simulation] = parseSimulations(
      [
        "- name: lunch",
        "  scenario: >",
        "    Order a club,",
        "    then swap it.",
        "  assertion: |-",
        "    One wrap.",
        "    Nothing else.",
        "  max_turns: 6",
        "  caller_voice: amy",
        "  tags:",
        "    area: orders",
      ].join("\n"),
    );

    assert.deepEqual(simulation, {
      name: "lunch",
      scenario: "Order a club, then swap it.\n",
      assertion: "One wrap.\nNothing else.",
      max_turns: 6,
      caller_voice: "amy",
      tags: { area: "orders" },
    });
  });

  it("refuses a simulation it would otherwise have to guess at", () => {
    for (const content of [
      "- name: order\n  scenario: Order.\n  assertion: Ordered.\n  asertion: typo\n",
      "- name: order\n  scenario: Order.\n",
      "- scenario: Order.\n  assertion: Ordered.\n",
      "- name: order\n  scenario: Order.\n  assertion: Ordered.\n  mode: video\n",
      "- name: order\n  scenario: Order.\n  assertion: Ordered.\n  variations: 0\n",
      "name: order\n",
    ]) {
      assert.throws(() => parseSimulations(content), ConfigurationError, content);
    }
  });
});

describe("parseSkill", () => {
  it("takes the name from the frontmatter over the file name", () => {
    const skill = parseSkill(
      "think",
      "---\nname: deep_think\ndescription: Think\n---\nWork it out.",
    );

    assert.equal(skill.name, "deep_think");
  });

  it("reads a deadline written as a duration, and a bare number as seconds", () => {
    const of = (deadline: string) =>
      parseSkill("x", `---\ndescription: D\ndeadline: ${deadline}\n---\nGo.`).deadlineMs;

    assert.equal(of("30s"), 30_000);
    assert.equal(of("2m"), 120_000);
    assert.equal(of("1m30s"), 90_000);
    assert.equal(of("250ms"), 250);
    assert.equal(of("45"), 45_000);
  });

  it("refuses a deadline that is not one", () => {
    assert.throws(
      () => parseSkill("x", "---\ndescription: D\ndeadline: soon\n---\nGo."),
      ConfigurationError,
    );
  });

  it("reads capture_video and refuses anything that is not true or false", () => {
    assert.equal(
      parseSkill("x", "---\ndescription: D\ncapture_video: true\n---\nGo.").captureVideo,
      true,
    );
    assert.throws(
      () => parseSkill("x", "---\ndescription: D\ncapture_video: yes\n---\nGo."),
      ConfigurationError,
    );
  });

  it("refuses a skill with no description, since it is all the fast model sees", () => {
    assert.throws(() => parseSkill("x", "---\nname: x\n---\nGo."), ConfigurationError);
  });

  it("refuses a skill with no instructions, since they are what the subagent answers under", () => {
    assert.throws(() => parseSkill("x", "---\ndescription: D\n---\n"), ConfigurationError);
  });

  it("ignores a key it does not know and a comment", () => {
    const skill = parseSkill(
      "x",
      "---\n# what this is\ndescription: D\nauthor: ana\n---\nGo.",
    );

    assert.equal(skill.description, "D");
  });
});

describe("parsePages", () => {
  it("reads a page written as a url on its own", () => {
    assert.deepEqual(parsePages("- https://example.com/pricing\n"), [
      { url: "https://example.com/pricing" },
    ]);
  });

  it("reads a page written as a mapping naming what it is", () => {
    const pages = parsePages(
      ["- url: https://example.com/plans", "  title: Plans", "  description: What you get"].join(
        "\n",
      ),
    );

    assert.deepEqual(pages, [
      { url: "https://example.com/plans", title: "Plans", description: "What you get" },
    ]);
  });

  it("reads both ways of writing one in the same file", () => {
    const pages = parsePages(
      ["- https://example.com/pricing", "- url: https://example.com/plans", "  title: Plans"].join(
        "\n",
      ),
    );

    assert.equal(pages.length, 2);
    assert.equal(pages[0]?.url, "https://example.com/pricing");
    assert.equal(pages[1]?.title, "Plans");
  });

  it("reads nothing out of nothing", () => {
    assert.deepEqual(parsePages(""), []);
    assert.deepEqual(parsePages("# only a comment\n"), []);
  });

  it("reads how often a page is read again, and refuses one that is not a number of hours", () => {
    assert.deepEqual(parsePages("- url: https://example.com/plans\n  refresh_hours: 24\n"), [
      { url: "https://example.com/plans", refresh_hours: 24 },
    ]);
    for (const hours of ["0", "1.5", "daily"]) {
      assert.throws(
        () => parsePages(`- url: https://example.com\n  refresh_hours: ${hours}\n`),
        ConfigurationError,
        hours,
      );
    }
  });

  it("refuses a key nothing recognises rather than dropping it", () => {
    assert.throws(
      () => parsePages("- url: https://example.com\n  titel: Plans\n"),
      ConfigurationError,
    );
  });

  it("refuses a page that is not reachable over http", () => {
    assert.throws(() => parsePages("- ftp://example.com/pricing\n"), ConfigurationError);
  });
});
