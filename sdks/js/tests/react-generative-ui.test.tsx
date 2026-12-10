import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { ReactNode } from "react";
import { renderToString } from "react-dom/server";

import { AgentSessionState, type AIMessage, previewMessage } from "../src/agent-session-state.js";
import {
  AI_UI_ACTION_MAX_BYTES,
  type AIUIAction,
  aiUIActionJSON,
  aiUIActionProblem,
  AIUICascade,
  aiUIClientToolJSON,
  aiUIComponentDefinitionJSON,
  AIUIComponentView,
  type AIUIDocument,
  aiUIDocumentOf,
  AIUIEntranceContext,
  AIUIHost,
  type AIUIHostOptions,
  aiUILinkScheme,
  aiUIMediaSource,
  AIUIParameterType,
  aiUIPublicMediaURL,
  type AIUIRenderer,
  aiUISentence,
  AIUIToolError,
  aiUITypeName,
  aiUIWords,
  decodeAIUIArguments,
  defineAIUIComponent,
  isPublicWebURL,
  isWebOrEmailLink,
  parseAIUIComponentDefinition,
  requiredAIUIParameter,
  useAIUIHostRefresh,
} from "../src/react.js";
import { aiUICamelCase, aiUIDate } from "../src/react/generative-ui/arguments.js";
import { utf8ByteLength } from "../src/react/generative-ui/helpers.js";
import { hooked } from "./hooked.js";
import { mounted } from "./mounted.js";

// The portable JSON of three app components, as every platform's tests describe them.
const uiComponents = [
  {
    description: "One place of a plan, with its photo and a short summary.",
    events: [{ description: "Tapping the card asks you about the place.", name: "ask_about" }],
    name: "place_card",
    parameters: {
      properties: {
        note: { description: "One short line about it for this plan", type: "string" },
        title: { description: "The place's exact English Wikipedia title", type: "string" },
      },
      required: ["title"],
      type: "object",
      "x-order": ["title", "note"],
    },
  },
  {
    description: "A map of a plan with a pin for each place.",
    events: [{ description: "Tapping a pin asks you about that place.", name: "select_place" }],
    name: "trip_map",
    parameters: {
      properties: {
        places: {
          description: "Every place of the plan, with its coordinates",
          items: {
            properties: { latitude: { type: "number" }, longitude: { type: "number" }, name: { type: "string" } },
            required: ["name", "latitude", "longitude"],
            type: "object",
            "x-order": ["name", "latitude", "longitude"],
          },
          type: "array",
        },
      },
      required: ["places"],
      type: "object",
      "x-order": ["places"],
    },
  },
  {
    description: "The person's own calendar for the days of a plan.",
    events: [],
    name: "calendar_check",
    parameters: {
      properties: {
        end: { description: "The last day, as YYYY-MM-DD", format: "date", type: "string" },
        start: { description: "The first day, as YYYY-MM-DD", format: "date", type: "string" },
      },
      required: ["start", "end"],
      type: "object",
      "x-order": ["start", "end"],
    },
  },
];

const replyWith = (id: string, ui?: { content: string; isStreaming?: boolean; format?: string; version?: string }): AIMessage =>
  previewMessage({
    id,
    role: "assistant",
    text: "Here.",
    parts: ui
      ? [{ type: "ui", format: ui.format ?? "a2ui", content: ui.content, isStreaming: ui.isStreaming ?? false, version: ui.version }]
      : [{ type: "text", text: "Here." }],
  });

const doc = (fields: Partial<AIUIDocument> & Pick<AIUIDocument, "content">): AIUIDocument => ({
  format: "a2ui",
  isStreaming: false,
  version: undefined,
  ...fields,
});

// A renderer that records what its engine was given, and shows a document's text.
const recordingRenderer = (format: string, supports?: (version: string | undefined) => boolean) => {
  const log: string[] = [];
  const renderer: AIUIRenderer = {
    createEngine: () => {
      log.push("engine");
      return {
        receive: (document, messageId) => log.push(`receive ${messageId} ${document.content}`),
        remove: (messageId) => log.push(`remove ${messageId}`),
        view: (document) => (document.content === "nothing" ? null : document.content),
      };
    },
    format,
    ...(supports ? { supports } : {}),
  };
  return { log, renderer };
};

