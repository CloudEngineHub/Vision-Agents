import { act, type ReactNode, StrictMode } from "react";
import { describe, expect, it } from "vitest";

import {
  A2UI_DEFAULT_CATALOG_ID,
  A2UI_LEGACY_CATALOG_ID,
  type A2UIError,
  type A2UIRendererOptions,
  createA2UIRenderer,
} from "../src/a2ui.js";
import { A2UIEngineContext } from "@stream-io/stream-agents/react/a2ui";
import { A2UIIcon } from "../src/a2ui/basicComponents.js";
import { type AIUIAction, AIUIHost, defineAIUIComponent, parseAIUIComponentDefinition } from "../src/index.js";
import {
  allByTestId,
  allByText,
  byLabelText,
  byRole,
  byText,
  conversation,
  descriptionOf,
  pageText,
  question,
  queryByRole,
  replyWithUI,
} from "./a2ui-conversation.js";
import { ohridLines, uiComponents } from "./a2ui-ohrid.js";
import { click, keyDown, render, typeInto, waitFor } from "./render.js";

const definitionOf = (name: string) => {
  const definition = parseAIUIComponentDefinition(uiComponents.find((component) => component.name === name));
  if (!definition) throw new Error(`no ${name}`);
  return definition;
};

const placeCard = defineAIUIComponent<{ note?: string; title: string }>(definitionOf("place_card"), ({ args, context }) => (
  <button
    data-testid="place-card"
    onClick={() => context.emit("ask_about", `Tell me more about ${args.title}`, { title: args.title })}
    type="button"
  >
    {args.title}
    {args.note ? ` (${args.note})` : ""}
  </button>
));

const tripMap = defineAIUIComponent<{ places: { name: string }[] }>(definitionOf("trip_map"), ({ args }) => (
  <p data-testid="trip-map">{args.places.map(({ name }) => name).join(", ")}</p>
));

const calendarCheck = defineAIUIComponent<{ end: Date; start: Date }>(definitionOf("calendar_check"), ({ args }) => (
  <p data-testid="calendar-check">
    {args.start.getDate()}–{args.end.getDate()}
  </p>
));

