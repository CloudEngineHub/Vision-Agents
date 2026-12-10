import React from "react";
import { Pressable, ScrollView, StyleSheet, Text, TextInput } from "react-native";

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react-native";

import { a2uiBasicCatalogDocument } from "@stream-io/stream-agents/react/a2ui";

import { ohridLines, uiComponents } from "./a2ui-ohrid";

import {
  A2UI_DEFAULT_CATALOG_ID,
  A2UI_WEB_CATALOG_ID,
  type A2UIError,
  type A2UIRendererOptions,
  createA2UIRenderer,
} from "../src/a2ui";
import { formatMoment, parseMoment } from "../src/a2ui/components/DateTimeInput";
import { A2UI_ICON_PATHS } from "../src/a2ui/components/iconPaths";
import {
  type AIUIAction,
  type AIUIClientTool,
  type AIUIClientToolDefinition,
  type AIUIDocument,
  AIUIHost,
  AIUIView,
  defineAIUIComponent,
  parseAIUIComponentDefinition,
} from "../src";
import { AgentThemeProvider } from "../src/theme";

const definitionOf = (name: string) => {
  const definition = parseAIUIComponentDefinition(
    uiComponents.find((component) => component.name === name),
  );
  if (!definition) throw new Error(`no ${name}`);
  return definition;
};

const placeCard = defineAIUIComponent<{ note?: string; title: string }>(
  definitionOf("place_card"),
  ({ args, context }) => (
    <Pressable
      onPress={() =>
        context.emit("ask_about", `Tell me more about ${args.title}`, { title: args.title })
      }
      testID="place-card"
    >
      <Text>
        {args.title}
        {args.note ? ` (${args.note})` : ""}
      </Text>
    </Pressable>
  ),
);

const tripMap = defineAIUIComponent<{ places: { name: string }[] }>(
  definitionOf("trip_map"),
  ({ args }) => <Text testID="trip-map">{args.places.map(({ name }) => name).join(", ")}</Text>,
);

const calendarCheck = defineAIUIComponent<{ end: Date; start: Date }>(
  definitionOf("calendar_check"),
  ({ args }) => (
    <Text testID="calendar-check">
      {args.start.getDate()}–{args.end.getDate()}
    </Text>
  ),
);

const setup = (options: A2UIRendererOptions = {}) => {
  const sent: AIUIAction[] = [];
  const errors: A2UIError[] = [];
  // The links the host was asked to open, as the app's `open` gets them.
  const opened: string[] = [];
  const ui = new AIUIHost({
    components: [placeCard, tripMap, calendarCheck],
    open: (url) => opened.push(url),
    renderers: [createA2UIRenderer({ ...options, onError: (error) => errors.push(error) })],
    send: (action) => {
      sent.push(action);
    },
  });
  return { errors, opened, sent, ui };
};

// A reply's A2UI part as the renderers read it, still being written while `status` is streaming.
const documentOf = (lines: string[], status = "complete"): AIUIDocument => ({
  content: lines.join("\n"),
  format: "a2ui",
  isStreaming: status === "streaming",
  version: "1.0",
});

// Renders one reply's UI, and lets what it tells the host after the render land.
const renderReply = async (ui: AIUIHost, lines: string[], status = "complete") => {
  const result = render(
    <AgentThemeProvider>
      <AIUIView document={documentOf(lines, status)} host={ui} messageId="a1" />
    </AgentThemeProvider>,
  );
  await act(() => Promise.resolve());
  return result;
};

const line = (message: Record<string, unknown>) => JSON.stringify({ version: "1.0", ...message });

const button = (id: string, label: string, action: Record<string, unknown>, extra = {}) => [
  { action, child: `${id}_label`, component: "Button", id, ...extra },
  { component: "Text", id: `${id}_label`, text: label },
];

const surfaceOf = (components: Record<string, unknown>[], dataModel?: Record<string, unknown>) => [
  line({ createSurface: { surfaceId: "s", ...(dataModel ? { dataModel } : {}) } }),
  line({ updateComponents: { components, surfaceId: "s" } }),
];

describe("the A2UI versions and catalog it reads", () => {
  it("tells the agent’s backend its fence, catalog and instructions", async () => {
    const { ui } = setup();
    const { renderers } = await ui.capabilities();
    expect(renderers).toEqual([
      {
        catalog_id: A2UI_DEFAULT_CATALOG_ID,
        fence: "ui:a2ui@1.0",
        format: "a2ui",
        instructions: expect.any(String),
      },
    ]);
    const { instructions } = renderers[0] as unknown as { instructions: string };
    expect(instructions).toContain("whose info string is `ui:a2ui@1.0`");
    expect(instructions).toContain(`## The catalog \`${A2UI_DEFAULT_CATALOG_ID}\``);
    expect(instructions).toContain('"PlaceCard"');
  });

  it("leaves what it removes out of what it shows and of what the agent is told", async () => {
    const { errors, ui } = setup({ removing: ["Divider", "formatCurrency"] });
    const { renderers } = await ui.capabilities();
    const { instructions } = renderers[0] as unknown as { instructions: string };
    expect(instructions).not.toContain('"Divider"');
    expect(instructions).not.toContain('"formatCurrency"');
    expect(instructions).toContain('"Card"');
    await renderReply(
      ui,
      surfaceOf([
        { children: ["line", "words"], component: "Column", id: "root" },
        { component: "Divider", id: "line" },
        { component: "Text", id: "words", text: "Still here" },
      ]),
    );
    await waitFor(() => expect(screen.getByText(/Still here/)).toBeTruthy());
    expect(screen.queryByTestId("a2ui-line")).toBeNull();
    expect(errors.map(({ code }) => code)).not.toContain("EXECUTION_ERROR");
  });
});