const hostOf = (renderers: AIUIRenderer[], fields: Partial<AIUIHostOptions> = {}, openLink: (url: string) => void = () => undefined) =>
  new AIUIHost({ renderers, send: () => undefined, ...fields }, openLink);

const action = (name: string, messageId = "a1"): AIUIAction => ({ format: "a2ui", label: name, messageId, name, payload: {} });

const scriptLink = ["java", "script:alert(1)"].join("");

/** Runs `run` with `console.warn` recording what it was handed. */
const warned = (run: () => void): string[] => {
  const warnings: string[] = [];
  const { warn } = console;
  console.warn = (message: unknown) => warnings.push(String(message));
  try {
    run();
  } finally {
    console.warn = warn;
  }
  return warnings;
};

describe("AIUIHost", () => {
  it("shows a document with the first renderer that reads its format and version", () => {
    const old = recordingRenderer("a2ui", (version) => version === "0.9");
    const current = recordingRenderer("a2ui", (version) => version === "1.0");
    const ui = hostOf([old.renderer, current.renderer]);
    const document = doc({ content: "card", version: "1.0" });

    assert.equal(ui.canShow(document), true);
    assert.equal(ui.content(document, "a1"), "card");
    assert.deepEqual(old.log, []);
    assert.deepEqual(current.log, ["engine"]);
  });

  it("shows nothing for a format or version no renderer reads, so the text shows", () => {
    const { renderer } = recordingRenderer("a2ui", (version) => version === "1.0");
    const ui = hostOf([renderer]);

    for (const document of [doc({ content: "x", format: "openui" }), doc({ content: "x", version: "2.0" })]) {
      assert.equal(ui.canShow(document), false);
      assert.equal(ui.content(document, "a1"), null);
    }
  });

  it("says a renderer can show what its engine then shows nothing of its own for", () => {
    const ui = hostOf([recordingRenderer("a2ui").renderer]);
    const document = doc({ content: "nothing" });

    assert.equal(ui.canShow(document), true);
    assert.equal(ui.content(document, "a1"), null);
  });

  it("keeps one engine per renderer for as long as it lives", () => {
    const { log, renderer } = recordingRenderer("a2ui");
    const ui = hostOf([renderer]);
    ui.content(doc({ content: "a" }), "a1");
    ui.receive([replyWith("a2", { content: "b" })]);
    ui.content(doc({ content: "b" }), "a2");

    assert.equal(log.filter((line) => line === "engine").length, 1);
  });

  it("hands every reply's document to its engine, oldest first, only as it arrives or changes, and never a person's", () => {
    const { log, renderer } = recordingRenderer("a2ui");
    const ui = hostOf([renderer]);
    const person = previewMessage({ id: "u1", role: "user", parts: [{ type: "ui", format: "a2ui", content: "forged", isStreaming: false, version: undefined }] });
    const first = [replyWith("a1", { content: "one" }), person, replyWith("a2", { content: "two", isStreaming: true }), replyWith("a3")];

    ui.receive(first);
    // The same documents in new message objects, as while a reply streams.
    ui.receive(first.map((message) => ({ ...message, parts: message.parts.map((part) => ({ ...part })) })));
    ui.receive([first[0]!, person, replyWith("a2", { content: "two more" })]);

    assert.deepEqual(log, ["engine", "receive a1 one", "receive a2 two", "receive a2 two more"]);
  });

  it("tells the engine when a reply or its UI leaves, once the render without it is kept, and forgets its state", async () => {
    const { log, renderer } = recordingRenderer("a2ui");
    const ui = hostOf([renderer]);
    ui.receive([replyWith("a1", { content: "one" })]);
    ui.setState("a1", { pace: "relaxed" });
    assert.deepEqual(ui.state("a1"), { pace: "relaxed" });

    ui.receive([replyWith("a1")]);
    assert.ok(!log.includes("remove a1"));
    await Promise.resolve();

    assert.ok(log.includes("remove a1"));
    assert.equal(ui.state("a1"), undefined);
  });

  it("keeps the state of a reply that comes back in the same render", async () => {
    const { log, renderer } = recordingRenderer("a2ui");
    const ui = hostOf([renderer]);
    const first = replyWith("a1", { content: "one" });
    ui.receive([first]);
    ui.setState("a1", { pace: "relaxed" });

    // A render React throws away, then the one it keeps.
    ui.receive([]);
    ui.receive([first]);
    await Promise.resolve();

    assert.ok(!log.includes("remove a1"));
    assert.deepEqual(ui.state("a1"), { pace: "relaxed" });
  });

  it("shows the text of a reply whose UI failed, until it is written again", () => {
    const errors: string[] = [];
    const ui = hostOf([recordingRenderer("a2ui").renderer], { onRenderError: (_, messageId) => errors.push(messageId) });
    ui.receive([replyWith("a1", { content: "half", isStreaming: true })]);

    ui.fail("a1", new Error("broken"));
    ui.fail("a1", new Error("broken again"));
    assert.equal(ui.content(doc({ content: "half", isStreaming: true }), "a1"), null);
    assert.deepEqual(errors, ["a1"]);

    ui.receive([replyWith("a1", { content: "whole" })]);
    assert.equal(ui.hasFailed("a1"), false);
    assert.equal(ui.content(doc({ content: "whole" }), "a1"), "whole");
  });

  // Regression: on the web, a renderer that threw in `view()` or `receive()` threw through
  // MessageList, which calls them outside the generated UI's error boundary.
  it("shows the text of a reply whose renderer throws, and says so", () => {
    const errors: string[] = [];
    const throwing: AIUIRenderer = {
      createEngine: () => ({
        receive: (document) => {
          if (document.content === "bad receive") throw new Error("receive");
        },
        view: (document) => JSON.parse(document.content) as string,
      }),
      format: "a2ui",
    };
    const ui = hostOf([throwing], { onRenderError: (_, messageId) => errors.push(messageId) });

    assert.doesNotThrow(() => ui.receive([replyWith("a2", { content: "bad receive" })]));
    assert.equal(ui.hasFailed("a2"), true);

    assert.equal(ui.content(doc({ content: '{"unterminated', isStreaming: true }), "a1"), null);
    assert.equal(ui.hasFailed("a1"), true);
    assert.deepEqual(errors, ["a2", "a1"]);
  });

  it("shows the conversation again once after any number of refreshes in a render", async () => {
    const ui = hostOf([]);
    let shown = 0;
    ui.subscribe(() => (shown += 1));
    const before = ui.getVersion();

    ui.refresh();
    ui.refresh();
    ui.refresh();
    assert.equal(shown, 0);
    await Promise.resolve();

    assert.equal(shown, 1);
    assert.notEqual(ui.getVersion(), before);
  });

  it("sends a reply's actions in the order they happened, past one that fails", async () => {
    const sent: string[] = [];
    const failed: string[] = [];
    let release: () => void = () => undefined;
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    const ui = hostOf([], {
      onError: (_, failedAction) => failed.push(failedAction.name),
      send: async ({ name }) => {
        if (name === "first") await slow;
        if (name === "second") throw new Error("offline");
        sent.push(name);
      },
    });

    const results = Promise.all([ui.send(action("first")), ui.send(action("second")), ui.send(action("third"))]);
    release();

    assert.deepEqual(await results, [true, false, true]);
    assert.deepEqual(sent, ["first", "third"]);
    assert.deepEqual(failed, ["second"]);
  });

  it("does not send an action the agent's backend would refuse", async () => {
    const sent: string[] = [];
    const failed: string[] = [];
    const ui = hostOf([], { onError: (error) => failed.push(String(error)), send: ({ name }) => sent.push(name) });

    assert.equal(await ui.send(action("go", "")), false);
    assert.deepEqual(sent, []);
    assert.equal(failed.length, 1);
  });

  it("opens only web and email links by default, as the agent writes them, the platform's way", () => {
    assert.equal(isWebOrEmailLink("https://example.com"), true);
    assert.equal(isWebOrEmailLink("mailto:hi@example.com"), true);
    for (const link of ["tel:+123", "sms:+123", scriptLink, "file:///etc/passwd", "https:", "https:///path", "https://exa mple.com", "https://example.com/\u0007"]) {
      assert.deepEqual([link, isWebOrEmailLink(link)], [link, false]);
    }
    const opened: string[] = [];
    const ui = hostOf([], {}, (url) => opened.push(url));
    const warnings = warned(() => {
      ui.open(scriptLink);
      ui.open("not a link");
    });
    assert.deepEqual(opened, []);
    assert.deepEqual(warnings, [
      `A reply's UI asked to open ${scriptLink}, which isn't a web or email link`,
      "A reply's UI asked to open not a link, which isn't a link",
    ]);

    ui.open(" https://en.wikipedia.org/wiki/Ohrid ");
    assert.deepEqual(opened, ["https://en.wikipedia.org/wiki/Ohrid"]);
  });

  it("opens links the app's way when it says how", () => {
    const opened: string[] = [];
    const platform: string[] = [];
    hostOf([], { open: (url) => opened.push(url) }, (url) => platform.push(url)).open("tel:+123");

    assert.deepEqual(opened, ["tel:+123"]);
    assert.deepEqual(platform, []);
  });

  it("runs the app's tools for a reply's UI, and refuses one it does not have", async () => {
    const ui = hostOf([], { tools: [{ name: "weather", readOnly: true, run: ({ city }) => ({ city, sky: "clear" }) }] });

    assert.deepEqual(await ui.runTool("weather", { city: "Ohrid" }), { city: "Ohrid", sky: "clear" });
    await assert.rejects(ui.runTool("calendar"), { message: "No tool named calendar" });
  });

  it("runs a tool that changes something only from what the person did", async () => {
    const booked: unknown[] = [];
    const ui = hostOf([], {
      tools: [
        {
          name: "book_table",
          run: (args) => {
            booked.push(args);
            return { booked: true };
          },
        },
      ],
    });

    await assert.rejects(ui.runTool("book_table", { table: 4 }), (error) => error instanceof AIUIToolError && error.toolName === "book_table");
    assert.deepEqual(booked, []);
    assert.deepEqual(await ui.runTool("book_table", { table: 4 }, { userInitiated: true }), { booked: true });
    assert.deepEqual(booked, [{ table: 4 }]);
  });

  it("says which tool failed, and refuses output that isn't JSON", async () => {
    const ui = hostOf([], {
      tools: [
        {
          name: "offline",
          readOnly: true,
          run: () => {
            throw new Error("No network");
          },
        },
        { name: "bigint", readOnly: true, run: () => ({ self: 1n }) },
      ],
    });

    await assert.rejects(ui.runTool("offline"), { message: "offline failed: Error: No network" });
    await assert.rejects(ui.runTool("bigint"), { message: "bigint gave what isn't JSON" });
  });

  it("keeps the first of two tools of one name", async () => {
    const ui = hostOf([], {
      tools: [
        { name: "weather", readOnly: true, run: () => "first" },
        { name: "weather", readOnly: true, run: () => "second" },
      ],
    });

    assert.deepEqual(ui.toolNames, ["weather"]);
    assert.equal(await ui.runTool("weather"), "first");
  });

  it("describes the formats it reads, the app's components and its tools to the agent's backend", async () => {
    const renderer: AIUIRenderer = {
      capabilities: (components) => ({ catalog_id: "app", components: components.length }),
      createEngine: () => ({ view: () => null }),
      format: "a2ui",
    };
    // One whose capabilities take writing, such as its instructions.
    const written: AIUIRenderer = {
      capabilities: () => Promise.resolve({ instructions: "Write OpenUI." }),
      createEngine: () => ({ view: () => null }),
      format: "openui",
    };
    const definition = parseAIUIComponentDefinition(uiComponents[0])!;
    const ui = hostOf([renderer, written], {
      components: [defineAIUIComponent(definition, () => null)],
      tools: [{ name: "weather", description: "The sky over a city", readOnly: true, run: () => ({}) }],
    });

    assert.deepEqual(await ui.capabilities(), {
      components: [aiUIComponentDefinitionJSON(definition)],
      renderers: [
        { catalog_id: "app", components: 1, format: "a2ui" },
        { format: "openui", instructions: "Write OpenUI." },
      ],
      tools: [{ annotations: { readOnlyHint: true }, description: "The sky over a city", inputSchema: { type: "object" }, name: "weather" }],
      v: 1,
    });
    assert.equal(ui.component("place_card")?.definition, definition);
  });
});

