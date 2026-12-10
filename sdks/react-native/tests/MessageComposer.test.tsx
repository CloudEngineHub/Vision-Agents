import { AgentSessionState } from "@stream-io/stream-agents/chat";
import { useMessageComposerState } from "@stream-io/stream-agents/react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react-native";
import { Image, Modal, Pressable, Text } from "react-native";

import { thinkHarderChatOption } from "../src/composer/ChatOptions";
import { MessageComposer, type MessageComposerProps } from "../src/composer/MessageComposer";
import { MessageComposerState } from "../src/composer/MessageComposerState";
import { SuggestionsView } from "../src/composer/SuggestionsView";
import { defaultAgentStrings } from "../src/strings";
import { question, reply } from "./fixtures";

const asked = (state: AgentSessionState) =>
  state.state
    .getLatestValue()
    .messages.filter(({ role }) => role === "user")
    .map(({ text }) => text);

const lastAttachmentUrls = (state: AgentSessionState) =>
  (state.state.getLatestValue().messages.at(-1)?.attachments ?? []).map(({ url }) => url);

const input = () => screen.getByPlaceholderText("Ask anything");

const setUp = (props: Partial<MessageComposerProps> = {}) => {
  const state = props.state ?? AgentSessionState.preview({ messages: [], reply: null });
  const composer = props.composerState ?? new MessageComposerState();
  const utils = render(<MessageComposer {...props} composerState={composer} state={state} />);
  return { ...utils, composer, state };
};

// The "+" opens the sheet once the keyboard has closed, which settles a moment later.
const openSheet = async () => {
  await act(async () => {
    fireEvent.press(screen.getByRole("button", { name: "Add attachments" }));
  });
};

// The sheet slides away before its modal goes.
const sheetClosed = () => waitFor(() => expect(screen.UNSAFE_getByType(Modal).props.visible).toBe(false));