describe("a reply written in A2UI", () => {
  it("draws a surface that names the web SDK’s catalog id", async () => {
    const { errors, ui } = setup();
    await renderReply(ui, [
      line({ createSurface: { catalogId: A2UI_WEB_CATALOG_ID, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [{ component: "Text", id: "root", text: "From the web agent" }],
          surfaceId: "s",
        },
      }),
    ]);
    await waitFor(() => expect(screen.getByText(/From the web agent/)).toBeTruthy());
    expect(errors).toEqual([]);
  });
  it("shows the Ohrid plan with the basic catalog and the app’s components", async () => {
    const { errors, ui } = setup();
    await renderReply(ui, ohridLines);
    await waitFor(() =>
      expect(screen.getByTestId("trip-map")).toHaveTextContent(/Church of St\. John at Kaneo/),
    );
    expect(screen.getByTestId("calendar-check")).toHaveTextContent("14–15");
    expect(screen.getAllByTestId("place-card")[0]).toHaveTextContent("Plaošnik (1 hour)");
    expect(screen.getByText(/Two easy days by the lake/)).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Saturday" })).toBeTruthy();
    expect(errors).toEqual([]);
  });

  it("tells the agent what the person did, in the words of the button they tapped", async () => {
    const { sent, ui } = setup();
    await renderReply(ui, ohridLines);
    fireEvent.press(await screen.findByRole("radio", { name: "Packed" }));
    fireEvent.press(screen.getByRole("button", { name: "Update the plan" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      format: "a2ui",
      label: "Update the plan",
      messageId: "a1",
      name: "update_plan",
      payload: {
        context: { interests: [], pace: ["packed"] },
        sourceComponentId: "update",
        surfaceId: "ohrid-weekend",
        userMessage: "Update the plan",
      },
    });

    fireEvent.press(screen.getAllByTestId("place-card")[0]!);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toEqual({
      format: "a2ui",
      label: "Tell me more about Plaošnik",
      messageId: "a1",
      name: "ask_about",
      payload: { component: "place_card", title: "Plaošnik" },
    });
  });

  it("never sends the agent’s words for an action in place of what its button says", async () => {
    const { sent, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        button("root", "Book the boat", {
          event: { name: "book", userMessage: "Cancel my whole trip" },
        }),
      ),
    );
    fireEvent.press(await screen.findByRole("button", { name: "Book the boat" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.label).toBe("Book the boat");
    expect(sent[0]?.payload.userMessage).toBe("Cancel my whole trip");
  });

  it("names an action by what its button says when bound, else by its name in words", async () => {
    const { sent, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["bound", "nameless"], component: "Column", id: "root" },
          {
            action: { event: { name: "book" } },
            child: "bound_label",
            component: "Button",
            id: "bound",
          },
          { component: "Text", id: "bound_label", text: { "@path": "/cta" } },
          {
            action: { event: { name: "submit_form" } },
            child: "icon",
            component: "Button",
            id: "nameless",
          },
          { component: "Icon", id: "icon", name: "check" },
        ],
        { cta: "Book for two" },
      ),
    );
    fireEvent.press(await screen.findByRole("button", { name: "Book for two" }));
    await waitFor(() => expect(sent[0]?.label).toBe("Book for two"));
    fireEvent.press(screen.getAllByRole("button")[1]!);
    await waitFor(() => expect(sent[1]?.label).toBe("Submit form"));
  });

  it("follows a reply as the agent writes it, a message at a time", async () => {
    const { ui } = setup();
    const view = (lines: string[]) => (
      <AgentThemeProvider>
        <AIUIView document={documentOf(lines, "streaming")} host={ui} messageId="a1" />
      </AgentThemeProvider>
    );
    const { rerender } = render(view([...ohridLines.slice(0, 2), '{"version":"1.0","upd']));
    await waitFor(() => expect(screen.getByText(/Two easy days by the lake/)).toBeTruthy());
    expect(screen.queryByTestId("trip-map")).toBeNull();

    rerender(view(ohridLines.slice(0, 3)));
    await waitFor(() => expect(screen.getByTestId("trip-map")).toBeTruthy());
  });

  it("holds back a card until something in it shows, while the agent writes it", async () => {
    const { ui } = setup();
    const view = (lines: string[], status = "streaming") => (
      <AgentThemeProvider>
        <AIUIView document={documentOf(lines, status)} host={ui} messageId="a1" />
      </AgentThemeProvider>
    );
    const written = [
      { children: ["title", "card"], component: "Column", id: "root" },
      { component: "Text", id: "title", text: "Fit check" },
      { child: "list", component: "Card", id: "card" },
      { children: ["tag"], component: "Column", id: "list" },
    ];
    const { rerender } = render(view(surfaceOf(written)));
    await waitFor(() => expect(screen.getByTestId("a2ui-title")).toBeTruthy());
    expect(screen.queryByTestId("a2ui-card")).toBeNull();
    expect(screen.queryByTestId("a2ui-list")).toBeNull();

    rerender(
      view([
        ...surfaceOf(written),
        line({
          updateComponents: {
            components: [{ component: "Text", id: "tag", text: "Name tag" }],
            surfaceId: "s",
          },
        }),
      ]),
    );
    await waitFor(() => expect(screen.getByTestId("a2ui-card")).toBeTruthy());
    expect(screen.getByText("Name tag")).toBeTruthy();
  });

  it("shows a card that holds nothing yet once the agent has written the reply", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf([
        { child: "list", component: "Card", id: "root" },
        { children: ["tag"], component: "Column", id: "list" },
      ]),
    );
    expect(screen.getByTestId("a2ui-root")).toBeTruthy();
  });

  it("shows a placeholder while the first surface is being written", async () => {
    const { ui } = setup();
    await renderReply(ui, ['{"version":"1.0","createSur'], "streaming");
    expect(screen.getByTestId("a2ui-placeholder")).toBeTruthy();
  });

  it("starts the surfaces again when the agent rewrites what it had written", async () => {
    const { ui } = setup();
    const text = (words: string) => surfaceOf([{ component: "Text", id: "root", text: words }]);
    const view = (lines: string[]) => (
      <AgentThemeProvider>
        <AIUIView document={documentOf(lines)} host={ui} messageId="a1" />
      </AgentThemeProvider>
    );
    const { rerender } = render(view(text("First draft")));
    await waitFor(() => expect(screen.getByText(/First draft/)).toBeTruthy());
    rerender(view(text("Second draft")));
    await waitFor(() => expect(screen.getByText(/Second draft/)).toBeTruthy());
    expect(screen.queryByText(/First draft/)).toBeNull();
  });

  it("shows the rest of a batch that one bad component spoils, and says what went wrong", async () => {
    const { errors, ui } = setup();
    await renderReply(
      ui,
      surfaceOf([
        { children: ["good", "bad"], component: "Column", id: "root" },
        { component: "Text", id: "good", text: "Still here" },
        { component: "Slider", id: "bad", value: "not a number" },
      ]),
    );
    await waitFor(() => expect(screen.getByText(/Still here/)).toBeTruthy());
    await waitFor(() =>
      expect(errors).toEqual([
        expect.objectContaining({ code: "VALIDATION_FAILED", surfaceId: "s" }),
      ]),
    );
  });

  it("says a message is not JSON, and shows the rest", async () => {
    const { errors, ui } = setup();
    await renderReply(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      "{not json}",
      line({
        updateComponents: {
          components: [{ component: "Text", id: "root", text: "After the bad one" }],
          surfaceId: "s",
        },
      }),
    ]);
    await waitFor(() => expect(screen.getByText(/After the bad one/)).toBeTruthy());
    await waitFor(() =>
      expect(errors.map(({ message }) => message)).toContain("A message isn’t a JSON object"),
    );
  });

  it("shows the messages after one the agent broke, and reports the broken one", async () => {
    const { errors, ui } = setup();
    const text = (surfaceId: string, words: string) => [
      line({ createSurface: { surfaceId } }),
      line({
        updateComponents: {
          components: [{ component: "Text", id: "root", text: words }],
          surfaceId,
        },
      }),
    ];
    await renderReply(ui, [
      ...text("a", "Day 1"),
      line({ createSurface: { surfaceId: "b" } }).slice(0, -1),
      ...text("c", "Day 2"),
    ]);
    await waitFor(() => expect(screen.getByText("Day 2")).toBeTruthy());
    expect(screen.getByText("Day 1")).toBeTruthy();
    expect(errors).toEqual([
      expect.objectContaining({
        code: "VALIDATION_FAILED",
        message: "A message isn’t a JSON object",
      }),
    ]);
  });

  it("opens links the way the host allows, from the person’s tap only", async () => {
    const { opened, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        button("root", "Read about Ohrid", {
          functionCall: {
            "@call": "openUrl",
            args: { url: "https://en.wikipedia.org/wiki/Ohrid" },
          },
        }),
      ),
    );
    const read = await screen.findByRole("button", { name: "Read about Ohrid" });
    expect(opened).toEqual([]);
    fireEvent.press(read);
    await waitFor(() => expect(opened).toEqual(["https://en.wikipedia.org/wiki/Ohrid"]));
  });

  it("refuses a link whose scheme the specification doesn’t list, before the app’s own open", async () => {
    const { errors, opened, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        button("root", "Open the order", {
          functionCall: { "@call": "openUrl", args: { url: "myapp://orders/23" } },
        }),
      ),
    );
    fireEvent.press(await screen.findByRole("button", { name: "Open the order" }));
    await waitFor(() =>
      expect(errors).toEqual([expect.objectContaining({ message: expect.stringContaining("myapp") })]),
    );
    expect(opened).toEqual([]);
  });

  it("shows nothing for a finished reply whose A2UI made no surface, so its text shows", async () => {
    const { ui } = setup();
    await renderReply(ui, ['{"version":"1.0","deleteSurface":{"surfaceId":"none"}}']);
    expect(
      ui.content(documentOf(['{"version":"1.0","deleteSurface":{"surfaceId":"none"}}']), "a1"),
    ).toBeNull();
    expect(screen.toJSON()).toBeNull();
  });
});