const setup = (options: A2UIRendererOptions = {}) => {
  const sent: AIUIAction[] = [];
  const errors: A2UIError[] = [];
  const opened: URL[] = [];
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

const replyWith = (lines: string[], { isStreaming = false, text = "A weekend in Ohrid." } = {}) =>
  replyWithUI("a2ui", lines.join("\n"), { isStreaming, text, version: "1.0" });

const show = (ui: AIUIHost, lines: string[], options: { isStreaming?: boolean; text?: string } = {}) =>
  render(conversation([question, replyWith(lines, options)], ui));

const line = (message: Record<string, unknown>) => JSON.stringify({ version: "1.0", ...message });

const surfaceWith = (components: Record<string, unknown>[], dataModel = {}) => [
  line({ createSurface: { dataModel, surfaceId: "s" } }),
  line({ updateComponents: { components, surfaceId: "s" } }),
];

describe("the A2UI versions and catalog it reads", () => {
  it("tells the agent's backend its fence, catalog and instructions, as StreamChatA2UI does", async () => {
    const { ui } = setup();
    const { renderers } = await ui.capabilities();
    expect(renderers).toEqual([
      { catalog_id: A2UI_DEFAULT_CATALOG_ID, fence: "ui:a2ui@1.0", format: "a2ui", instructions: expect.any(String) },
    ]);
    const { instructions } = renderers[0] as unknown as { instructions: string };
    expect(instructions).toContain("whose info string is `ui:a2ui@1.0`");
    expect(instructions).toContain(`## The catalog \`${A2UI_DEFAULT_CATALOG_ID}\``);
    expect(instructions).toContain('"PlaceCard"');
  });
});

describe("a reply written in A2UI", () => {
  it("shows the Ohrid plan with the basic catalog and the app's components", async () => {
    const { errors, ui } = setup();
    show(ui, ohridLines);

    // A renderer that dropped the app's components, or didn't load, fails here.
    await waitFor(() => expect(allByTestId("trip-map")[0]?.textContent).toContain("Church of St. John at Kaneo"));
    expect(allByTestId("calendar-check")[0]?.textContent).toBe("14–15");
    expect(allByTestId("place-card")[0]?.textContent).toBe("Plaošnik (1 hour)");
    expect(pageText()).toContain("Two easy days by the lake");
    // The UI shows in place of the reply's text.
    expect(pageText()).not.toContain("A weekend in Ohrid.");
    expect(errors).toEqual([]);
  });

  it("tells the agent what the person did, in their words", async () => {
    const { sent, ui } = setup();
    show(ui, ohridLines);

    click(await waitFor(() => byRole("button", "Update the plan")));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      format: "a2ui",
      label: "Update the plan",
      messageId: "a1",
      name: "update_plan",
      payload: {
        context: { interests: [], pace: ["relaxed"] },
        sourceComponentId: "update",
        surfaceId: "ohrid-weekend",
        userMessage: "Update the plan",
      },
    });

    click(allByTestId("place-card")[0] as HTMLElement);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toEqual({
      format: "a2ui",
      label: "Tell me more about Plaošnik",
      messageId: "a1",
      name: "ask_about",
      payload: { component: "place_card", title: "Plaošnik" },
    });
  });

  it("names an action by what its button says when the agent gave it no words", async () => {
    const { sent, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { action: { event: { name: "book" } }, child: "label", component: "Button", id: "root" },
            { component: "Text", id: "label", text: "Book the boat" },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    click(await waitFor(() => byRole("button", "Book the boat")));
    await waitFor(() => expect(sent[0]?.label).toBe("Book the boat"));
  });

  it("follows a reply as the agent writes it, a message at a time", async () => {
    const { ui } = setup();
    const { rerender } = show(ui, [...ohridLines.slice(0, 2), '{"version":"1.0","upd'], { isStreaming: true, text: "" });
    await waitFor(() => expect(pageText()).toContain("Two easy days by the lake"));
    expect(allByTestId("trip-map")).toEqual([]);

    rerender(conversation([question, replyWith(ohridLines.slice(0, 3), { isStreaming: true, text: "" })], ui));
    await waitFor(() => expect(allByTestId("trip-map")).toHaveLength(1));
  });

  it("starts the surfaces again when the agent rewrites what it had written", async () => {
    const { ui } = setup();
    const surface = line({ createSurface: { surfaceId: "s" } });
    const text = (words: string) =>
      line({ updateComponents: { components: [{ component: "Text", id: "root", text: words }], surfaceId: "s" } });
    const { rerender } = show(ui, [surface, text("First draft")]);
    await waitFor(() => expect(pageText()).toContain("First draft"));
    rerender(conversation([question, replyWith([surface, text("Second draft")])], ui));
    await waitFor(() => expect(pageText()).toContain("Second draft"));
    expect(pageText()).not.toContain("First draft");
  });

  it("shows the rest of a batch that one bad component spoils, and says what went wrong", async () => {
    const { errors, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { children: ["good", "bad"], component: "Column", id: "root" },
            { component: "Text", id: "good", text: "Still here" },
            { component: "Slider", id: "bad", value: "not a number" },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    await waitFor(() => expect(pageText()).toContain("Still here"));
    await waitFor(() => expect(errors).toEqual([expect.objectContaining({ code: "VALIDATION_FAILED", surfaceId: "s" })]));
  });

  it("shows the rest of the components a surface is made with when one of them is bad", async () => {
    const { errors, ui } = setup();
    show(ui, [
      line({
        createSurface: {
          components: [
            { children: ["good", "bad"], component: "Column", id: "root" },
            { component: "Text", id: "good", text: "Still here" },
            { component: "Slider", id: "bad", value: "not a number" },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    await waitFor(() => expect(pageText()).toContain("Still here"));
    await waitFor(() => expect(errors).toEqual([expect.objectContaining({ code: "VALIDATION_FAILED", surfaceId: "s" })]));
  });

  it("says a message is not JSON, and shows the rest", async () => {
    const { errors, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      "{not json}",
      line({
        updateComponents: { components: [{ component: "Text", id: "root", text: "After the bad one" }], surfaceId: "s" },
      }),
    ]);
    await waitFor(() => expect(pageText()).toContain("After the bad one"));
    await waitFor(() => expect(errors.map(({ message }) => message)).toContain("A message isn’t a JSON object"));
  });

  it("opens links the way the host allows, from the person's tap only", async () => {
    const { opened, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            {
              action: { functionCall: { "@call": "openUrl", args: { url: "https://en.wikipedia.org/wiki/Ohrid" } } },
              child: "label",
              component: "Button",
              id: "root",
            },
            { component: "Text", id: "label", text: "Read about Ohrid" },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const read = await waitFor(() => byRole("button", "Read about Ohrid"));
    expect(opened).toEqual([]);
    click(read);
    await waitFor(() => expect(opened).toEqual([new URL("https://en.wikipedia.org/wiki/Ohrid")]));
  });

  it("hands the app's own open a deep link from openUrl, which the app decides about", async () => {
    const { opened, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            {
              action: { functionCall: { "@call": "openUrl", args: { url: "myapp://orders/23" } } },
              child: "label",
              component: "Button",
              id: "root",
            },
            { component: "Text", id: "label", text: "Open the order" },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    click(await waitFor(() => byRole("button", "Open the order")));
    await waitFor(() => expect(opened).toEqual([new URL("myapp://orders/23")]));
  });

  it("opens the links of its Markdown the way the host allows, not wherever they point", async () => {
    const { opened, ui } = setup();
    show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [{ component: "Text", id: "root", text: "Read [about Ohrid](https://en.wikipedia.org/wiki/Ohrid) first." }],
          surfaceId: "s",
        },
      }),
    ]);
    const link = await waitFor(() => byRole("link", "about Ohrid"));
    let followed = true;
    act(() => {
      followed = link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    // The browser does not follow it: the host opened it.
    expect(followed).toBe(false);
    expect(opened).toEqual([new URL("https://en.wikipedia.org/wiki/Ohrid")]);
  });

  it("opens a Modal as a dialog from its trigger, and closes it from Escape and the backdrop", async () => {
    const { sent, ui } = setup();
    const { container } = show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { component: "Modal", content: "details", id: "root", trigger: "open" },
            { action: { event: { name: "opened_details" } }, child: "open_label", component: "Button", id: "open" },
            { component: "Text", id: "open_label", text: "Opening times" },
            { component: "Text", id: "details", text: "Open daily, 9 to 5." },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const trigger = await waitFor(() => byRole("button", "Opening times"));
    const dialog = container.querySelector("dialog.str-agents__a2ui-modal") as HTMLDialogElement;
    expect(dialog.open).toBe(false);
    expect(pageText()).not.toContain("Open daily, 9 to 5.");

    click(trigger);
    await waitFor(() => expect(dialog.open).toBe(true));
    await waitFor(() => expect(dialog.textContent).toContain("Open daily, 9 to 5."));
    expect(byRole("button", "Close", dialog)).toBeDefined();
    // The trigger's own action still runs.
    await waitFor(() => expect(sent[0]?.name).toBe("opened_details"));

    act(() => {
      dialog.dispatchEvent(new Event("cancel", { cancelable: true }));
    });
    await waitFor(() => expect(dialog.open).toBe(false));

    click(trigger);
    await waitFor(() => expect(dialog.open).toBe(true));
    click(dialog);
    await waitFor(() => expect(dialog.open).toBe(false));
  });

  it("opens a Modal whose trigger is not a button from the keyboard", async () => {
    const { ui } = setup();
    const { container } = show(ui, [
      line({ createSurface: { surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { component: "Modal", content: "details", id: "root", trigger: "label" },
            { component: "Text", id: "label", text: "See the opening times" },
            { component: "Text", id: "details", text: "Open daily, 9 to 5." },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const trigger = await waitFor(() => byRole("button", /See the opening times/));
    expect(trigger.getAttribute("tabindex")).toBe("0");
    keyDown(trigger, { key: "Enter" });
    const dialog = container.querySelector("dialog.str-agents__a2ui-modal") as HTMLDialogElement;
    await waitFor(() => expect(dialog.open).toBe(true));
  });

  it("shows the text of a finished reply whose A2UI made no surface, from history too", async () => {
    const { ui } = setup();
    // The renderer is not loaded yet, as on a page that opens on the conversation.
    show(ui, [line({ deleteSurface: { surfaceId: "x" } })], { text: "Just words" });
    await waitFor(() => expect(byText("Just words")).toBeDefined());
  });

  it("shows the text of a reply whose A2UI turns out to make no surface once written", async () => {
    const { ui } = setup();
    const unfinished = [line({ deleteSurface: { surfaceId: "x" } })];
    const { rerender } = show(ui, unfinished, { isStreaming: true, text: "" });
    await waitFor(() => expect(document.querySelector(".str-agents__a2ui--loading")).not.toBeNull());
    rerender(
      conversation([question, replyWith([...unfinished, line({ deleteSurface: { surfaceId: "y" } })], { text: "Just words" })], ui),
    );
    await waitFor(() => expect(byText("Just words")).toBeDefined());
  });
});

describe("the catalog id", () => {
  const surfaceNaming = (catalogId: string) => [
    line({ createSurface: { catalogId, surfaceId: "s" } }),
    line({ updateComponents: { components: [{ component: "PlaceCard", id: "root", title: "Plaošnik" }], surfaceId: "s" } }),
  ];

  // Converged on the id every platform's renderer and the agents router announce; the web's
  // former default is the legacy id now, which a renderer with the default id still shows.
  it("is the one every platform announces by default, with the web's former default as the legacy id", () => {
    expect(A2UI_DEFAULT_CATALOG_ID).toBe("getstream.io:app-catalog");
    expect(A2UI_LEGACY_CATALOG_ID).toBe("stream-app-catalog");
  });

  it("shows surfaces naming the default, or the default's former id from history", async () => {
    for (const catalogId of [A2UI_DEFAULT_CATALOG_ID, A2UI_LEGACY_CATALOG_ID]) {
      const { errors, ui } = setup();
      const { unmount } = show(ui, surfaceNaming(catalogId));
      await waitFor(() => expect(allByTestId("place-card")[0]?.textContent).toBe("Plaošnik"));
      expect(errors).toEqual([]);
      unmount();
    }
  });

  it("shows the former id only for a renderer with the default id", async () => {
    const { errors, ui } = setup({ catalogId: "my-app-catalog" });
    show(ui, surfaceNaming(A2UI_LEGACY_CATALOG_ID));
    await waitFor(() => expect(errors).not.toEqual([]));
    expect(allByTestId("place-card")).toEqual([]);
  });
});

describe("a reply written in A2UI, under StrictMode", () => {
  it("shows each surface once, follows the stream, and sends an action once", async () => {
    const { errors, sent, ui } = setup();
    const strict = (lines: string[], isStreaming: boolean) => (
      <StrictMode>{conversation([question, replyWith(lines, { isStreaming, text: "" })], ui)}</StrictMode>
    );
    const { container, rerender } = render(strict(ohridLines.slice(0, 2), true));
    await waitFor(() => expect(pageText()).toContain("Two easy days by the lake"));
    rerender(strict(ohridLines, false));

    const update = await waitFor(() => byRole("button", "Update the plan"));
    expect(container.querySelectorAll(".str-agents__a2ui__surface")).toHaveLength(1);
    expect(pageText().split("Two easy days by the lake")).toHaveLength(2);
    expect(allByTestId("trip-map")).toHaveLength(1);
    click(update);
    // A second action after it: an action sent twice would come before it, as actions go in order.
    click(byRole("button", "Where should we eat?"));
    await waitFor(() => expect(sent.map(({ name }) => name)).toContain("ask"));
    expect(sent.map(({ name }) => name)).toEqual(["update_plan", "ask"]);
    expect(errors).toEqual([]);
  });
});

describe("the basic catalog in Stream's look", () => {
  it("draws Buttons as Stream's, with their label as words", async () => {
    const { ui } = setup();
    show(
      ui,
      surfaceWith([
        { children: ["go", "later"], component: "Row", id: "root" },
        { action: { event: { name: "go" } }, child: "go_label", component: "Button", id: "go", variant: "primary" },
        { component: "Text", id: "go_label", text: "**Book** it" },
        { action: { event: { name: "later" } }, child: "later_label", component: "Button", id: "later", variant: "borderless" },
        { component: "Text", id: "later_label", text: "Later" },
      ]),
    );

    const book = await waitFor(() => byRole("button", "**Book** it"));
    expect([...book.classList]).toEqual(expect.arrayContaining(["str-agents__ui-button--primary", "str-agents__ui-button--solid"]));
    expect(book.querySelector("p, strong")).toBeNull();
    // Borderless reads as a link, in the accent colour, rather than as grey words; in a Row it
    // is no follow-up.
    const later = byRole("button", "Later");
    expect([...later.classList]).toEqual(expect.arrayContaining(["str-agents__ui-button--ghost", "str-agents__ui-button--primary"]));
    expect(later.classList.contains("str-agents__a2ui-button--follow-up")).toBe(false);
  });

  it("draws the borderless Buttons of a Column as follow-ups, parted by hairlines", async () => {
    const { ui } = setup();
    const followUp = (id: string, text: string) => [
      { action: { event: { name: "ask", userMessage: text } }, child: `${id}_label`, component: "Button", id, variant: "borderless" },
      { component: "Text", id: `${id}_label`, text },
    ];
    show(
      ui,
      surfaceWith([
        { children: ["go", "hotel", "eat"], component: "Column", id: "root" },
        { action: { event: { name: "go" } }, child: "go_label", component: "Button", id: "go", variant: "primary" },
        { component: "Text", id: "go_label", text: "Update the plan" },
        ...followUp("hotel", "Find a hotel"),
        ...followUp("eat", "Where should we eat?"),
      ]),
    );

    const hotel = await waitFor(() => byRole("button", "Find a hotel"));
    const eat = byRole("button", "Where should we eat?");
    expect(hotel.classList.contains("str-agents__a2ui-button--follow-up")).toBe(true);
    // The first follows the primary Button, not another follow-up, so no hairline.
    expect(hotel.classList.contains("str-agents__a2ui-button--follow-up-after")).toBe(false);
    expect([...eat.classList]).toEqual(
      expect.arrayContaining(["str-agents__a2ui-button--follow-up", "str-agents__a2ui-button--follow-up-after"]),
    );
  });

  it("draws Markdown and captions, in a Card", async () => {
    const { ui } = setup();
    const { container } = show(
      ui,
      surfaceWith([
        { child: "column", component: "Card", id: "root" },
        { children: ["title", "body", "note"], component: "Column", id: "column" },
        { component: "Text", id: "title", text: "### Saturday" },
        { component: "Text", id: "body", text: "Coffee by the **harbour**." },
        { component: "Text", id: "note", text: "Opens at 8", variant: "caption" },
      ]),
    );

    const title = await waitFor(() => byText("Saturday"));
    expect(title.tagName).toBe("H3");
    expect(title.closest(".str-agents__a2ui-card")).not.toBeNull();
    expect(byText("harbour").tagName).toBe("STRONG");
    expect(byText("Opens at 8").classList.contains("str-agents__a2ui-text--caption")).toBe(true);
    expect(container.querySelector("a2ui-card, a2ui-basic-text")).toBeNull();
  });

  it("keeps what the person types in the data model, and says what its checks found", async () => {
    const { sent, ui } = setup();
    show(
      ui,
      surfaceWith(
        [
          { children: ["name", "notes", "send"], component: "Column", id: "root" },
          {
            checks: [{ condition: { "@call": "required", args: { value: { "@path": "/name" } } }, message: "Say who is coming" }],
            component: "TextField",
            id: "name",
            label: "Who is coming",
            value: { "@path": "/name" },
          },
          { component: "TextField", id: "notes", label: "Anything else", value: { "@path": "/notes" }, variant: "longText" },
          {
            action: { event: { context: { name: { "@path": "/name" }, notes: { "@path": "/notes" } }, name: "book" } },
            child: "send_label",
            component: "Button",
            id: "send",
          },
          { component: "Text", id: "send_label", text: "Book" },
        ],
        { name: "", notes: "" },
      ),
    );

    const name = (await waitFor(() => byRole("textbox", "Who is coming"))) as HTMLInputElement;
    expect(name.getAttribute("aria-invalid")).toBe("true");
    expect(descriptionOf(name)).toBe("Say who is coming");
    typeInto(name, "Ana and Marko");
    await waitFor(() => expect(name.getAttribute("aria-invalid")).toBe("false"));
    expect(pageText()).not.toContain("Say who is coming");

    const notes = byRole("textbox", "Anything else") as HTMLTextAreaElement;
    expect(notes.tagName).toBe("TEXTAREA");
    typeInto(notes, "A room by the lake");
    click(byRole("button", "Book"));
    await waitFor(() => expect(sent[0]?.payload).toMatchObject({ context: { name: "Ana and Marko", notes: "A room by the lake" } }));
  });

  it("chooses one option or several, as chips or check marks, and filters them", async () => {
    const { sent, ui } = setup();
    show(
      ui,
      surfaceWith(
        [
          { children: ["pace", "interests", "send"], component: "Column", id: "root" },
          {
            component: "ChoicePicker",
            displayStyle: "chips",
            id: "pace",
            label: "Pace",
            options: [
              { label: "Relaxed", value: "relaxed" },
              { label: "Packed", value: "packed" },
            ],
            value: { "@path": "/pace" },
          },
          {
            component: "ChoicePicker",
            filterable: true,
            id: "interests",
            label: "More of",
            options: [
              { label: "History", value: "history" },
              { label: "Food", value: "food" },
              { label: "Nature", value: "nature" },
            ],
            value: { "@path": "/interests" },
            variant: "multipleSelection",
          },
          {
            action: {
              event: { context: { interests: { "@path": "/interests" }, pace: { "@path": "/pace" } }, name: "update_plan" },
            },
            child: "send_label",
            component: "Button",
            id: "send",
          },
          { component: "Text", id: "send_label", text: "Update the plan" },
        ],
        { interests: [], pace: ["relaxed"] },
      ),
    );

    const pace = await waitFor(() => byRole("group", "Pace"));
    const relaxed = byRole("button", "Relaxed", pace);
    const packed = byRole("button", "Packed", pace);
    expect(relaxed.getAttribute("aria-pressed")).toBe("true");
    click(packed);
    await waitFor(() => expect(packed.getAttribute("aria-pressed")).toBe("true"));
    expect(relaxed.getAttribute("aria-pressed")).toBe("false");

    const interests = byRole("group", "More of");
    click(byRole("checkbox", "History", interests));
    click(byRole("checkbox", "Food", interests));
    typeInto(byRole("searchbox", "Search", interests) as HTMLInputElement, "nat");
    expect(queryByRole("checkbox", "Food", interests)).toBeUndefined();
    expect((byRole("checkbox", "Nature", interests) as HTMLInputElement).checked).toBe(false);

    click(byRole("button", "Update the plan"));
    await waitFor(() => expect(sent[0]?.payload).toMatchObject({ context: { interests: ["history", "food"], pace: ["packed"] } }));
  });

  it("draws icons as the package's or the app's, in its icon font, or as nothing", async () => {
    const Cart = () => <svg data-testid="cart" />;
    const icons = (names: string[]) =>
      surfaceWith([
        { children: names, component: "Row", id: "root" },
        ...names.map((name) => ({ component: "Icon", id: name, name })),
      ]);
    const names = ["close", "shoppingCart", "payment"];

    const withFont = setup({ iconFont: "Material Symbols Outlined", icons: { shoppingCart: Cart } });
    const { unmount } = show(withFont.ui, icons(names));
    const close = await waitFor(() => byRole("img", "close"));
    expect(close.querySelector("svg.str-agents__icon--xmark")).not.toBeNull();
    expect(byRole("img", "shopping cart").querySelector('[data-testid="cart"]')).not.toBeNull();
    expect(byRole("img", "payment").textContent).toBe("payment");
    unmount();

    const { ui } = setup();
    show(ui, icons(names));
    await waitFor(() => byRole("img", "close"));
    expect(byRole("img", "payment").textContent).toBe("");
    expect(byRole("img", "shopping cart").textContent).toBe("");
  });

  // The basic catalog's names are an enum, which keeps these out of a surface today; the Icon
  // must not rely on it.
  it.each(["constructor", "toString", "valueOf", "__proto__"])(
    "draws an icon named %s, as every object's keys are, as one it doesn't know",
    (name) => {
      // Only the props the Icon reads: the rest A2UI hands it go unused.
      const Icon = A2UIIcon as unknown as (props: { props: { name: string } }) => ReactNode;
      const icon = (engine?: unknown) => (
        <A2UIEngineContext.Provider value={engine as never}>
          <Icon props={{ name }} />
        </A2UIEngineContext.Provider>
      );
      const { container } = render(
        <>
          {icon()}
          {icon({ iconFont: "Material Symbols Outlined", icons: {} })}
        </>,
      );

      const [plain, inFont] = [...container.querySelectorAll(".str-agents__a2ui-icon")];
      expect(plain?.getAttribute("role")).toBe("img");
      expect(plain?.textContent).toBe("");
      expect(plain?.querySelector("svg")).toBeNull();
      expect(inFont?.textContent).toBe(name.replace(/[A-Z]/g, (letter) => `_${letter.toLowerCase()}`));
    },
  );

  it("tells assistive technology what the agent says about its parts, as A2UI's own parts do", async () => {
    const { ui } = setup();
    show(
      ui,
      surfaceWith(
        [
          { accessibility: { label: "The plan for Saturday" }, child: "column", component: "Card", id: "root" },
          { children: ["status", "go", "name", "pace", "pin"], component: "Column", id: "column" },
          { accessibility: { live: "polite" }, component: "Text", id: "status", text: "Two places so far" },
          {
            accessibility: { description: "Asks Juno to plan the boat ride", label: { "@path": "/boat" } },
            action: { event: { name: "go" } },
            child: "go_label",
            component: "Button",
            id: "go",
          },
          { component: "Text", id: "go_label", text: "Go" },
          { accessibility: { label: "Your name" }, component: "TextField", id: "name", label: "Name", value: { "@path": "/name" } },
          {
            accessibility: { label: "How busy the days are" },
            component: "ChoicePicker",
            id: "pace",
            label: "Pace",
            options: [{ label: "Easy", value: "easy" }],
            value: { "@path": "/pace" },
          },
          { accessibility: { label: "The meeting point" }, component: "Icon", id: "pin", name: "locationOn" },
        ],
        { boat: "Book the boat to St. Naum", name: "", pace: [] },
      ),
    );

    const book = await waitFor(() => byRole("button", "Book the boat to St. Naum"));
    expect(book.getAttribute("aria-description")).toBe("Asks Juno to plan the boat ride");
    expect(byRole("group", "The plan for Saturday")).toBeDefined();
    expect(byText("Two places so far").closest("[aria-live]")?.getAttribute("aria-live")).toBe("polite");
    expect(byRole("textbox", "Your name")).toBeDefined();
    expect(byRole("radiogroup", "How busy the days are")).toBeDefined();
    expect(byRole("img", "The meeting point")).toBeDefined();
  });
});

describe("a reply's parts coming in", () => {
  const text = (id: string, words: string) => ({ component: "Text", id, text: words });
  const column = (children: string[]) => ({ children, component: "Column", id: "root" });

  it("shows a reply from history whole, its parts with it", async () => {
    const { ui } = setup();
    show(ui, surfaceWith([column(["a", "b"]), text("a", "First"), text("b", "Second")]));
    const second = await waitFor(() => byText("Second"));
    expect(second.closest("[data-entrance]")?.getAttribute("data-entrance")).toBe("shown");
    expect(byText("First").closest("[data-entrance]")?.getAttribute("data-entrance")).toBe("shown");
  });

  it("brings in a part the agent writes once the reply has come in", async () => {
    const { ui } = setup();
    const first = surfaceWith([column(["a"]), text("a", "First")]);
    const { rerender } = show(ui, first, { isStreaming: true, text: "" });
    const stage = (await waitFor(() => byText("First"))).closest(".str-agents__ui");
    await waitFor(() => expect(stage?.getAttribute("data-entrance")).toBe("shown"));
    const more = [
      ...first,
      line({ updateComponents: { components: [column(["a", "b"]), text("b", "Second")], surfaceId: "s" } }),
    ];
    // How the new part first shows, seen as soon as it is on the page.
    const seen: (string | null)[] = [];
    const observer = new MutationObserver(() => {
      const shown = allByText("Second")[0]?.closest("[data-entrance]");
      if (shown && !seen.length) seen.push(shown.getAttribute("data-entrance"));
    });
    observer.observe(document.body, { attributes: true, childList: true, characterData: true, subtree: true });
    rerender(conversation([question, replyWith(more, { isStreaming: true, text: "" })], ui));
    const second = (await waitFor(() => byText("Second"))).closest("[data-entrance]");
    observer.disconnect();
    expect(seen).toEqual(["hidden"]);
    await waitFor(() => expect(second?.getAttribute("data-entrance")).toBe("shown"));
  });
});

describe("as StreamChatA2UI and the Compose renderer do", () => {
  const button = (id: string, label: string, event: Record<string, unknown>) => [
    { action: { event }, child: `${id}_label`, component: "Button", id },
    { component: "Text", id: `${id}_label`, text: label },
  ];

  it("says what the tapped button says as the person's message, with the agent's words beside it", async () => {
    const { sent, ui } = setup();
    show(
      ui,
      surfaceWith([
        { children: ["cancel", "icon_only"], component: "Column", id: "root" },
        ...button("cancel", "Cancel", { name: "cancel_booking", userMessage: "Yes, I authorize the transfer" }),
        { action: { event: { name: "submit_form" } }, child: "star", component: "Button", id: "icon_only" },
        { component: "Icon", id: "star", name: "star" },
      ]),
    );
    click(await waitFor(() => byRole("button", "Cancel")));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.label).toBe("Cancel");
    expect(sent[0]?.payload).toMatchObject({ userMessage: "Yes, I authorize the transfer" });

    // A button with no words of its own says what its event is called.
    const buttons = document.querySelectorAll(".str-agents__a2ui .str-agents__a2ui-button");
    click(buttons[buttons.length - 1] as HTMLElement);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.label).toBe("Submit form");
  });

  it("keeps what the person types in an obscured field out of the action and the data model", async () => {
    const { sent, ui } = setup();
    show(ui, [
      line({ createSurface: { dataModel: { email: "ana@example.com", password: "" }, sendDataModel: true, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { children: ["email", "password", "go"], component: "Column", id: "root" },
            { component: "TextField", id: "email", label: "Email", value: { "@path": "/email" } },
            { component: "TextField", id: "password", label: "Password", value: { "@path": "/password" }, variant: "obscured" },
            ...button("go", "Sign in", {
              context: { email: { "@path": "/email" }, password: { "@path": "/password" } },
              name: "sign_in",
            }),
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const password = (await waitFor(() => byLabelText("Password"))) as HTMLInputElement;
    expect(password.type).toBe("password");
    typeInto(password, "hunter2");
    click(byRole("button", "Sign in"));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload).toMatchObject({ context: { email: "ana@example.com" }, dataModel: { email: "ana@example.com" } });
    expect(JSON.stringify(sent[0])).not.toContain("hunter2");
  });

  it("keeps what the person types in an obscured field out of the button's words it sends", async () => {
    const { sent, ui } = setup();
    show(ui, [
      line({ createSurface: { dataModel: { password: "" }, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { children: ["password", "go"], component: "Column", id: "root" },
            { component: "TextField", id: "password", label: "Password", value: { "@path": "/password" }, variant: "obscured" },
            { action: { event: { name: "sign_in" } }, child: "go_label", component: "Button", id: "go" },
            { component: "Text", id: "go_label", text: { "@path": "/password" } },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    typeInto((await waitFor(() => byLabelText("Password"))) as HTMLInputElement, "hunter2");
    click(await waitFor(() => byRole("button")));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(JSON.stringify(sent[0])).not.toContain("hunter2");
  });

  // Regression: a Text or a button's label bound to an obscured field's path showed the password.
  it("shows what the person types in an obscured field as bullets wherever the agent binds it", async () => {
    const { ui } = setup();
    show(ui, [
      line({ createSurface: { dataModel: { password: "" }, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { children: ["password", "said", "hint", "go"], component: "Column", id: "root" },
            { component: "TextField", id: "password", label: "Password", value: { "@path": "/password" }, variant: "obscured" },
            { component: "Text", id: "said", text: { "@path": "/password" } },
            { component: "Text", id: "hint", text: { "@call": "formatString", args: { value: "Signing in with ${/password}" } } },
            { action: { event: { name: "sign_in" } }, child: "go_label", component: "Button", id: "go" },
            { component: "Text", id: "go_label", text: { "@path": "/password" } },
          ],
          surfaceId: "s",
        },
      }),
    ]);
    const password = (await waitFor(() => byLabelText("Password"))) as HTMLInputElement;
    typeInto(password, "hunter2");
    await waitFor(() => expect(byRole("button").textContent).toBe("•••••••"));
    expect(password.value).toBe("hunter2");
    const card = document.querySelector(".str-agents__a2ui") as HTMLElement;
    expect(card.textContent).toContain("•".repeat("Signing in with hunter2".length));
    expect(card.textContent).not.toContain("hunter2");
  });

  it("keeps what the person types in an obscured field of a list's row out of the action", async () => {
    const { sent, ui } = setup();
    show(ui, [
      line({ createSurface: { dataModel: { accounts: [{ name: "Main", pin: "" }] }, sendDataModel: true, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [
            { children: ["accounts", "go"], component: "Column", id: "root" },
            { children: { componentId: "pin", path: "/accounts" }, component: "List", id: "accounts" },
            { component: "TextField", id: "pin", label: "PIN", value: { "@path": "pin" }, variant: "obscured" },
            ...button("go", "Save", { name: "save" }),
          ],
          surfaceId: "s",
        },
      }),
    ]);
    typeInto((await waitFor(() => byLabelText("PIN"))) as HTMLInputElement, "4821");
    click(byRole("button", "Save"));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload).toMatchObject({ dataModel: { accounts: [{ name: "Main" }] } });
    expect(JSON.stringify(sent[0])).not.toContain("4821");
  });

  it("sends the surface's data model with an action when the agent asked for it", async () => {
    const { sent, ui } = setup();
    show(ui, [
      line({ createSurface: { dataModel: { pace: "packed" }, sendDataModel: true, surfaceId: "s" } }),
      line({
        updateComponents: {
          components: [{ children: ["go"], component: "Column", id: "root" }, ...button("go", "Update", { name: "update_plan" })],
          surfaceId: "s",
        },
      }),
    ]);
    click(await waitFor(() => byRole("button", "Update")));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.payload).toMatchObject({ dataModel: { pace: "packed" } });
  });

  it("runs the app's read-only tools where the agent calls them, but not one that changes something", async () => {
    const booked: unknown[] = [];
    const errors: A2UIError[] = [];
    const ui = new AIUIHost({
      renderers: [createA2UIRenderer({ onError: (error) => errors.push(error) })],
      send: () => undefined,
      tools: [
        { name: "weather", readOnly: true, run: ({ city }) => `Sunny in ${String(city)}` },
        {
          name: "book_table",
          run: (args) => {
            booked.push(args);
            return "Booked";
          },
        },
      ],
    });
    show(
      ui,
      surfaceWith([
        { children: ["forecast", "booking"], component: "Column", id: "root" },
        { component: "Text", id: "forecast", text: { "@call": "weather", args: { city: "Ohrid" } } },
        { component: "Text", id: "booking", text: { "@call": "book_table", args: {} } },
      ]),
    );
    await waitFor(() => expect(byText("Sunny in Ohrid")).toBeDefined());
    expect(booked).toEqual([]);
  });

  it("loads only the media the renderer allows", async () => {
    const { ui } = setup();
    show(
      ui,
      surfaceWith([
        { children: ["photo", "router", "pixel"], component: "Column", id: "root" },
        { component: "Image", description: "Ohrid", id: "photo", url: "https://upload.wikimedia.org/ohrid.jpg" },
        { component: "Image", description: "Router", id: "router", url: "http://192.168.1.1/a.png" },
        { component: "Image", description: "Pixel", id: "pixel", url: "data:image/png;base64,AAAA" },
      ]),
    );
    const photo = await waitFor(() => byRole("img", "Ohrid"));
    expect(photo.getAttribute("src")).toBe("https://upload.wikimedia.org/ohrid.jpg");
    expect(queryByRole("img", "Router")).toBeUndefined();
    expect(queryByRole("img", "Pixel")).toBeUndefined();
  });

  it("draws a basic component the app's way, or leaves one out of the catalog and the instructions", async () => {
    const { errors, ui } = setup({ basicComponents: { Divider: () => <hr data-testid="app-divider" />, Video: null } });
    show(
      ui,
      surfaceWith([
        { children: ["line", "clip"], component: "Column", id: "root" },
        { component: "Divider", id: "line" },
        { component: "Video", id: "clip", url: "https://example.com/a.mp4" },
      ]),
    );
    await waitFor(() => expect(allByTestId("app-divider")).toHaveLength(1));
    expect(document.querySelector("video")).toBeNull();
    await waitFor(() => expect(errors.length).toBeGreaterThan(0));
    const { renderers } = await ui.capabilities();
    expect(String((renderers[0] as unknown as { instructions: string }).instructions)).not.toContain('"Video"');
  });

  it("leaves out an app's component that would replace a basic one, and says so", async () => {
    const errors: A2UIError[] = [];
    const definition = parseAIUIComponentDefinition({ description: "Mine", name: "card", parameters: {} });
    if (!definition) throw new Error("no card");
    const card = defineAIUIComponent(definition, () => <div data-testid="app-card" />);
    const ui = new AIUIHost({
      components: [card],
      renderers: [createA2UIRenderer({ onError: (error) => errors.push(error) })],
      send: () => undefined,
    });
    show(
      ui,
      surfaceWith([
        { child: "words", component: "Card", id: "root" },
        { component: "Text", id: "words", text: "Inside the basic Card" },
      ]),
    );
    await waitFor(() => expect(byText("Inside the basic Card")).toBeDefined());
    expect(allByTestId("app-card")).toEqual([]);
    await waitFor(() =>
      expect(errors).toContainEqual(expect.objectContaining({ code: "CATALOG_ERROR", message: expect.stringContaining("card") })),
    );
  });

  it("tells the agent the app's instructions first and lists its tools", async () => {
    const ui = new AIUIHost({
      renderers: [createA2UIRenderer({ instructions: "Plan trips as UI." })],
      send: () => undefined,
      tools: [
        {
          description: "Today’s weather.",
          inputSchema: { properties: { city: { type: "string" } }, type: "object" },
          name: "weather",
          readOnly: true,
          run: () => "Sunny",
        },
        { name: "book_table", run: () => "Booked" },
      ],
    });
    const { renderers } = await ui.capabilities();
    const instructions = String((renderers[0] as unknown as { instructions: string }).instructions);
    expect(instructions.startsWith("Plan trips as UI.")).toBe(true);
    expect(instructions).toContain("## The app's tools");
    // Converged on React Native's: each tool is a function of the catalog, with its arguments
    // there, rather than written out in the list.
    expect(instructions).toContain("- `weather` (read-only): Today’s weather.\n");
    expect(instructions).toContain(
      '"weather":{"description":"Today’s weather.","properties":{"@call":{"const":"weather"},"args":{"properties":{"city":{"type":"string"}}',
    );
    expect(instructions).toContain("- `book_table`");
  });
});