describe("AIUIHost on an AgentSessionState", () => {
  it("asks the agent in the words of what the person did, with the action for its backend", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const ui = hostOf([], { send: (sent) => state.createResponse(sent.label, { uiAction: aiUIActionJSON(sent) }) });

    const done = await ui.send({ format: "a2ui", label: "Make it relaxed", messageId: "a1", name: "update_plan", payload: { pace: "relaxed" } });

    assert.equal(done, true);
    assert.deepEqual(
      state.state.getLatestValue().messages.map(({ role, text }) => [role, text]),
      [["user", "Make it relaxed"]],
    );
  });
});

describe("useAIUIHostRefresh", () => {
  it("renders again each time the host says to, and answers a version on the server too", async () => {
    const ui = hostOf([]);
    const view = hooked<{ host: AIUIHost | undefined }, number>(({ host }) => useAIUIHostRefresh(host), { host: ui });
    const first = view.current;

    ui.refresh();
    await view.settle((version) => version !== first);
    assert.equal(view.current, ui.getVersion());

    view.rerender({ host: undefined });
    assert.equal(view.current, 0);
    await view.unmount();

    // A server render, as of a page the web package hydrates, reads the host's version.
    const Version = () => <>{useAIUIHostRefresh(ui)}</>;
    assert.equal(renderToString(<Version />), String(ui.getVersion()));
  });
});