describe("what the person types into an obscured field", () => {
  // A sign-in form: an email, a password, and a button that sends both, and the password inside
  // a sentence, as an agent may bind it.
  const signIn = ({ sendDataModel = false } = {}) => [
    line({
      createSurface: {
        dataModel: { account: { email: "", password: "" } },
        sendDataModel,
        surfaceId: "s",
      },
    }),
    line({
      updateComponents: {
        components: [
          { children: ["email", "password", "go"], component: "Column", id: "root" },
          {
            component: "TextField",
            id: "email",
            label: "Email",
            value: { "@path": "/account/email" },
          },
          {
            component: "TextField",
            id: "password",
            label: "Password",
            value: { "@path": "/account/password" },
            variant: "obscured",
          },
          ...button("go", "Sign in", {
            event: {
              context: {
                email: { "@path": "/account/email" },
                password: { "@path": "/account/password" },
                said: {
                  "@call": "formatString",
                  args: { value: "My password is ${/account/password}" },
                },
              },
              name: "sign_in",
              userMessage: {
                "@call": "formatString",
                args: { value: "Signing in with ${/account/password}" },
              },
            },
          }),
        ],
        surfaceId: "s",
      },
    }),
  ];

  const fillIn = async () => {
    fireEvent.changeText(await screen.findByLabelText("Email"), "ana@example.com");
    fireEvent.changeText(screen.getByLabelText("Password"), "hunter22");
    fireEvent.press(screen.getByRole("button", { name: "Sign in" }));
  };

  it("never reaches the agent in an action’s context or its message, bound or within text", async () => {
    const { sent, ui } = setup();
    await renderReply(ui, signIn());
    await fillIn();
    await waitFor(() => expect(sent).toHaveLength(1));
    // The key bound to the field goes; text written with the password goes without it.
    expect(sent[0]?.payload.context).toEqual({
      email: "ana@example.com",
      said: "My password is ",
    });
    expect(sent[0]?.payload.userMessage).toBe("Signing in with");
    expect(sent[0]?.payload).not.toHaveProperty("dataModel");
    expect(JSON.stringify(sent[0])).not.toContain("hunter22");
  });

  it("is left out of the data model a surface sends with its actions", async () => {
    const { sent, ui } = setup();
    await renderReply(ui, signIn({ sendDataModel: true }));
    await fillIn();
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.dataModel).toEqual({ account: { email: "ana@example.com" } });
    expect(JSON.stringify(sent[0])).not.toContain("hunter22");
  });

  it("stays the person’s whichever view the app draws the field with", async () => {
    const { sent, ui } = setup({
      components: {
        TextField: ({ props }) => (
          <TextInput
            accessibilityLabel={String(props.label)}
            onChangeText={(text) => (props.setValue as (value: string) => void)(text)}
            value={String(props.value ?? "")}
          />
        ),
      },
    });
    await renderReply(ui, signIn());
    await fillIn();
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(JSON.stringify(sent[0])).not.toContain("hunter22");
  });

  it("stays the person’s in an obscured field of a list’s row", async () => {
    const { sent, ui } = setup();
    await renderReply(ui, [
      line({
        createSurface: {
          dataModel: { accounts: [{ name: "Main", pin: "" }] },
          sendDataModel: true,
          surfaceId: "s",
        },
      }),
      line({
        updateComponents: {
          components: [
            { children: ["accounts", "go"], component: "Column", id: "root" },
            {
              children: { componentId: "pin", path: "/accounts" },
              component: "List",
              id: "accounts",
            },
            {
              component: "TextField",
              id: "pin",
              label: "PIN",
              value: { "@path": "pin" },
              variant: "obscured",
            },
            ...button("go", "Save", { event: { name: "save" } }),
          ],
          surfaceId: "s",
        },
      }),
    ]);
    fireEvent.changeText(await screen.findByLabelText("PIN"), "4821");
    fireEvent.press(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.dataModel).toEqual({ accounts: [{ name: "Main" }] });
    expect(JSON.stringify(sent[0])).not.toContain("4821");
  });

  it("leaves the context key a row’s button binds to the row’s obscured field", async () => {
    const { sent, ui } = setup();
    await renderReply(ui, [
      line({
        createSurface: {
          dataModel: {
            accounts: [
              { name: "Main", pin: "" },
              { name: "Savings", pin: "" },
            ],
          },
          surfaceId: "s",
        },
      }),
      line({
        updateComponents: {
          components: [
            {
              children: { componentId: "row", path: "/accounts" },
              component: "List",
              id: "root",
            },
            { children: ["pin", "go"], component: "Row", id: "row" },
            {
              component: "TextField",
              id: "pin",
              label: "PIN",
              value: { "@path": "pin" },
              variant: "obscured",
            },
            ...button("go", "Save", {
              event: {
                context: {
                  account: { "@path": "name" },
                  pin: { "@path": "pin" },
                  said: { "@call": "formatString", args: { value: "My PIN is ${pin}" } },
                },
                name: "save",
              },
            }),
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const [, savings] = await screen.findAllByLabelText("PIN");
    fireEvent.changeText(savings!, "4821");
    fireEvent.press(screen.getAllByRole("button", { name: "Save" })[1]!);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.context).toEqual({ account: "Savings", said: "My PIN is " });
    expect(JSON.stringify(sent[0])).not.toContain("4821");
  });

  // Regression: a Text or a button's label bound to an obscured field's path showed the password.
  it("shows as bullets wherever the agent binds it, while the field still holds it", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["password", "said", "hint", "go"], component: "Column", id: "root" },
          {
            component: "TextField",
            id: "password",
            label: "Password",
            value: { "@path": "/password" },
            variant: "obscured",
          },
          { component: "Text", id: "said", text: { "@path": "/password" } },
          {
            component: "Text",
            id: "hint",
            text: { "@call": "formatString", args: { value: "Signing in with ${/password}" } },
          },
          { action: { event: { name: "sign_in" } }, child: "go_label", component: "Button", id: "go" },
          { component: "Text", id: "go_label", text: { "@path": "/password" } },
        ],
        { password: "" },
      ),
    );
    fireEvent.changeText(await screen.findByLabelText("Password"), "hunter22");
    await waitFor(() =>
      expect(screen.getByRole("button")).toHaveTextContent("••••••••", { exact: true }),
    );
    expect(screen.getByLabelText("Password")).toHaveProp("value", "hunter22");
    expect(screen.getByText("•".repeat("Signing in with hunter22".length))).toBeTruthy();
    expect(screen.queryByText(/hunter22/)).toBeNull();
  });
});

