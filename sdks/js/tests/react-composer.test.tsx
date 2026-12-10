import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { AgentSessionState } from "../src/agent-session-state.js";
import {
  type ChatOption,
  fitWithin,
  LONGEST_PHOTO_SIDE,
  MessageComposerState,
  thinkHarderChatOptionWith,
  toggledChatOption,
  useComposerSend,
  useDictationDraft,
  useMessageComposerState,
} from "../src/react.js";
import type { ImageSource } from "../src/responses.js";
import { afterDraft } from "../src/react/composer/dictation.js";
import { sameChatOptions } from "../src/react/composer/state.js";
import { hooked } from "./hooked.js";

/** A photo as a view holds it: a name in place of the platform's file. */
type Photo = { readonly id: string; readonly name: string };

const think: ChatOption = { id: "think-harder", title: "Think harder", reasoningEffort: "high" };
const quick: ChatOption = { id: "quick", title: "Quick", reasoningEffort: "low" };

const asked = (state: AgentSessionState) =>
  state.state
    .getLatestValue()
    .messages.filter(({ role }) => role === "user")
    .map(({ text }) => text);

const lastImages = (state: AgentSessionState) =>
  (state.state.getLatestValue().messages.at(-1)?.attachments ?? []).map(({ url }) => url);

/** A promise and the function that settles it, as photos being read are. */
const deferred = <T,>() => {
  let resolve: (value: T) => void = () => {};
  const promise = new Promise<T>((settle) => (resolve = settle));
  return { promise, resolve };
};

const tick = () => new Promise((resolve) => setImmediate(resolve));

describe("MessageComposerState", () => {
  it("starts empty, or with the text and options it is given", () => {
    assert.deepEqual(new MessageComposerState<Photo>().getSnapshot(), {
      text: "",
      attachments: [],
      chatOptions: [],
      selectedChatOption: undefined,
      pickerShown: false,
      editing: undefined,
    });
    const composer = new MessageComposerState<Photo>({ text: "Hi", chatOptions: [think], selectedChatOption: think });
    assert.equal(composer.getSnapshot().text, "Hi");
    assert.deepEqual(composer.getSnapshot().chatOptions, [think]);
    assert.equal(composer.getSnapshot().selectedChatOption, think);
  });

  it("gives each photo an id of its own, and takes one out by it", () => {
    const composer = new MessageComposerState<Photo>();
    composer.addAttachments([{ name: "pass.png" }, { name: "seat.png" }]);
    const [pass, seat] = composer.getSnapshot().attachments;
    assert.ok(pass && seat);
    assert.notEqual(pass.id, seat.id);
    assert.ok(Object.isFrozen(pass));

    composer.removeAttachment(pass.id);
    assert.deepEqual(
      composer.getSnapshot().attachments.map(({ name }) => name),
      ["seat.png"],
    );
  });

  it("tells its listeners of each change and of nothing that changes nothing, until they stop listening", () => {
    const composer = new MessageComposerState<Photo>();
    let calls = 0;
    const stop = composer.subscribe(() => calls++);
    const before = composer.getSnapshot();

    composer.setText("");
    composer.addAttachments([]);
    composer.setPickerShown(false);
    assert.equal(calls, 0);
    assert.equal(composer.getSnapshot(), before);

    composer.setText("Hi");
    assert.equal(calls, 1);
    assert.ok(Object.isFrozen(composer.getSnapshot()));
    stop();
    composer.setText("Hello");
    assert.equal(calls, 1);
  });

  it("closes its menu on picking a way to ask, and offers options anew only when more than their icons change", () => {
    const composer = new MessageComposerState<Photo>();
    composer.setChatOptions([think]);
    composer.setPickerShown(true);
    composer.selectChatOption(think);
    assert.equal(composer.getSnapshot().selectedChatOption, think);
    assert.equal(composer.getSnapshot().pickerShown, false);

    const offered = composer.getSnapshot().chatOptions;
    composer.setChatOptions([{ ...think, icon: "a new icon" }]);
    assert.equal(composer.getSnapshot().chatOptions, offered);
    composer.setChatOptions([think, quick]);
    assert.deepEqual(composer.getSnapshot().chatOptions, [think, quick]);
  });

  it("tells chat options apart by all but their icons", () => {
    assert.equal(sameChatOptions([think], [{ ...think, icon: "icon" }]), true);
    assert.equal(sameChatOptions([think], [{ ...think, reasoningEffort: "medium" }]), false);
    assert.equal(sameChatOptions([think], [think, quick]), false);
    assert.equal(sameChatOptions([], []), true);
  });

  it("takes a way to ask back when it is picked again", () => {
    assert.equal(toggledChatOption(undefined, think), think);
    assert.equal(toggledChatOption(quick, think), think);
    assert.equal(toggledChatOption(think, { ...think }), undefined);
  });

  it("edits a question in place, and empties itself when the edit is cancelled", () => {
    const composer = new MessageComposerState<Photo>();
    const saved: string[] = [];
    composer.startEditing("Plan Lisbon", (text) => saved.push(text));
    assert.equal(composer.getSnapshot().text, "Plan Lisbon");
    composer.getSnapshot().editing?.onSave("Plan Porto");
    assert.deepEqual(saved, ["Plan Porto"]);

    composer.cancelEditing();
    assert.equal(composer.getSnapshot().editing, undefined);
    assert.equal(composer.getSnapshot().text, "");
    // Not editing: the draft stays.
    composer.setText("Unrelated");
    composer.cancelEditing();
    assert.equal(composer.getSnapshot().text, "Unrelated");
  });

  it("empties itself once a question is sent, keeping the way to ask picked", () => {
    const composer = new MessageComposerState<Photo>({ selectedChatOption: think });
    composer.setText("Hi");
    composer.addAttachments([{ name: "pass.png" }]);
    composer.startEditing("Plan Lisbon", () => {});
    composer.clearAfterSending();
    assert.deepEqual(composer.getSnapshot(), {
      text: "",
      attachments: [],
      chatOptions: [],
      selectedChatOption: think,
      pickerShown: false,
      editing: undefined,
    });
  });

  // Ported from the web view's MessageComposer test.
  it("takes only what was sent out of the composer, keeping what was written and picked meanwhile", () => {
    const composer = new MessageComposerState<Photo>();
    composer.setText("The gate is B4");
    composer.addAttachments([{ name: "pass.png" }]);
    const sent = composer.getSnapshot();

    // Written and picked while the photo was read.
    composer.setText("The gate is B4 and the seat?");
    composer.addAttachments([{ name: "seat.png" }]);
    composer.clearSent(sent);

    assert.equal(composer.getSnapshot().text, "and the seat?");
    assert.deepEqual(
      composer.getSnapshot().attachments.map(({ name }) => name),
      ["seat.png"],
    );

    composer.setText("Unrelated");
    composer.clearSent({ text: "The gate is B4", attachments: [] });
    assert.equal(composer.getSnapshot().text, "Unrelated");
    composer.clearSent({ text: "Unrelated", attachments: composer.getSnapshot().attachments });
    assert.equal(composer.getSnapshot().text, "");
    assert.deepEqual(composer.getSnapshot().attachments, []);
  });

  it("is followed by useMessageComposerState as it changes", async () => {
    const composer = new MessageComposerState<Photo>();
    const view = hooked(useMessageComposerState<Photo>, composer);
    assert.equal(view.current.text, "");
    composer.setText("Hi");
    await view.settle((value) => value.text === "Hi");
    await view.unmount();
  });
});