describe("AIUIComponentView", () => {
  const definition = parseAIUIComponentDefinition(uiComponents[0])!;
  const placeCard = defineAIUIComponent<{ title: string }>(definition, ({ args }) => <b>{args.title}</b>);
  const context = { emit: () => undefined, host: hostOf([]), isStreaming: false, messageId: "a1" };
  const Entrance = ({ children }: { children: ReactNode }) => <i data-entrance="">{children}</i>;

  it("brings an app's component in with the platform's entrance, and shows it at once outside one", async () => {
    const view = mounted(
      <AIUIEntranceContext.Provider value={Entrance}>
        <AIUIComponentView args={{ title: "Kaneo" }} component={placeCard} context={context} />
      </AIUIEntranceContext.Provider>,
    );
    assert.equal(view.html(), '<i data-entrance=""><b>Kaneo</b></i>');

    view.render(<AIUIComponentView args={{ title: "Kaneo" }} component={placeCard} context={context} />);
    assert.equal(view.html(), "<b>Kaneo</b>");
    await view.unmount();
  });

  it("shows nothing while the arguments don't fit, and leaves out one that throws, reporting it once written", async () => {
    const errors: string[] = [];
    const host = hostOf([], { onRenderError: (_, messageId) => errors.push(messageId) });
    const throwing = defineAIUIComponent<{ title: string }>(definition, () => {
      throw new Error("broken");
    });
    const { error } = console;
    console.error = () => undefined;
    try {
      const view = mounted(<AIUIComponentView args={{ note: "No title yet" }} component={placeCard} context={context} />);
      assert.equal(view.html(), "");

      view.render(<AIUIComponentView args={{ title: "Kaneo" }} component={throwing} context={{ ...context, host, isStreaming: true }} />);
      assert.equal(view.html(), "");
      assert.deepEqual(errors, []);

      view.render(<AIUIComponentView args={{ title: "Kaneo" }} component={throwing} context={{ ...context, host }} />);
      assert.deepEqual(errors, ["a1"]);
      await view.unmount();
    } finally {
      console.error = error;
    }
  });
});

