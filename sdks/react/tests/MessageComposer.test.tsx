import { AgentSessionState } from "@stream-io/stream-agents/chat";
import { act } from "react";
import { describe, expect, it } from "vitest";

import {
  defaultAgentStrings,
  MessageComposer,
  MessageComposerState,
  thinkHarderChatOption,
  useMessageComposerState,
} from "../src/index.js";
import { question, reply } from "./fixtures.js";
import { buttonsNamed, byLabel, click, keyDown, queryByLabel, render, typeInto, waitFor } from "./render.js";

const asked = (state: AgentSessionState) =>
  state.state
    .getLatestValue()
    .messages.filter(({ role }) => role === "user")
    .map(({ text }) => text);

const setUp = (state = AgentSessionState.preview({ messages: [], reply: null }), composerState?: MessageComposerState) => {
  const { container } = render(<MessageComposer composerState={composerState} state={state} />);
  const input = container.querySelector("textarea");
  if (!input) {
    throw new Error("The composer has no text input");
  }
  return { container, input, state };
};

describe("MessageComposer", () => {
  it("sends the text trimmed, and empties itself", () => {
    const { container, input, state } = setUp();

    typeInto(input, "  Where is my order?\n ");
    click(byLabel(container, "Send"));

    expect(asked(state)).toEqual(["Where is my order?"]);
    expect(input.value).toBe("");
  });

  it("sends nothing while the text is empty or only spaces", () => {
    const { container, input, state } = setUp();

    expect(byLabel(container, "Send")).toHaveProperty("disabled", true);
    keyDown(input, { key: "Enter" });
    typeInto(input, "   \n  ");
    expect(byLabel(container, "Send")).toHaveProperty("disabled", true);
    keyDown(input, { key: "Enter" });

    expect(asked(state)).toEqual([]);
  });

  it("sends on Enter, and starts a new line on Shift+Enter or while an input method composes", () => {
    const { input, state } = setUp();

    typeInto(input, "Hello");
    keyDown(input, { key: "Enter", shiftKey: true });
    keyDown(input, { key: "Enter", isComposing: true });
    expect(asked(state)).toEqual([]);
    expect(input.value).toBe("Hello");

    keyDown(input, { key: "Enter" });
    expect(asked(state)).toEqual(["Hello"]);
  });

  it("stops the agent while it answers, and does not send meanwhile", () => {
    const state = AgentSessionState.preview({
      messages: [question("q1", "Plan my trip"), reply("r1", "First, Ohrid")],
      status: { kind: "streaming" },
      reply: null,
    });
    const { container, input } = setUp(state);

    typeInto(input, "And then?");
    keyDown(input, { key: "Enter" });
    expect(asked(state)).toEqual(["Plan my trip"]);
    expect(queryByLabel(container, "Send")).toBeUndefined();

    click(byLabel(container, "Stop"));

    expect(state.state.getLatestValue().status.kind).toBe("idle");
    expect(byLabel(container, "Send")).toHaveProperty("disabled", false);
    expect(input.value).toBe("And then?");
  });

  it("keeps the way to ask picked across questions, closes its menu on picking, and its chip takes it back", () => {
    const composer = new MessageComposerState({ chatOptions: [thinkHarderChatOption(defaultAgentStrings)] });
    const { container, input, state } = setUp(undefined, composer);

    click(byLabel(container, "Add attachments"));
    const option = [...container.querySelectorAll<HTMLElement>('[role="menuitemradio"]')].find(
      (item) => item.textContent?.includes("Think harder"),
    );
    click(option!);
    expect(container.querySelector('[role="menu"]')).toBeNull();
    expect(container.querySelector(".str-agents__chat-options__chip-title")?.textContent).toBe("Think harder");

    typeInto(input, "Compare the two fares");
    click(byLabel(container, "Send"));
    typeInto(input, "And the cheaper one?");
    click(byLabel(container, "Send"));

    expect(asked(state)).toEqual(["Compare the two fares", "And the cheaper one?"]);
    expect(container.querySelector(".str-agents__chat-options__chip-title")?.textContent).toBe("Think harder");

    click(byLabel(container, "Remove Think harder"));
    expect(composer.getSnapshot().selectedChatOption).toBeUndefined();
    expect(container.querySelector(".str-agents__chat-options__chip")).toBeNull();
  });

  it("settles when an app writes its chat options anew on each render of a parent that follows the composer", () => {
    const composer = new MessageComposerState();
    let renders = 0;
    const Parent = () => {
      renders += 1;
      const { text } = useMessageComposerState(composer);
      return (
        <>
          <output>{text.length}</output>
          <MessageComposer
            chatOptions={[thinkHarderChatOption(defaultAgentStrings)]}
            composerState={composer}
            state={AgentSessionState.preview({ messages: [], reply: null })}
          />
        </>
      );
    };
    const { container } = render(<Parent />);
    const input = container.querySelector("textarea")!;

    typeInto(input, "Hi");
    expect(container.querySelector("output")?.textContent).toBe("2");
    const settled = renders;
    typeInto(input, "Hi!");
    expect(renders - settled).toBeLessThanOrEqual(2);

    click(byLabel(container, "Add attachments"));
    const options = [...container.querySelectorAll('[role="menuitemradio"]')].map((item) => item.textContent);
    expect(options).toHaveLength(1);
    expect(options[0]).toContain("Think harder");
  });

  it("shows the photos picked, each with a button that removes it", () => {
    const composer = new MessageComposerState();
    const { container } = setUp(undefined, composer);

    click(byLabel(container, "Add attachments")); // no menu without chat options: the file picker
    expect(container.querySelector('[role="menu"]')).toBeNull();
    const picker = container.querySelector<HTMLInputElement>('input[type="file"]');
    expect(picker?.accept).toBe("image/*");

    const photo = new File(["x"], "boarding.png", { type: "image/png" });
    const pass = new File(["y"], "pass.png", { type: "image/png" });
    act(() => composer.addFiles([photo, pass]));

    const items = container.querySelectorAll(".str-agents__attachment-preview__item");
    expect(items).toHaveLength(2);
    expect(items[0]?.querySelector("img")?.alt).toBe("boarding.png");
    expect(byLabel(container, "Send")).toHaveProperty("disabled", false);

    click(byLabel(container, "Remove boarding.png"));

    expect(composer.getSnapshot().attachments.map(({ file }) => file.name)).toEqual(["pass.png"]);
    expect([...container.querySelectorAll(".str-agents__attachment-preview__item img")].map((image) => image.getAttribute("alt"))).toEqual([
      "pass.png",
    ]);
  });
  it("keeps the draft of each composer its own", () => {
    const { container } = render(
      <>
        <MessageComposer state={AgentSessionState.preview({ messages: [], reply: null })} />
        <MessageComposer state={AgentSessionState.preview({ messages: [], reply: null })} />
      </>,
    );
    const [first, second] = [...container.querySelectorAll("textarea")];

    typeInto(first!, "first");
    expect([first!.value, second!.value]).toEqual(["first", ""]);
  });

  it("keeps its own class next to one it is given, and shows the placeholder it is given", () => {
    const { container } = render(
      <MessageComposer className="floating" placeholder="Ask about your trip" state={AgentSessionState.preview({ messages: [], reply: null })} />,
    );

    expect(container.querySelector("form")?.className).toBe("str-agents__message-composer__form floating");
    expect(container.querySelector("textarea")?.placeholder).toBe("Ask about your trip");
  });

  it("takes nothing while disabled, but still stops an answer under way", () => {
    const state = AgentSessionState.preview({ messages: [question("q1", "Plan my trip")], status: { kind: "streaming" }, reply: null });
    const { container, rerender } = render(<MessageComposer disabled state={AgentSessionState.preview({ messages: [], reply: null })} />);
    const input = container.querySelector("textarea")!;

    expect(input.disabled).toBe(true);
    expect(byLabel(container, "Add attachments")).toHaveProperty("disabled", true);
    expect(container.querySelector<HTMLInputElement>('input[type="file"]')?.disabled).toBe(true);
    expect(byLabel(container, "Send")).toHaveProperty("disabled", true);

    rerender(<MessageComposer disabled state={state} />);
    expect(byLabel(container, "Stop")).toHaveProperty("disabled", false);
    click(byLabel(container, "Stop"));
    expect(state.state.getLatestValue().status.kind).toBe("idle");
  });

  it("closes its menu on Escape, on a press outside, and on its button, which a press there does not count as outside", () => {
    const { container } = render(
      <MessageComposer chatOptions={[thinkHarderChatOption(defaultAgentStrings)]} state={AgentSessionState.preview({ messages: [], reply: null })} />,
    );
    const button = byLabel(container, "Add attachments");
    const menu = () => container.querySelector('[role="menu"]');
    const press = (target: Element) =>
      act(() => {
        target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      });

    click(button);
    expect(button.getAttribute("aria-expanded")).toBe("true");
    keyDown(document.body, { key: "Escape" });
    expect(menu()).toBeNull();

    click(button);
    press(document.body);
    expect(menu()).toBeNull();

    click(button);
    press(button);
    expect(menu()).not.toBeNull();
    click(button);
    expect(menu()).toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("false");
  });

  it("opens the file picker from the menu's Photos, closing the menu, and offers no photos where attachments are off", () => {
    const { container } = render(
      <MessageComposer chatOptions={[thinkHarderChatOption(defaultAgentStrings)]} state={AgentSessionState.preview({ messages: [], reply: null })} />,
    );
    const picked: string[] = [];
    container.querySelector('input[type="file"]')!.addEventListener("click", (event) => {
      event.preventDefault();
      picked.push("file picker");
    });
    click(byLabel(container, "Add attachments"));
    click(buttonsNamed(container, "Photos")[0]!);

    expect(picked).toEqual(["file picker"]);
    expect(container.querySelector('[role="menu"]')).toBeNull();

    const { container: noPhotos } = render(
      <MessageComposer
        chatOptions={[thinkHarderChatOption(defaultAgentStrings)]}
        enableAttachments={false}
        state={AgentSessionState.preview({ messages: [], reply: null })}
      />,
    );
    click(byLabel(noPhotos, "Add attachments"));
    expect(buttonsNamed(noPhotos, "Photos")).toEqual([]);
    expect(noPhotos.querySelector('input[type="file"]')).toBeNull();
    const { container: nothing } = render(<MessageComposer enableAttachments={false} state={AgentSessionState.preview({ messages: [], reply: null })} />);
    expect(queryByLabel(nothing, "Add attachments")).toBeUndefined();
  });

  it("takes a way to ask back when it is picked again", () => {
    const composer = new MessageComposerState({ chatOptions: [thinkHarderChatOption(defaultAgentStrings)] });
    const { container } = setUp(undefined, composer);
    const pick = () => {
      click(byLabel(container, "Add attachments"));
      click(container.querySelector('[role="menuitemradio"]')!);
    };

    pick();
    expect(composer.getSnapshot().selectedChatOption?.id).toBe("think-harder");
    click(byLabel(container, "Add attachments"));
    expect(container.querySelector('[role="menuitemradio"]')?.getAttribute("aria-checked")).toBe("true");
    click(container.querySelector('[role="menuitemradio"]')!);
    expect(composer.getSnapshot().selectedChatOption).toBeUndefined();
  });

  it("keeps the draft when its photo can't be read, and asks the text once more is written, leaving the photo out", async () => {
    const composer = new MessageComposerState();
    const { container, input, state } = setUp(undefined, composer);
    // A file that says it is a picture but holds none.
    act(() => composer.addFiles([new File(["not a picture"], "broken.png", { type: "image/png" })]));

    click(byLabel(container, "Send"));
    // Written while the photo is read: a draft cleared for nothing would lose it.
    typeInto(input, "Never mind");
    await waitFor(() => {
      click(byLabel(container, "Send"));
      expect(asked(state)).toEqual(["Never mind"]);
    });

    expect(state.state.getLatestValue().messages.at(-1)?.attachments ?? []).toEqual([]);
    expect(composer.getSnapshot()).toMatchObject({ text: "", attachments: [] });
  });
});