describe("thinkHarderChatOptionWith", () => {
  it("makes a view's Think harder, with its icon, high unless told otherwise", () => {
    const thinkHarder = thinkHarderChatOptionWith("bulb");
    const strings = { thinkHarder: "Think harder", thinkHarderDescription: "Takes longer." };
    assert.deepEqual(thinkHarder(strings), {
      id: "think-harder",
      title: "Think harder",
      description: "Takes longer.",
      icon: "bulb",
      reasoningEffort: "high",
    });
    assert.equal(thinkHarder(strings, "medium").reasoningEffort, "medium");
  });
});

// Ported from the web view's photos test.
describe("fitWithin", () => {
  it("shrinks a photo so its longest side fits, keeping its shape", () => {
    assert.deepEqual(fitWithin(4032, 3024, LONGEST_PHOTO_SIDE), { width: 1280, height: 960 });
    assert.deepEqual(fitWithin(3024, 4032, LONGEST_PHOTO_SIDE), { width: 960, height: 1280 });
  });

  it("never enlarges a small one", () => {
    assert.deepEqual(fitWithin(640, 480, LONGEST_PHOTO_SIDE), { width: 640, height: 480 });
  });
});

describe("dictation into the draft", () => {
  it("puts what was heard after what was typed, a space between them", () => {
    assert.equal(afterDraft("", "hello"), "hello");
    assert.equal(afterDraft("  ", "hello"), "hello");
    assert.equal(afterDraft("Say", "hello"), "Say hello");
    assert.equal(afterDraft("Say ", "hello"), "Say hello");
    assert.equal(afterDraft("Say\n", "hello"), "Say\nhello");
  });

  it("replaces only what the last transcript wrote, keeping what was typed before dictation began", async () => {
    const composer = new MessageComposerState<Photo>();
    const view = hooked(useDictationDraft<Photo>, composer);
    composer.setText("Book");
    view.current.onStart();
    view.current.onTranscript("a table");
    view.current.onTranscript("a table for two");
    assert.equal(composer.getSnapshot().text, "Book a table for two");

    // Dictating again, after what the first dictation wrote.
    view.current.onStart();
    view.current.onTranscript("tonight");
    assert.equal(composer.getSnapshot().text, "Book a table for two tonight");
    await view.unmount();
  });
});