describe("aiUIClientToolJSON", () => {
  it("tells the model a tool that doesn't say it only reads changes something", () => {
    assert.deepEqual(aiUIClientToolJSON({ name: "local_time" }), {
      annotations: { readOnlyHint: false },
      inputSchema: { type: "object" },
      name: "local_time",
    });
  });
});

describe("aiUIDocumentOf", () => {
  it("is a reply's UI part as the renderers read it", () => {
    assert.deepEqual(aiUIDocumentOf({ type: "ui", format: "openui", content: "root = Card()", isStreaming: true, version: "0.5" }), {
      format: "openui",
      content: "root = Card()",
      isStreaming: true,
      version: "0.5",
    });
  });
});

describe("AIUIAction", () => {
  const sent: AIUIAction = { format: "a2ui", label: "Update the plan", messageId: "reply-1", name: "update_plan", payload: { pace: "relaxed" } };

  it("goes to the agent as the JSON its backend reads, the label being the message's text", () => {
    assert.deepEqual(aiUIActionJSON(sent), { format: "a2ui", message_id: "reply-1", name: "update_plan", payload: { pace: "relaxed" }, v: 1 });
  });

  it("names what the agent's backend would refuse before it is sent", () => {
    assert.equal(aiUIActionProblem(sent), undefined);
    assert.match(aiUIActionProblem({ ...sent, messageId: "" }) ?? "", /reply/);
    assert.match(aiUIActionProblem({ ...sent, format: "" }) ?? "", /format/);
    assert.match(aiUIActionProblem({ ...sent, name: "" }) ?? "", /what happened/);
    assert.match(aiUIActionProblem({ ...sent, payload: { notes: "x".repeat(AI_UI_ACTION_MAX_BYTES) } }) ?? "", /at most 8192 bytes/);
    assert.match(aiUIActionProblem({ ...sent, payload: { count: 1n } }) ?? "", /only JSON/);
  });

  it("counts the bytes of the JSON, not its letters", () => {
    // Each "ж" takes two bytes: half as many letters as the limit is already over it.
    assert.match(aiUIActionProblem({ ...sent, payload: { notes: "ж".repeat(AI_UI_ACTION_MAX_BYTES / 2) } }) ?? "", /at most/);
  });
});