describe("MessageComposer", () => {
  // Defect: text sent untrimmed, or the draft left in the box after it was asked.
  it("sends the text trimmed, and empties itself", () => {
    const { state } = setUp();

    fireEvent.changeText(input(), "  Where is my order?\n ");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    expect(asked(state)).toEqual(["Where is my order?"]);
    expect(input().props.value).toBe("");
  });

  // Defect: a send button for an empty or blank draft, which would ask nothing.
  it("offers no send button while the text is empty or only spaces", () => {
    setUp();

    expect(screen.queryByRole("button", { name: "Send" })).toBeNull();
    fireEvent.changeText(input(), "   \n  ");
    expect(screen.queryByRole("button", { name: "Send" })).toBeNull();
  });

  // Defect: a question sent while the agent answers, or a stop button that doesn't stop it.
  it("stops the agent while it answers, and sends nothing meanwhile", () => {
    const state = AgentSessionState.preview({
      messages: [question("q1", "Plan my trip"), reply("r1", "First, Ohrid")],
      status: { kind: "streaming" },
      reply: null,
    });
    setUp({ state });

    fireEvent.changeText(input(), "And then?");
    expect(screen.queryByRole("button", { name: "Send" })).toBeNull();

    fireEvent.press(screen.getByRole("button", { name: "Stop" }));

    expect(state.state.getLatestValue().status.kind).toBe("idle");
    expect(asked(state)).toEqual(["Plan my trip"]);
    expect(input().props.value).toBe("And then?");
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
  });

  // Defect: the way to ask dropped after one question, or a chip that can't take it back.
  it("keeps the way to ask picked across questions, closes the sheet on picking, and takes it back", async () => {
    const { composer, state } = setUp({ chatOptions: [thinkHarderChatOption(defaultAgentStrings)] });

    await openSheet();
    expect(screen.getByText("Takes longer, for a more thorough answer.")).toBeTruthy();
    expect(screen.getByRole("radio", { checked: false })).toBeTruthy();
    fireEvent.press(screen.getByRole("radio"));
    await sheetClosed();

    expect(composer.getSnapshot().pickerShown).toBe(false);
    expect(screen.queryByText("Takes longer, for a more thorough answer.")).toBeNull();
    expect(screen.getByTestId("ai-selected-chat-option")).toBeTruthy();

    fireEvent.changeText(input(), "Compare the two fares");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));
    fireEvent.changeText(input(), "And the cheaper one?");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    expect(asked(state)).toEqual(["Compare the two fares", "And the cheaper one?"]);
    expect(screen.getByTestId("ai-selected-chat-option")).toBeTruthy();

    fireEvent.press(screen.getByRole("button", { name: "Remove Think harder" }));
    expect(composer.getSnapshot().selectedChatOption).toBeUndefined();
    expect(screen.queryByTestId("ai-selected-chat-option")).toBeNull();
  });

  // Defect: picking the option already picked picks it again rather than taking it back.
  it("takes a way to ask back when it is picked again", async () => {
    const { composer } = setUp({ chatOptions: [{ id: "search", title: "Web search" }] });

    await openSheet();
    fireEvent.press(screen.getByRole("radio"));
    await sheetClosed();
    // Without a short title, the chip shows the title.
    expect(screen.getByRole("button", { name: "Remove Web search" })).toBeTruthy();

    await openSheet();
    expect(screen.getByRole("radio", { checked: true })).toBeTruthy();
    fireEvent.press(screen.getByRole("radio"));
    await sheetClosed();

    expect(composer.getSnapshot().selectedChatOption).toBeUndefined();
    expect(screen.queryByTestId("ai-selected-chat-option")).toBeNull();
  });

  // Defect: a "+" that opens an empty sheet when the app has no photo picker and no ways to ask.
  it("offers no sheet without a photo picker or a way to ask", () => {
    setUp();

    expect(screen.queryByRole("button", { name: "Add attachments" })).toBeNull();
  });

  // Defect: a photo sent by its local file URL, which the router can't reach, or one left in the
  // composer after it was asked.
  it("shows the photos picked, removes one, and asks with the rest inline", async () => {
    const { composer, state } = setUp();
    act(() =>
      composer.addAttachments([
        { base64: "AAAA", mimeType: "image/png", name: "boarding.png", uri: "file:///boarding.png" },
        { base64: "BBBB", name: "pass.jpg", uri: "file:///pass.jpg" },
      ]),
    );
    expect(screen.UNSAFE_getAllByType(Image)).toHaveLength(2);

    fireEvent.press(screen.getByRole("button", { name: "Remove pass.jpg" }));
    expect(composer.getSnapshot().attachments.map(({ name }) => name)).toEqual(["boarding.png"]);
    expect(screen.UNSAFE_getAllByType(Image)).toHaveLength(1);

    fireEvent.changeText(input(), "Which gate?");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    await waitFor(() => expect(asked(state)).toEqual(["Which gate?"]));
    expect(lastAttachmentUrls(state)).toEqual(["data:image/png;base64,AAAA"]);
    expect(composer.getSnapshot()).toMatchObject({ attachments: [], text: "" });
  });

  // Defect: a question of photos alone can't be sent, as the kit's text-only send button had it.
  it("asks with photos alone, without text", async () => {
    const { composer, state } = setUp();
    act(() => composer.addAttachments([{ base64: "AAAA", name: "receipt.jpg", uri: "file:///receipt.jpg" }]));

    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    await waitFor(() => expect(lastAttachmentUrls(state)).toEqual(["data:image/jpeg;base64,AAAA"]));
    expect(asked(state)).toEqual([""]);
  });

  // Defect: the `images` an app passes, such as to shrink or upload the photos, is ignored.
  it("asks with the pictures the app's `images` makes of the photos", async () => {
    const { composer, state } = setUp({
      images: (attachments) => Promise.resolve(attachments.map(({ name }) => ({ url: `https://cdn.example/${name}` }))),
    });
    act(() => composer.addAttachments([{ name: "ohrid.jpg", uri: "file:///ohrid.jpg" }]));

    fireEvent.changeText(input(), "Where is this?");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    await waitFor(() => expect(lastAttachmentUrls(state)).toEqual(["https://cdn.example/ohrid.jpg"]));
  });

  // Defect: a draft cleared for a photo that couldn't be read, losing what was written meanwhile.
  it("keeps the draft when its photo can't be read, and asks the text once more is written, leaving the photo out", async () => {
    const { composer, state } = setUp();
    // A photo read without its bytes, at a URL the router can't reach.
    act(() => composer.addAttachments([{ name: "broken.png", uri: "file:///broken.png" }]));

    fireEvent.press(screen.getByRole("button", { name: "Send" }));
    // Written while the photo is read: a draft cleared for nothing would lose it.
    fireEvent.changeText(input(), "Never mind");
    await waitFor(() => {
      // Pressed again until the photo has been read, as a person would.
      const send = screen.queryByRole("button", { name: "Send" });
      if (send) fireEvent.press(send);
      expect(asked(state)).toEqual(["Never mind"]);
    });

    expect(lastAttachmentUrls(state)).toEqual([]);
    expect(composer.getSnapshot()).toMatchObject({ attachments: [], text: "" });
  });

  // Defect: the composer emptied once its photos were read, losing what was written and picked
  // while they were.
  it("takes only what was sent out of the composer, keeping what was written and picked meanwhile", async () => {
    let read: (images: { url: string }[]) => void = () => {};
    const { composer, state } = setUp({ images: () => new Promise((resolve) => (read = resolve)) });
    act(() => composer.addAttachments([{ name: "ohrid.jpg", uri: "file:///ohrid.jpg" }]));
    fireEvent.changeText(input(), "Where is this?");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    fireEvent.changeText(input(), "Where is this? And when was it built?");
    act(() => composer.addAttachments([{ name: "bay.jpg", uri: "file:///bay.jpg" }]));
    await act(async () => read([{ url: "https://cdn.example/ohrid.jpg" }]));

    expect(asked(state)).toEqual(["Where is this?"]);
    expect(composer.getSnapshot().text).toBe("And when was it built?");
    expect(composer.getSnapshot().attachments.map(({ name }) => name)).toEqual(["bay.jpg"]);
  });

  // Defect: an edit asked as a new question, photos picked during an edit dropped without a word,
  // or a cancel that leaves the old text in the box.
  it("says the person is editing, saves the edit on send, and cancels it", () => {
    const { composer, state } = setUp({ chatOptions: [thinkHarderChatOption(defaultAgentStrings)] });
    const saved: string[] = [];
    expect(screen.queryByTestId("ai-editing-message")).toBeNull();

    act(() => composer.startEditing("Plan Lisbon", (text) => saved.push(text)));

    expect(screen.getByText("Editing")).toBeTruthy();
    expect(input().props.value).toBe("Plan Lisbon");
    expect(screen.getByRole("button", { name: "Add attachments" })).toBeDisabled();

    fireEvent.changeText(input(), " Plan Porto ");
    fireEvent.press(screen.getByRole("button", { name: "Send" }));

    expect(saved).toEqual(["Plan Porto"]);
    expect(asked(state)).toEqual([]);
    expect(composer.getSnapshot()).toMatchObject({ editing: undefined, text: "" });
    expect(screen.queryByTestId("ai-editing-message")).toBeNull();

    act(() => composer.startEditing("Plan Skopje", (text) => saved.push(text)));
    fireEvent.press(screen.getByRole("button", { name: "Cancel editing" }));

    expect(screen.queryByTestId("ai-editing-message")).toBeNull();
    expect(composer.getSnapshot()).toMatchObject({ editing: undefined, text: "" });
    expect(saved).toEqual(["Plan Porto"]);
  });

  // Defect: a disabled composer that still takes text or asks, or one that can't stop an answer.
  it("takes nothing while disabled, but still stops an answer under way", () => {
    const state = AgentSessionState.preview({ messages: [question("q1", "Plan my trip")], status: { kind: "streaming" }, reply: null });
    const { rerender } = render(<MessageComposer disabled state={AgentSessionState.preview({ messages: [], reply: null })} />);

    expect(input().props.editable).toBe(false);
    fireEvent.changeText(input(), "Hello");
    expect(screen.queryByRole("button", { name: "Send" })).toBeNull();

    rerender(<MessageComposer disabled state={state} />);
    fireEvent.press(screen.getByRole("button", { name: "Stop" }));
    expect(state.state.getLatestValue().status.kind).toBe("idle");
  });

  // Defect: composers sharing one draft, as a module-level store would have them.
  it("keeps the draft of each composer its own", () => {
    render(
      <>
        <MessageComposer state={AgentSessionState.preview({ messages: [], reply: null })} />
        <MessageComposer state={AgentSessionState.preview({ messages: [], reply: null })} />
      </>,
    );
    const [first, second] = screen.getAllByPlaceholderText("Ask anything");

    fireEvent.changeText(first!, "first");
    expect([first!.props.value, second!.props.value]).toEqual(["first", ""]);
  });

  // Defect: an app writing its chat options anew on each render loops, or offers each twice.
  it("settles when an app writes its chat options anew on each render of a parent that follows the composer", async () => {
    const composer = new MessageComposerState();
    let renders = 0;
    const Parent = () => {
      renders += 1;
      const { text } = useMessageComposerState(composer);
      return (
        <>
          <Text testID="length">{text.length}</Text>
          <MessageComposer
            chatOptions={[thinkHarderChatOption(defaultAgentStrings)]}
            composerState={composer}
            state={AgentSessionState.preview({ messages: [], reply: null })}
          />
        </>
      );
    };
    render(<Parent />);

    fireEvent.changeText(input(), "Hi");
    expect(screen.getByTestId("length").props.children).toBe(2);
    const settled = renders;
    fireEvent.changeText(input(), "Hi!");
    expect(renders - settled).toBeLessThanOrEqual(2);

    await openSheet();
    expect(screen.getAllByRole("radio")).toHaveLength(1);
  });

  // Defect: the header or the trailing view missing, or a trailing view whose presses don't reach it.
  it("shows the header above the composer and the trailing view after it, whose presses reach it", () => {
    const talks: string[] = [];
    setUp({
      composerFactory: {
        TrailingComposerView: () => (
          <Pressable accessibilityLabel="Talk" accessibilityRole="button" onPress={() => talks.push("talk")} />
        ),
      },
      header: <Text>Starters</Text>,
    });

    expect(screen.getByText("Starters")).toBeTruthy();
    fireEvent.press(screen.getByRole("button", { name: "Talk" }));
    expect(talks).toEqual(["talk"]);
  });

  // Defect: dictation and send shown together, or dictation shown when the app turned it off.
  it("shows the dictation slot while there's nothing to send, the send button after, and none with dictation off", () => {
    const Dictate = () => <Text>dictate</Text>;
    const { unmount } = setUp({ composerFactory: { ComposerInputTrailingView: Dictate } });
    expect(screen.getByText("dictate")).toBeTruthy();

    fireEvent.changeText(input(), "Hello");
    expect(screen.queryByText("dictate")).toBeNull();
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
    unmount();

    setUp({ composerFactory: { ComposerInputTrailingView: Dictate }, enableVoiceDictation: false });
    expect(screen.queryByText("dictate")).toBeNull();
    expect(input()).toBeTruthy();
  });
});

describe("SuggestionsView", () => {
  // Defect: another suggestion's text handed over, or an empty row taking room.
  it("hands the picked suggestion over, and shows nothing without any", () => {
    const tapped: string[] = [];
    const { rerender } = render(
      <SuggestionsView onSuggestionTap={(suggestion) => tapped.push(suggestion)} suggestions={["Plan a weekend in Lisbon", "Cook"]} />,
    );
    fireEvent.press(screen.getByRole("button", { name: "Plan a weekend in Lisbon" }));
    expect(tapped).toEqual(["Plan a weekend in Lisbon"]);

    rerender(<SuggestionsView onSuggestionTap={(suggestion) => tapped.push(suggestion)} suggestions={[]} />);
    expect(screen.queryByTestId("ai-suggestions")).toBeNull();
  });
});