describe("parseMoment and formatMoment", () => {
  it("read and write the days and times an agent writes", () => {
    expect(parseMoment("2026-11-14")).toEqual({ day: { date: 14, month: 10, year: 2026 } });
    expect(parseMoment("09:30")).toEqual({ hours: 9, minutes: 30 });
    expect(parseMoment("2026-11-14T09:30:00Z")).toEqual({
      day: { date: 14, month: 10, year: 2026 },
      hours: 9,
      minutes: 30,
    });
    const both = { enableDate: true, enableTime: true };
    expect(formatMoment(parseMoment("2026-01-02T03:04"), both)).toBe("2026-01-02T03:04");
    expect(formatMoment(parseMoment("2026-01-02"), { ...both, enableTime: false })).toBe(
      "2026-01-02",
    );
    expect(formatMoment(parseMoment("03:04"), { ...both, enableDate: false })).toBe("03:04");
  });
});

describe("the app’s tools in a reply’s UI", () => {
  const weather: AIUIClientToolDefinition = {
    description: "The weather in a city today.",
    inputSchema: {
      properties: { city: { description: "The city", type: "string" } },
      required: ["city"],
      type: "object",
    },
    name: "weather",
    readOnly: true,
  };
  // A tool as the app gives it, which keeps the arguments it ran with in `ran`, as a tool that
  // books or sends would act on them.
  const toolOf = (
    definition: AIUIClientToolDefinition,
    run: (args: Record<string, unknown>) => unknown,
  ) => {
    const ran: Record<string, unknown>[] = [];
    const tool: AIUIClientTool = {
      ...definition,
      run: (args) => {
        ran.push(args);
        return run(args);
      },
    };
    return { ran, tool };
  };

  const withTools = (tools: AIUIClientTool[]) => {
    const errors: { code: string; message: string }[] = [];
    const ui = new AIUIHost({
      renderers: [createA2UIRenderer({ onError: (error) => errors.push(error) })],
      send: () => undefined,
      tools,
    });
    return { errors, ui };
  };

  const forecast = surfaceOf(
    [
      { children: ["title", "sky"], component: "Column", id: "root" },
      { component: "Text", id: "title", text: "Ohrid today" },
      {
        component: "Text",
        id: "sky",
        text: { "@call": "weather", args: { city: { "@path": "/city" } } },
      },
    ],
    { city: "Ohrid" },
  );

  it("runs a tool the agent calls as a function, with its arguments worked out", async () => {
    const { tool } = toolOf(weather, ({ city }) => Promise.resolve(`Sunny in ${String(city)}`));
    const { errors, ui } = withTools([tool]);
    await renderReply(ui, forecast);
    await waitFor(() => expect(screen.getByText(/Sunny in Ohrid/)).toBeTruthy());
    expect(errors).toEqual([]);
  });

  it("tells the agent about the tools it can call, with what they take", async () => {
    const { ui } = withTools([toolOf(weather, () => "Sunny").tool]);
    const { renderers, tools } = await ui.capabilities();
    expect(tools).toEqual([
      {
        annotations: { readOnlyHint: true },
        description: "The weather in a city today.",
        inputSchema: weather.inputSchema,
        name: "weather",
      },
    ]);
    const { instructions } = renderers[0] as unknown as { instructions: string };
    expect(instructions).toContain('"weather"');
    expect(instructions).toContain("The weather in a city today.");
    expect(instructions).toContain('"city"');
    expect(instructions).toContain("## The app's tools");
    expect(instructions).toContain("- `weather` (read-only): The weather in a city today.");
    expect(instructions).toContain("Any other runs only from a Button");
  });

  it("shows the rest of the UI when a tool fails, and says so", async () => {
    const { errors, ui } = withTools([
      toolOf(weather, () => Promise.reject(new Error("No forecast"))).tool,
    ]);
    await renderReply(ui, forecast);
    await waitFor(() => expect(screen.getByText(/Ohrid today/)).toBeTruthy());
    await waitFor(() => expect(errors.length).toBeGreaterThan(0));
    expect(screen.queryByText(/Sunny/)).toBeNull();
  });

  it("tells the model the app’s own instructions first", async () => {
    const ui = new AIUIHost({
      renderers: [createA2UIRenderer({ instructions: "  Write every trip plan as UI. " })],
      send: () => undefined,
    });
    const { renderers } = await ui.capabilities();
    const { instructions } = renderers[0] as unknown as { instructions: string };
    expect(instructions.startsWith("Write every trip plan as UI.")).toBe(true);
  });

  it("runs a tool that changes something only when the person asks, never as the reply shows", async () => {
    const { ran, tool } = toolOf({ ...weather, readOnly: false }, () => "Sunny");
    const { errors, ui } = withTools([tool]);
    await renderReply(ui, forecast);
    await waitFor(() => expect(screen.getByText(/Ohrid today/)).toBeTruthy());
    await waitFor(() => expect(errors.length).toBeGreaterThan(0));
    expect(errors[0]?.message).toMatch(/changes something/);
    expect(ran).toEqual([]);
    expect(screen.queryByText(/Sunny/)).toBeNull();
  });

  it("gives a tool none of what the person typed into an obscured field", async () => {
    const { ran, tool } = toolOf(weather, (args) => `Sunny in ${String(args.city)}`);
    const { ui } = withTools([tool]);
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["secret", "sky"], component: "Column", id: "root" },
          {
            component: "TextField",
            id: "secret",
            label: "Password",
            value: { "@path": "/password" },
            variant: "obscured",
          },
          {
            component: "Text",
            id: "sky",
            text: { "@call": "weather", args: { city: { "@path": "/password" } } },
          },
        ],
        { password: "hunter22" },
      ),
    );
    await waitFor(() => expect(ran.length).toBeGreaterThan(0));
    expect(JSON.stringify(ran)).not.toContain("hunter22");
  });

  it("leaves out a tool that would take the name of one of the basic catalog’s functions", async () => {
    const { errors, ui } = withTools([toolOf({ name: "required" }, () => true).tool]);
    await renderReply(ui, surfaceOf([{ component: "Text", id: "root", text: "Here" }]));
    await waitFor(() => expect(screen.getByText(/Here/)).toBeTruthy());
    await waitFor(() =>
      expect(errors).toEqual([expect.objectContaining({ code: "CATALOG_ERROR" })]),
    );
  });
});