describe("the helpers of generated UI", () => {
  it("counts bytes as UTF-8 does, as the agent's backend counts an action", () => {
    for (const text of ["", "Ohrid", "Охрид", "日本", "a😀b", "\u{1F600}\u{1F600}"]) {
      assert.deepEqual([text, utf8ByteLength(text)], [text, Buffer.byteLength(text, "utf8")]);
    }
  });

  it("names an app's component as a format's types are named, and as the person's words", () => {
    assert.deepEqual(["place_card", "trip-map", "calendar check"].map(aiUITypeName), ["PlaceCard", "TripMap", "CalendarCheck"]);
    assert.deepEqual(["submit_form", "submitForm", "ask-about place"].map(aiUIWords), ["Submit form", "Submit form", "Ask about place"]);
    assert.deepEqual(["Ask about it", "Ask about it.", " Really? "].map(aiUISentence), ["Ask about it.", "Ask about it.", "Really?"]);
  });

  it("reads a link's scheme, and nothing for text that isn't a link", () => {
    assert.equal(aiUILinkScheme(" HTTPS://example.com "), "https");
    assert.equal(aiUILinkScheme("mailto:hi@example.com"), "mailto");
    for (const text of ["not a link", "https:", "https:///path", "https://exa mple.com", "/relative/path"]) {
      assert.deepEqual([text, aiUILinkScheme(text)], [text, undefined]);
    }
  });
});