describe("useComposerSend", () => {
  type Props = {
    readonly state: AgentSessionState;
    readonly composer: MessageComposerState<Photo>;
    readonly toImages: (photos: readonly Photo[]) => Promise<ImageSource[]>;
    readonly disabled?: boolean;
  };
  const sending = (props: Props) =>
    hooked(
      ({ composer, disabled, state, toImages }: Props) => useComposerSend(state, composer, toImages, disabled),
      props,
    );
  const urls = (photos: readonly Photo[]) => Promise.resolve(photos.map(({ name }) => ({ url: `https://cdn.example/${name}` })));

  it("asks the text trimmed, with the picked way to ask's reasoning effort, and empties the composer", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const efforts: (string | undefined)[] = [];
    const createResponse = state.createResponse.bind(state);
    state.createResponse = (text, options) => {
      efforts.push(options?.reasoningEffort);
      createResponse(text, options);
    };
    const composer = new MessageComposerState<Photo>({ selectedChatOption: think });
    const view = sending({ state, composer, toImages: urls });
    composer.setText("  Where is my order?\n ");
    view.current();
    assert.deepEqual(asked(state), ["Where is my order?"]);
    assert.deepEqual(efforts, ["high"]);
    assert.equal(composer.getSnapshot().text, "");
    assert.equal(composer.getSnapshot().selectedChatOption, think);
    await view.unmount();
  });

  it("sends nothing while blank, disabled or while the agent answers", async () => {
    const idle = AgentSessionState.preview({ messages: [], reply: null });
    const composer = new MessageComposerState<Photo>();
    const view = sending({ state: idle, composer, toImages: urls });
    composer.setText("   ");
    view.current();
    assert.deepEqual(asked(idle), []);

    composer.setText("Hi");
    view.rerender({ state: idle, composer, toImages: urls, disabled: true });
    view.current();
    assert.deepEqual(asked(idle), []);

    const answering = AgentSessionState.preview({ messages: [], status: { kind: "streaming" }, reply: null });
    view.rerender({ state: answering, composer, toImages: urls });
    view.current();
    assert.deepEqual(asked(answering), []);
    assert.equal(composer.getSnapshot().text, "Hi");
    await view.unmount();
  });

  it("saves an edit instead of asking anew, and does not save a blank one", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const composer = new MessageComposerState<Photo>();
    const saved: string[] = [];
    const view = sending({ state, composer, toImages: urls });
    composer.startEditing("Plan Lisbon", (text) => saved.push(text));

    composer.setText("  ");
    view.current();
    assert.deepEqual(saved, []);

    composer.setText(" Plan Porto ");
    view.current();
    assert.deepEqual(saved, ["Plan Porto"]);
    assert.deepEqual(asked(state), []);
    assert.equal(composer.getSnapshot().editing, undefined);
    assert.equal(composer.getSnapshot().text, "");
    await view.unmount();
  });

  it("asks with the pictures made of the photos, starting no second send while they are read", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const composer = new MessageComposerState<Photo>();
    const read = deferred<ImageSource[]>();
    let reads = 0;
    const view = sending({
      state,
      composer,
      toImages: () => {
        reads++;
        return read.promise;
      },
    });
    composer.addAttachments([{ name: "ohrid.jpg" }]);
    view.current();
    view.current();
    assert.equal(reads, 1);

    read.resolve([{ url: "https://cdn.example/ohrid.jpg" }]);
    await tick();
    assert.deepEqual(asked(state), [""]);
    assert.deepEqual(lastImages(state), ["https://cdn.example/ohrid.jpg"]);
    assert.deepEqual(composer.getSnapshot().attachments, []);
    await view.unmount();
  });

  // Regression: React Native emptied the composer once its photos were read, losing what was
  // written and picked while they were.
  it("keeps the text typed and the photos picked while photos are read", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const composer = new MessageComposerState<Photo>();
    const read = deferred<ImageSource[]>();
    const view = sending({ state, composer, toImages: () => read.promise });
    composer.addAttachments([{ name: "ohrid.jpg" }]);
    composer.setText("Where is this?");
    view.current();

    composer.setText("Where is this? And when was it built?");
    composer.addAttachments([{ name: "bay.jpg" }]);
    read.resolve([{ url: "https://cdn.example/ohrid.jpg" }]);
    await tick();

    assert.deepEqual(asked(state), ["Where is this?"]);
    assert.equal(composer.getSnapshot().text, "And when was it built?");
    assert.deepEqual(
      composer.getSnapshot().attachments.map(({ name }) => name),
      ["bay.jpg"],
    );
    await view.unmount();
  });

  it("keeps the draft when no photo could be read and there is no text, and sends again once they are", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: null });
    const composer = new MessageComposerState<Photo>();
    const view = sending({ state, composer, toImages: () => Promise.resolve([]) });
    composer.addAttachments([{ name: "broken.png" }]);
    view.current();
    await tick();
    assert.deepEqual(asked(state), []);
    assert.equal(composer.getSnapshot().attachments.length, 1);

    composer.setText("Never mind");
    view.current();
    await tick();
    assert.deepEqual(asked(state), ["Never mind"]);
    assert.deepEqual(lastImages(state), []);
    await view.unmount();
  });
});