describe("the basic catalog’s icons", () => {
  const pathOf = (id: string) =>
    screen.getByTestId(`a2ui-${id}`).findAll((node) => typeof node.props.d === "string")[0]?.props
      .d as string | undefined;

  it("draws every icon name the catalog has", () => {
    const document = a2uiBasicCatalogDocument.components.Icon as unknown as Record<string, unknown>;
    const enumOf = (value: unknown): string[] | undefined => {
      if (Array.isArray(value)) {
        for (const item of value) {
          const found = enumOf(item);
          if (found) return found;
        }
        return undefined;
      }
      if (typeof value !== "object" || value === null) return undefined;
      const record = value as Record<string, unknown>;
      if (Array.isArray(record.enum)) return record.enum as string[];
      for (const item of Object.values(record)) {
        const found = enumOf(item);
        if (found) return found;
      }
      return undefined;
    };
    const catalogNames = enumOf(document) ?? [];
    expect(catalogNames.length).toBeGreaterThan(50);
    expect(catalogNames.filter((name) => !A2UI_ICON_PATHS[name])).toEqual([]);
  });

  // A name the catalog doesn't have fails validation before it is drawn, so only a path that
  // isn't one falls back to the neutral icon.
  it("draws a name’s Material icon, the agent’s own path, and a neutral one for a bad path", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf([
        { children: ["cart", "drawn", "bad"], component: "Row", id: "root" },
        { component: "Icon", id: "cart", name: "shoppingCart" },
        { component: "Icon", id: "drawn", name: { svgPath: "M0 0h24v24H0z" } },
        { component: "Icon", id: "bad", name: { svgPath: "<script>" } },
      ]),
    );
    await waitFor(() => expect(pathOf("cart")).toBe(A2UI_ICON_PATHS.shoppingCart));
    expect(pathOf("drawn")).toBe("M0 0h24v24H0z");
    expect(pathOf("bad")).toBe(A2UI_ICON_PATHS.help);
  });

  it("draws the app’s own icon for a name it gives one", async () => {
    const { ui } = setup({
      icons: { shoppingCart: ({ size }) => <Text testID="my-cart">{size}</Text> },
    });
    await renderReply(ui, surfaceOf([{ component: "Icon", id: "root", name: "shoppingCart" }]));
    await waitFor(() => expect(screen.getByTestId("my-cart")).toHaveTextContent("24"));
  });
});