describe("the media a reply's UI loads", () => {
  it("tells public web links from others", () => {
    for (const url of [
      "https://example.com/a.jpg",
      "http://upload.wikimedia.org/a.jpg",
      "https://user@cdn.example.com:8443/a.mp4",
      "https://172.32.0.1/a.jpg",
      "http://8.8.8.8/a.jpg",
      "http://0x8.0x8.0x8.0x8/a.jpg",
      "https://[2001:db8::1]/a.jpg",
      "https://example.com./a.jpg",
    ]) {
      assert.deepEqual([url, isPublicWebURL(url)], [url, true]);
    }
    for (const url of [
      "http://localhost:8080/a.jpg",
      "http://127.0.0.1/a.jpg",
      "http://10.0.0.2/a.jpg",
      "http://172.16.4.1/a.jpg",
      "http://192.168.1.1/admin.png",
      "http://169.254.169.254/latest",
      "http://printer.local/a.jpg",
      "http://router.internal./a.jpg",
      "http://[::1]/a.jpg",
      "http://[fe80::1]/a.jpg",
      "http://user@192.168.1.1/a.jpg",
      "data:image/png;base64,AAAA",
      "file:///etc/hosts",
      "https:///nohost.jpg",
    ]) {
      assert.deepEqual([url, isPublicWebURL(url)], [url, false]);
    }
    assert.equal(aiUIMediaSource("  https://example.com/a.jpg "), "https://example.com/a.jpg");
    assert.equal(aiUIMediaSource(42), undefined);
  });

  // Regression: React Native read these hosts as written, so a number, a short or hex address or
  // a loopback IPv6 written in full reached the device, and the web, reading them with `URL`, let
  // `LOCALHOST.` through.
  it("refuses a host on this device or its network however the link writes it", () => {
    for (const url of [
      "http://2130706433/a.jpg",
      "http://127.1/a.jpg",
      "http://0x7f000001/a.jpg",
      "http://0/a.jpg",
      "http://[0:0:0:0:0:0:0:1]/a.jpg",
      "http://LOCALHOST./a.jpg",
      "http://0177.0.0.1/a.jpg",
      "http://192.168.257/a.jpg",
      "http://[::]/a.jpg",
      "http://[::ffff:127.0.0.1]/a.jpg",
      "http://[FC00::1]/a.jpg",
      "http://%6c%6fcalhost/a.jpg",
      "http://127.0.0.1\\@example.com/a.jpg",
      "http://1.2.3.4.5/a.jpg",
      "http://08/a.jpg",
      "http://[::1/a.jpg",
    ]) {
      assert.deepEqual([url, isPublicWebURL(url)], [url, false]);
    }
  });

  it("loads only what the app's choice says, and nothing for an empty answer", () => {
    assert.equal(aiUIMediaSource("http://192.168.1.1/a.jpg"), undefined);
    assert.equal(aiUIMediaSource("http://192.168.1.1/a.jpg", (url) => url), "http://192.168.1.1/a.jpg");
    assert.equal(aiUIMediaSource("https://example.com/a.jpg", () => "https://cdn.example.com/a.jpg"), "https://cdn.example.com/a.jpg");
    assert.equal(aiUIMediaSource("https://example.com/a.jpg", () => " "), undefined);
    assert.equal(aiUIPublicMediaURL("https://example.com/a.jpg"), "https://example.com/a.jpg");
  });
});

describe("parseAIUIComponentDefinition", () => {
  it("reads the portable JSON every platform shares, keeping the parameters' order", () => {
    const [placeCard, tripMap] = uiComponents.map(parseAIUIComponentDefinition);

    assert.deepEqual(
      placeCard?.parameters.map(({ isRequired, name }) => [name, isRequired]),
      [
        ["title", true],
        ["note", false],
      ],
    );
    assert.match(placeCard?.parameters[0]?.description ?? "", /Wikipedia/);
    assert.deepEqual(placeCard?.events, [{ description: "Tapping the card asks you about the place.", name: "ask_about", parameters: [] }]);
    assert.equal(tripMap?.parameters[0]?.type["type"], "array");
  });

  it("writes the JSON it reads", () => {
    for (const json of uiComponents) {
      const definition = parseAIUIComponentDefinition(json);
      assert.ok(definition);
      assert.deepEqual(parseAIUIComponentDefinition(aiUIComponentDefinitionJSON(definition)), definition);
    }
  });

  it("orders the fields an object leaves unordered by name, after those it orders", () => {
    const definition = parseAIUIComponentDefinition({
      name: "card",
      parameters: { properties: { a: { type: "string" }, b: { type: "string" }, c: { type: "string" } }, "x-order": ["c"] },
    });

    assert.deepEqual(
      definition?.parameters.map(({ name }) => name),
      ["c", "a", "b"],
    );
    assert.equal(definition?.description, "");
  });

  it("reads none without a name", () => {
    assert.deepEqual([parseAIUIComponentDefinition({ description: "x" }), parseAIUIComponentDefinition({ name: "" })], [undefined, undefined]);
  });
});

describe("decodeAIUIArguments", () => {
  const [placeCard = [], tripMap = [], calendarCheck = []] = uiComponents.map((json) => parseAIUIComponentDefinition(json)?.parameters ?? []);

  it("reads the snake_case the agent writes as camelCase", () => {
    assert.deepEqual([aiUICamelCase("place_name"), aiUICamelCase("_private_key_"), aiUICamelCase("title")], ["placeName", "_privateKey_", "title"]);
    assert.deepEqual(decodeAIUIArguments({ best_time: "sunset", note: "Best at sunset", title: "Kaneo" }, placeCard), {
      bestTime: "sunset",
      note: "Best at sunset",
      title: "Kaneo",
    });
  });

  it("waits while a required argument is missing or of another type, as while it streams in", () => {
    assert.equal(decodeAIUIArguments({ note: "Best at sunset" }, placeCard), undefined);
    assert.equal(decodeAIUIArguments({ title: 3 }, placeCard), undefined);
    assert.equal(decodeAIUIArguments({ places: [{ latitude: 41.1, name: "Kaneo" }] }, tripMap), undefined);
    assert.deepEqual(decodeAIUIArguments({ places: [{ latitude: 41.1, longitude: 20.79, name: "Kaneo" }] }, tripMap), {
      places: [{ latitude: 41.1, longitude: 20.79, name: "Kaneo" }],
    });
  });

  it("reads whole days as their start where the person is, and RFC 3339 moments", () => {
    const decoded = decodeAIUIArguments<{ end: Date; start: Date }>({ end: "2026-11-15T18:00:00Z", start: "2026-11-14" }, calendarCheck);

    assert.deepEqual(decoded?.start, new Date(2026, 10, 14));
    assert.equal(decoded?.end.toISOString(), "2026-11-15T18:00:00.000Z");
  });

  it("refuses dates the calendar does not have, and loose strings", () => {
    assert.deepEqual(["2026-02-30", "2026-2-3", "next Friday", "1700000000"].map(aiUIDate), [undefined, undefined, undefined, undefined]);
    assert.equal(decodeAIUIArguments({ end: "soon", start: "2026-11-14" }, calendarCheck), undefined);
  });

  it("checks enumerations, integers and nested objects", () => {
    const parameters = [
      requiredAIUIParameter("pace", AIUIParameterType.enumeration(["relaxed", "busy"])),
      requiredAIUIParameter("days", AIUIParameterType.integer),
      requiredAIUIParameter("stay", AIUIParameterType.object([requiredAIUIParameter("hotel_name", AIUIParameterType.string)])),
    ];

    assert.deepEqual(decodeAIUIArguments({ days: 2, pace: "relaxed", stay: { hotel_name: "Tino" } }, parameters), {
      days: 2,
      pace: "relaxed",
      stay: { hotelName: "Tino" },
    });
    assert.equal(decodeAIUIArguments({ days: 2, pace: "lazy", stay: { hotel_name: "Tino" } }, parameters), undefined);
    assert.equal(decodeAIUIArguments({ days: 2.5, pace: "busy", stay: { hotel_name: "Tino" } }, parameters), undefined);
  });
});

describe("AIUICascade", () => {
  it("spaces out parts that come in together, waiting at most 0.4 seconds", () => {
    const cascade = new AIUICascade();
    const delays = [0, 1, 2, 3, 4, 5].map(() => cascade.delay(10));

    assert.deepEqual(
      delays.map((delay) => Math.round(delay * 10) / 10),
      [0, 0.1, 0.2, 0.3, 0.4, 0.4],
    );
  });

  it("lets a part that comes in alone in at once", () => {
    const cascade = new AIUICascade();

    assert.deepEqual([cascade.delay(10), cascade.delay(11)], [0, 0]);
  });
});