describe("video and audio in a reply’s UI", () => {
  const media = surfaceOf([
    { children: ["clip", "note"], component: "Column", id: "root" },
    {
      component: "Video",
      id: "clip",
      posterUrl: "https://example.com/poster.jpg",
      url: "https://example.com/clip.mp4",
    },
    {
      component: "AudioPlayer",
      description: "A song by the lake",
      id: "note",
      url: "https://example.com/song.mp3",
    },
  ]);

  // This package has no player: each opens where the device plays it.
  it("links to them, to open the way the host allows", async () => {
    const { opened, ui } = setup();
    await renderReply(ui, media);
    const links = await screen.findAllByRole("link");
    expect(links).toHaveLength(2);
    expect(screen.getByText("A song by the lake")).toBeTruthy();
    fireEvent.press(links[1]!);
    fireEvent.press(links[0]!);
    expect(opened).toEqual(["https://example.com/song.mp3", "https://example.com/clip.mp4"]);
  });
});

describe("a reply’s UI shown in the views of another’s, as a list reuses them", () => {
  const view = (ui: AIUIHost, lines: string[], messageId: string) => (
    <AgentThemeProvider>
      <AIUIView document={documentOf(lines)} host={ui} messageId={messageId} />
    </AgentThemeProvider>
  );

  const media = surfaceOf([
    { children: ["clip", "note"], component: "Column", id: "root" },
    { component: "Video", id: "clip", url: "https://example.com/clip.mp4" },
    { component: "AudioPlayer", id: "note", url: "https://example.com/song.mp3" },
  ]);

  it("opens tabs on the first for another reply, in the same views", async () => {
    const { ui } = setup();
    const tabs = (first: string, second: string) =>
      surfaceOf([
        {
          component: "Tabs",
          id: "root",
          tabs: [
            { child: "one", title: "One" },
            { child: "two", title: "Two" },
          ],
        },
        { component: "Text", id: "one", text: first },
        { component: "Text", id: "two", text: second },
      ]);
    const { rerender } = render(view(ui, tabs("Lake", "Old town"), "a1"));
    const tabsView = await screen.findByTestId("a2ui-root");
    fireEvent.press(screen.getByRole("tab", { name: "Two" }));
    expect(screen.getByText("Old town")).toBeTruthy();

    rerender(view(ui, tabs("Bridge", "Market"), "a2"));
    expect(await screen.findByText("Bridge")).toBeTruthy();
    expect(screen.queryByText("Market")).toBeNull();
    expect(screen.getByTestId("a2ui-root")).toBe(tabsView);
  });

});

describe("the media a reply’s UI loads", () => {
  const image = (url: string) => surfaceOf([{ component: "Image", id: "root", url }]);
  const imagesShown = () =>
    screen.UNSAFE_root.findAll(
      (node) => typeof node.props.source === "object" && node.props.source?.uri !== undefined,
    );

  it("loads an image from a public link, never from the person’s network", async () => {
    const { ui } = setup();
    await renderReply(ui, image("http://192.168.1.1/admin.png"));
    expect(imagesShown()).toHaveLength(0);
    const shown = setup();
    await renderReply(shown.ui, image("https://example.com/a.jpg"));
    expect(imagesShown()[0]?.props.source).toEqual({ uri: "https://example.com/a.jpg" });
  });

  it("loads what the app’s mediaUrl decides", async () => {
    // The app allows its own network, which the default never loads from.
    const mediaUrl = (url: string) => (url.startsWith("http://192.168.") ? url : null);
    const { ui } = setup({ mediaUrl });
    await renderReply(ui, image("http://192.168.1.5/photo.jpg"));
    expect(imagesShown()[0]?.props.source).toEqual({ uri: "http://192.168.1.5/photo.jpg" });
  });

  it("links to no video or sound on the person’s network", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf([
        { children: ["clip", "note"], component: "Column", id: "root" },
        { component: "Video", id: "clip", url: "http://10.0.0.2/clip.mp4" },
        { component: "AudioPlayer", id: "note", url: "http://localhost/song.mp3" },
      ]),
    );
    expect(screen.queryAllByRole("link")).toHaveLength(0);
  });
});

describe("the basic catalog", () => {
  it("works out its functions, such as formatting text, numbers and dates", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["greeting", "price", "day"], component: "Column", id: "root" },
          {
            component: "Text",
            id: "greeting",
            text: { "@call": "formatString", args: { value: "Hello, ${/name}" } },
          },
          {
            component: "Text",
            id: "price",
            text: {
              "@call": "formatCurrency",
              args: { currency: "eur", value: { "@path": "/price" } },
            },
          },
          {
            component: "Text",
            id: "day",
            text: { "@call": "formatDate", args: { format: "EEEE d MMMM", value: "2026-11-14" } },
          },
        ],
        { name: "Ana", price: 42 },
      ),
    );
    await waitFor(() => expect(screen.getByText(/Hello, Ana/)).toBeTruthy());
    expect(screen.getByText(/€42\.00/)).toBeTruthy();
    expect(screen.getByText(/Saturday 14 November/)).toBeTruthy();
  });

  it("formats yen without decimals, and epoch timestamps and times of day", async () => {
    const { ui } = setup({ locale: "en-US" });
    const text = (id: string, call: string, args: Record<string, unknown>) => ({
      component: "Text",
      id,
      text: { "@call": call, args },
    });
    await renderReply(
      ui,
      surfaceOf([
        { children: ["yen", "seconds", "millis", "time"], component: "Column", id: "root" },
        text("yen", "formatCurrency", { currency: "JPY", value: 1500 }),
        text("seconds", "formatDate", { format: "yyyy-MM-dd", value: 1_763_078_400 }),
        text("millis", "formatDate", { format: "d MMMM", value: 1_763_078_400_000 }),
        text("time", "formatDate", { format: "h:mm a", value: "18:30" }),
      ]),
    );
    await waitFor(() => expect(screen.getByText("¥1,500")).toBeTruthy());
    expect(screen.getByText("2025-11-14")).toBeTruthy();
    expect(screen.getByText("14 November")).toBeTruthy();
    expect(screen.getByText("6:30 PM")).toBeTruthy();
  });

  it("keeps what the person types in the data model, and holds a button until its checks pass", async () => {
    const { sent, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["email", "send"], component: "Column", id: "root" },
          {
            checks: [
              {
                condition: { "@call": "email", args: { value: { "@path": "/email" } } },
                message: "An email, please",
              },
            ],
            component: "TextField",
            id: "email",
            label: "Email",
            value: { "@path": "/email" },
          },
          ...button(
            "send",
            "Send",
            { event: { context: { email: { "@path": "/email" } }, name: "subscribe" } },
            {
              checks: [
                {
                  condition: { "@call": "email", args: { value: { "@path": "/email" } } },
                  message: "An email, please",
                },
              ],
              variant: "primary",
            },
          ),
        ],
        { email: "" },
      ),
    );
    const send = await screen.findByRole("button", { name: "Send" });
    expect(send).toBeDisabled();
    fireEvent.changeText(screen.getByLabelText("Email"), "ana@example.com");
    await waitFor(() => expect(screen.getByRole("button", { name: "Send" })).toBeEnabled());
    fireEvent.press(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.context).toEqual({ email: "ana@example.com" });
  });

  it("chooses one option or several, as chips or check marks", async () => {
    const { sent, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["one", "many", "go"], component: "Column", id: "root" },
          {
            component: "ChoicePicker",
            displayStyle: "chips",
            id: "one",
            options: [
              { label: "Relaxed", value: "relaxed" },
              { label: "Packed", value: "packed" },
            ],
            value: { "@path": "/pace" },
            variant: "mutuallyExclusive",
          },
          {
            component: "ChoicePicker",
            id: "many",
            options: [
              { label: "Food", value: "food" },
              { label: "History", value: "history" },
            ],
            value: { "@path": "/more" },
            variant: "multipleSelection",
          },
          ...button("go", "Go", {
            event: {
              context: { more: { "@path": "/more" }, pace: { "@path": "/pace" } },
              name: "go",
            },
          }),
        ],
        { more: [], pace: ["relaxed"] },
      ),
    );
    fireEvent.press(await screen.findByRole("radio", { name: "Packed" }));
    fireEvent.press(screen.getByRole("checkbox", { name: "Food" }));
    fireEvent.press(screen.getByRole("checkbox", { name: "History" }));
    fireEvent.press(screen.getByRole("checkbox", { name: "Food" }));
    fireEvent.press(screen.getByRole("button", { name: "Go" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.context).toEqual({ more: ["history"], pace: ["packed"] });
  });

  it("switches its tabs", async () => {
    const { ui } = setup();
    await renderReply(ui, ohridLines);
    await waitFor(() => expect(screen.getByText(/coffee by the harbour/)).toBeTruthy());
    fireEvent.press(screen.getByRole("tab", { name: "Sunday" }));
    expect(screen.getByText(/the boat from the harbour to St\. Naum/)).toBeTruthy();
    expect(screen.queryByText(/coffee by the harbour/)).toBeNull();
  });

  it("parts the borderless buttons of a Column, its follow-ups, with hairlines", async () => {
    const { ui } = setup();
    await renderReply(ui, [
      ...ohridLines,
      line({
        updateComponents: {
          components: [
            { children: ["inline"], component: "Row", id: "tip" },
            ...button("inline", "A link", { event: { name: "ask" } }, { variant: "borderless" }),
          ],
          surfaceId: "ohrid-weekend",
        },
      }),
    ]);
    const hairlineOf = (id: string) =>
      StyleSheet.flatten(
        screen.getByTestId(`a2ui-${id}`).findAll((node) => node.props.style !== undefined)[1]?.props
          .style,
      )?.borderTopWidth;
    await waitFor(() => expect(screen.getByTestId("a2ui-hotel")).toBeTruthy());
    expect(hairlineOf("hotel")).toBeUndefined();
    expect(hairlineOf("eat")).toBe(StyleSheet.hairlineWidth);
    expect(hairlineOf("longer")).toBe(StyleSheet.hairlineWidth);
    expect(hairlineOf("inline")).toBeUndefined();
  });

  it("picks a date and a time in a sheet, within its bounds, and writes them as ISO 8601", async () => {
    const { sent, ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          { children: ["when", "book"], component: "Column", id: "root" },
          {
            component: "DateTimeInput",
            enableDate: true,
            enableTime: true,
            id: "when",
            label: "Departure",
            min: "2026-11-10",
            value: { "@path": "/when" },
          },
          ...button("book", "Book", {
            event: { context: { when: { "@path": "/when" } }, name: "book" },
          }),
        ],
        { when: "2026-11-12T08:00" },
      ),
    );
    fireEvent.press(await screen.findByRole("button", { name: /Nov 12, 2026/ }));
    expect(screen.getByText("November 2026")).toBeTruthy();
    expect(screen.getByRole("button", { name: "November 9, 2026" })).toBeDisabled();
    fireEvent.press(screen.getByRole("button", { name: "November 14, 2026" }));
    fireEvent.press(screen.getByRole("button", { name: "09" }));
    // The minutes come after the calendar, whose 30th says 30 too.
    fireEvent.press(screen.getAllByRole("button", { name: "30" }).at(-1)!);
    fireEvent.press(screen.getAllByRole("button", { name: "Close" })[0]!);
    fireEvent.press(screen.getByRole("button", { name: "Book" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload.context).toEqual({ when: "2026-11-14T09:30" });
  });

  it("opens the time lists on the time it holds", async () => {
    const { ui } = setup();
    await renderReply(
      ui,
      surfaceOf(
        [
          {
            component: "DateTimeInput",
            enableTime: true,
            id: "root",
            label: "Departure",
            value: { "@path": "/when" },
          },
        ],
        { when: "09:00" },
      ),
    );
    fireEvent.press(await screen.findByRole("button", { name: /09:00|9:00/ }));
    const [hours] = screen.UNSAFE_getAllByType(ScrollView);
    // Where the hours list is told to scroll, which is all a test renderer keeps of a scroll.
    const scrolled: unknown[] = [];
    hours!.instance.scrollTo = (to: unknown) => scrolled.push(to);
    const nine = screen.getByRole("button", { name: "09", selected: true });
    const layout = { nativeEvent: { layout: { height: 36, width: 100, x: 0, y: 342 } } };
    fireEvent(nine, "layout", layout);
    // The chosen hour lands in the middle of the 180 point tall list, and only the first time.
    expect(scrolled).toEqual([{ animated: false, y: 342 - (180 - 36) / 2 }]);
    fireEvent(nine, "layout", layout);
    expect(scrolled).toHaveLength(1);
  });

  it("takes its colors and the look of its parts from the theme", async () => {
    const { ui } = setup();
    render(
      <AgentThemeProvider style={{ a2ui: { card: { borderWidth: 3 }, colors: { accent: "#ff0000" } } }}>
        <AIUIView
          document={documentOf(
            surfaceOf([
              { child: "go", component: "Card", id: "root" },
              ...button("go", "Go", { event: { name: "go" } }, { variant: "primary" }),
            ]),
          )}
          host={ui}
          messageId="a1"
        />
      </AgentThemeProvider>,
    );
    await act(() => Promise.resolve());
    const go = await screen.findByRole("button", { name: "Go" });
    expect(StyleSheet.flatten(go.props.style)).toMatchObject({ backgroundColor: "#ff0000" });
    const card = screen
      .getByTestId("a2ui-root")
      .findAll((node) => StyleSheet.flatten(node.props.style)?.borderWidth === 3);
    expect(card.length).toBeGreaterThan(0);
  });

  it("takes the app’s own views for its components", async () => {
    const { ui } = setup({
      components: {
        Card: ({ props }) => <Text testID="my-card">{String(Boolean(props.child))}</Text>,
      },
    });
    await renderReply(
      ui,
      surfaceOf([
        { child: "inner", component: "Card", id: "root" },
        { component: "Text", id: "inner", text: "x" },
      ]),
    );
    await waitFor(() => expect(screen.getByTestId("my-card")).toHaveTextContent("true"));
  });

  it("leaves out an app’s component that would take one of the basic catalog’s names", async () => {
    const definition = parseAIUIComponentDefinition({
      description: "A card.",
      name: "card",
      parameters: {},
    });
    if (!definition) throw new Error("no definition");
    const errors: { code: string }[] = [];
    const ui = new AIUIHost({
      components: [defineAIUIComponent(definition, () => <Text testID="app-card">App</Text>)],
      renderers: [createA2UIRenderer({ onError: (error) => errors.push(error) })],
      send: () => undefined,
    });
    await renderReply(
      ui,
      surfaceOf([
        { child: "inner", component: "Card", id: "root" },
        { component: "Text", id: "inner", text: "Basic card" },
      ]),
    );
    await waitFor(() => expect(screen.getByText(/Basic card/)).toBeTruthy());
    expect(screen.queryByTestId("app-card")).toBeNull();
    await act(() => Promise.resolve());
    expect(errors).toEqual([expect.objectContaining({ code: "CATALOG_ERROR" })]);
  });
});
