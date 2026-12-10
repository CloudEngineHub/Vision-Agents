import {
  AgentSessionState,
  type AIMessage,
  type MessageAttachment,
  type MessagePart,
  type MessageRating,
  previewMessage,
} from "@stream-io/stream-agents/chat";
import { AIThinkingClock, AIThinkingTurnContext } from "@stream-io/stream-agents/react";
import { act, fireEvent, render, screen } from "@testing-library/react-native";
import { type ReactNode, useState } from "react";
import { Linking, Share, Text } from "react-native";

import { MessageComposerState } from "../src/composer/MessageComposerState";
import { type AIIcon, defaultAIIcons } from "../src/icons";
import { AIBranchSwitcher } from "../src/message/AIBranchSwitcher";
import { AIMessageAttachmentView } from "../src/message/AIMessageAttachmentView";
import { AIReplyActionsView } from "../src/message/AIReplyActionsView";
import { AssistantMessageItem } from "../src/message/AssistantMessageItem";
import { SourcesRow } from "../src/message/SourcesRow";
import { UserMessageItem } from "../src/message/UserMessageItem";
import {
  type AgentSessionComponentFactory,
  type AIReplyActions,
  type AttachmentParams,
  ComponentFactoryProvider,
} from "../src/session/AgentSessionComponentFactory";
import { EditingComposerContext } from "../src/session/editing";
import { AgentThemeProvider, mergeAgentTheme } from "../src/theme";
import { approval, reply, toolCall } from "./fixtures";

// The clipboard module an app installs, as a stand-in that keeps what was put on it.
const mockCopied: string[] = [];
jest.mock(
  "@react-native-clipboard/clipboard",
  () => ({ __esModule: true, default: { setString: (text: string) => mockCopied.push(text) } }),
  { virtual: true },
);

// What the system was asked to open and share, in place of the platform's own.
const opened: string[] = [];
const shared: unknown[] = [];
const openURL = Linking.openURL;
const share = Share.share;
beforeEach(() => {
  mockCopied.length = 0;
  opened.length = 0;
  shared.length = 0;
  Linking.openURL = (url: string) => {
    opened.push(url);
    return Promise.resolve();
  };
  Share.share = (content) => {
    shared.push(content);
    return Promise.resolve({ action: Share.sharedAction, activityType: undefined });
  };
});
afterEach(() => {
  Linking.openURL = openURL;
  Share.share = share;
  jest.useRealTimers();
});

const attachment = (fields: Partial<MessageAttachment> & Pick<MessageAttachment, "kind">): MessageAttachment => ({
  url: undefined,
  name: undefined,
  size: undefined,
  mimeType: undefined,
  extraData: {},
  ...fields,
});

// Attachments whose keys clash when made from the address alone: two of the same address, and an
// address of "3" beside a fourth attachment with none, which is at index 3.
const CLASHING = [
  attachment({ kind: "image", name: "a.png", url: "https://cdn.example.com/a.png" }),
  attachment({ kind: "image", name: "again.png", url: "https://cdn.example.com/a.png" }),
  attachment({ kind: "file", name: "three.pdf", url: "3" }),
  attachment({ kind: "file", name: "none.pdf" }),
];

// An Attachment slot that shows the attachment's name, and the names it shows, in order.
const NamedAttachment = ({ attachment: file }: AttachmentParams) => <Text>{`file:${file.name}`}</Text>;
const shownAttachments = () => screen.getAllByText(/^file:/).map((node) => node.props.children as string);

// What React reports while `run` renders, as console.error gets it.
const reactErrorsWhile = (run: () => void) => {
  const errors: string[] = [];
  const { error } = console;
  console.error = (...args: unknown[]) => void errors.push(args.map(String).join(" "));
  try {
    run();
  } finally {
    console.error = error;
  }
  return errors;
};

const iconNamed =
  (name: string): AIIcon =>
  () => <Text>{`icon:${name}`}</Text>;

// The test IDs and texts of the tree, in the order they show.
const shownInOrder = (node: ReturnType<typeof screen.toJSON>): string[] => {
  if (node === null) return [];
  if (Array.isArray(node)) return node.flatMap(shownInOrder);
  const own = typeof node.props.testID === "string" ? [`#${node.props.testID}`] : [];
  const children = (node.children ?? []).flatMap((child) => (typeof child === "string" ? [child] : shownInOrder(child)));
  return [...own, ...children];
};

describe("AIMessageAttachmentView", () => {
  it("shows an image as a thumbnail named for it, which does not open", () => {
    render(<AIMessageAttachmentView attachment={attachment({ kind: "image", url: "https://x.io/cat.png" })} />);

    expect(screen.getByLabelText("cat.png")).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("names an image sent as a data URL by its kind, not by the data", () => {
    render(<AIMessageAttachmentView attachment={attachment({ kind: "image", url: "data:image/png;base64,iVBORw0KGgo=" })} />);

    expect(screen.getByLabelText("Image")).toBeTruthy();
  });

  it("shows an image without a URL as a file", () => {
    render(<AIMessageAttachmentView attachment={attachment({ kind: "image", name: "photo.png" })} />);

    expect(screen.getByText("photo.png")).toBeTruthy();
    expect(screen.getByText("PNG")).toBeTruthy();
  });

  it("shows a file with its name, type and size, and opens one at a web URL", () => {
    render(
      <AIMessageAttachmentView attachment={attachment({ kind: "file", name: "report.pdf", size: 2_453_000, url: "https://x.io/r" })} />,
    );

    expect(screen.getByText("report.pdf")).toBeTruthy();
    expect(screen.getByText("PDF · 2.34 MB")).toBeTruthy();
    fireEvent.press(screen.getByRole("link"));
    expect(opened).toEqual(["https://x.io/r"]);
  });

  it("doesn't open anything but a web URL", () => {
    render(
      <>
        <AIMessageAttachmentView attachment={attachment({ kind: "file", name: "x", url: "javascript:alert(1)" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "video", name: "clip.mp4", url: "JAVASCRIPT:alert(1)" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "file", name: "a.html", url: "data:text/html,<script>alert(1)</script>" })} />
      </>,
    );

    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText("clip.mp4")).toBeTruthy();
  });

  it("names one without a name by its URL, else by its kind", () => {
    render(
      <>
        <AIMessageAttachmentView attachment={attachment({ kind: "file", url: "https://cdn.example.com/a/report.csv#top" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "image" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "audio" })} />
      </>,
    );

    expect(screen.getByText("report.csv")).toBeTruthy();
    expect(screen.getByText("CSV")).toBeTruthy();
    expect(screen.getByText("Image")).toBeTruthy();
    expect(screen.getByText("File")).toBeTruthy();
  });

  it("leans to the side of who sent it", () => {
    render(<AIMessageAttachmentView attachment={attachment({ kind: "file", name: "a.txt" })} role="user" />);

    expect(screen.getByTestId("ai-message-attachment-user")).toBeTruthy();
  });
});

describe("icons", () => {
  it("draws with the theme's icons over the defaults", () => {
    render(
      <AgentThemeProvider style={{ icons: { Copy: iconNamed("Copy"), Share: iconNamed("Share") } }}>
        <AIReplyActionsView actions={undefined} isLatestReply message={reply("r1", "x")} text="x" />
      </AgentThemeProvider>,
    );

    expect(screen.getByText("icon:Copy")).toBeTruthy();
    expect(screen.getByText("icon:Share")).toBeTruthy();
  });

  it("keeps icons as they are when themes merge", () => {
    const Copy = iconNamed("Copy");
    const ShareIcon = iconNamed("Share");
    const theme = mergeAgentTheme({ icons: { Copy } });
    expect(theme.icons?.Copy).toBe(Copy);

    const merged = mergeAgentTheme({ icons: { Share: ShareIcon } }, theme);
    expect(merged.icons).toEqual({ Copy, Share: ShareIcon });
    expect(merged.colors).toEqual(theme.colors);
  });

  it.each([
    [attachment({ kind: "file", name: "report.pdf" }), "Pdf"],
    [attachment({ kind: "file", mimeType: "application/pdf", name: "report" }), "Pdf"],
    [attachment({ kind: "file", name: "song.mp3" }), "Audio"],
    [attachment({ kind: "file", mimeType: "video/mp4", name: "clip" }), "Video"],
    [attachment({ kind: "file", name: "backup.zip" }), "Archive"],
    [attachment({ kind: "file", mimeType: "application/vnd.rar", name: "x" }), "Archive"],
    [attachment({ kind: "image", name: "photo" }), "Image"],
    [attachment({ kind: "audio", name: "voice-note" }), "Audio"],
    [attachment({ kind: "video", name: "clip", url: "https://x.io/v" }), "Video"],
    [attachment({ kind: "file", name: "notes.txt" }), "File"],
  ])("gives %o the %s icon", (file, icon) => {
    const icons = Object.fromEntries(Object.keys(defaultAIIcons).map((name) => [name, iconNamed(name)]));
    render(
      <AgentThemeProvider style={{ icons }}>
        <AIMessageAttachmentView attachment={file} />
      </AgentThemeProvider>,
    );

    expect(screen.getByText(`icon:${icon}`)).toBeTruthy();
  });
});

describe("UserMessageItem", () => {
  const question = previewMessage({ id: "q1", role: "user", text: "What time is it?" });

  it("shows the text and the attachments", () => {
    render(<UserMessageItem attachments={[attachment({ kind: "file", name: "a.pdf" })]} message={question} text="Summarise this" />);

    expect(screen.getByText("Summarise this")).toBeTruthy();
    expect(screen.getByText("a.pdf")).toBeTruthy();
  });

  it("edits in the list's composer: the text goes there, and saving it asks the new version", () => {
    const composer = new MessageComposerState();
    const edits: string[] = [];
    render(
      <EditingComposerContext.Provider value={composer}>
        <UserMessageItem attachments={[]} message={question} onEdit={(text) => edits.push(text)} text="What time is it?" />
      </EditingComposerContext.Provider>,
    );

    fireEvent.press(screen.getByRole("button", { name: "Edit" }));
    const { editing, text } = composer.getSnapshot();
    expect(text).toBe("What time is it?");
    expect(edits).toEqual([]);

    editing?.onSave("What day is it?");
    expect(edits).toEqual(["What day is it?"]);
  });

  it("offers no edit without onEdit, or without a composer to edit in", () => {
    const composer = new MessageComposerState();
    const { rerender } = render(
      <EditingComposerContext.Provider value={composer}>
        <UserMessageItem attachments={[]} message={question} text="Hi" />
      </EditingComposerContext.Provider>,
    );
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();

    rerender(
      <EditingComposerContext.Provider value={undefined}>
        <UserMessageItem attachments={[]} message={question} onEdit={() => undefined} text="Hi" />
      </EditingComposerContext.Provider>,
    );
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.getByText("Hi")).toBeTruthy();
  });

  it("shows no bubble, and no edit, for a message of attachments alone", () => {
    render(
      <EditingComposerContext.Provider value={new MessageComposerState()}>
        <UserMessageItem
          attachments={[attachment({ kind: "file", name: "a.pdf" })]}
          message={question}
          onEdit={() => undefined}
          text=""
        />
      </EditingComposerContext.Provider>,
    );

    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.getByText("a.pdf")).toBeTruthy();
  });

  it("shows a switcher between the question's versions", () => {
    render(
      <UserMessageItem
        attachments={[]}
        branch={{ count: 2, index: 2, onNext: undefined, onPrevious: () => undefined }}
        message={question}
        text="What day is it?"
      />,
    );

    expect(screen.getByLabelText("Version 2 of 2")).toBeTruthy();
  });

  it("shows the person's attachments with the Attachment slot", () => {
    const Mine = ({ attachment: file, role }: AttachmentParams) => <Text>{`mine:${role}:${file.name}`}</Text>;
    render(
      <ComponentFactoryProvider componentFactory={{ Attachment: Mine }}>
        <UserMessageItem attachments={[attachment({ kind: "file", name: "a.pdf" })]} message={question} text="" />
      </ComponentFactoryProvider>,
    );

    expect(screen.getByText("mine:user:a.pdf")).toBeTruthy();
  });

  it("shows every attachment, two of the same address or one with none among them, without mixing them up", () => {
    const view = (attachments: MessageAttachment[]) => (
      <ComponentFactoryProvider componentFactory={{ Attachment: NamedAttachment }}>
        <UserMessageItem attachments={attachments} message={question} text="" />
      </ComponentFactoryProvider>
    );

    const errors = reactErrorsWhile(() => {
      const { rerender } = render(view(CLASHING));
      expect(shownAttachments()).toEqual(["file:a.png", "file:again.png", "file:three.pdf", "file:none.pdf"]);
      rerender(view(CLASHING.slice(1)));
    });

    expect(shownAttachments()).toEqual(["file:again.png", "file:three.pdf", "file:none.pdf"]);
    expect(errors.filter((error) => error.includes("same key"))).toEqual([]);
  });
});

describe("AssistantMessageItem", () => {
  const state = AgentSessionState.preview({ messages: [], reply: null });
  const replyWith = (parts: readonly MessagePart[], fields: Partial<AIMessage> = {}) =>
    previewMessage({ id: "r1", role: "assistant", text: "", parts, ...fields });
  const item = (message: AIMessage, fields: { generatedUI?: ReactNode; isGenerating?: boolean } = {}) => (
    <AssistantMessageItem
      attachments={message.attachments}
      generatedUI={fields.generatedUI}
      isGenerating={fields.isGenerating ?? message.isGenerating}
      message={message}
      parts={message.parts}
      state={state}
      text={message.text}
    />
  );
  const withFactory = (componentFactory: Partial<AgentSessionComponentFactory>, ui: ReactNode) => (
    <ComponentFactoryProvider componentFactory={componentFactory}>{ui}</ComponentFactoryProvider>
  );

  it("renders a reply's parts in their order", () => {
    render(
      item(
        replyWith([
          { type: "reasoning", id: "think-1", text: "They want the cheapest.", summary: undefined, isStreaming: false, durationMs: 4000 },
          { type: "tool", call: toolCall({ status: "running", title: "Searching flights" }) },
          { type: "text", text: "The cheapest is on Tuesday." },
          { type: "source", id: "s1", title: "Fares", url: "https://example.com/fares", citation: undefined },
          { type: "text", text: "Shall I book it?" },
        ]),
      ),
    );

    // A view that grouped parts by kind (all text first, say) or dropped one fails here.
    const markers = ["#ai-reasoning", "#ai-tool-call", "The cheapest is on Tuesday.", "#ai-sources", "Shall I book it?"];
    expect(shownInOrder(screen.toJSON()).filter((shown) => markers.includes(shown))).toEqual(markers);
  });

  it("drops the rows of the calls that are over once the reply has words, but keeps those under way and failures", () => {
    const calls: MessagePart[] = [
      { type: "tool", call: toolCall({ id: "c1", status: "completed", title: "Searched flights" }) },
      { type: "tool", call: toolCall({ id: "c2", status: "running", title: "Checking seats" }) },
      { type: "tool", call: toolCall({ id: "c3", status: "failed", title: "Checked hotels" }) },
    ];
    const rows = () => ["Searched flights", "Checking seats", "Checked hotels"].filter((title) => screen.queryByText(title));

    const { rerender } = render(item(replyWith(calls)));
    expect(rows()).toEqual(["Searched flights", "Checking seats", "Checked hotels"]);
    rerender(item(replyWith([...calls, { type: "text", text: "Tuesday is cheapest." }])));
    expect(rows()).toEqual(["Checking seats", "Checked hotels"]);
    // The reply's text without a text part.
    rerender(item(replyWith(calls, { text: "Tuesday is cheapest." })));
    expect(rows()).toEqual(["Checking seats", "Checked hotels"]);
  });

  it("puts the sources next to each other in one row", () => {
    render(
      item(
        replyWith([
          { type: "text", text: "Two fares." },
          { type: "source", id: "s1", title: "Fares", url: "https://example.com/fares", citation: undefined },
          { type: "source", id: "s2", title: "Deals", url: "https://example.com/deals", citation: undefined },
        ]),
      ),
    );

    expect(screen.getAllByTestId("ai-sources")).toHaveLength(1);
    expect(screen.getByText("Fares")).toBeTruthy();
    expect(screen.getByText("Deals")).toBeTruthy();
  });

  it("shows a reply's text after its steps when its parts don't have it, then its attachments", () => {
    const message = replyWith([{ type: "tool", call: toolCall({ status: "running", title: "Charting it" }) }], {
      text: "The answer",
      attachments: [attachment({ kind: "file", name: "chart.csv" })],
    });
    render(item(message));

    const markers = ["#ai-tool-call", "The answer", "chart.csv"];
    expect(shownInOrder(screen.toJSON()).filter((shown) => markers.includes(shown))).toEqual(markers);
  });

  it("shows the UI the agent wrote in place of its text, where its parts have it", () => {
    const message = replyWith(
      [
        { type: "tool", call: toolCall({ status: "running", title: "Planning it" }) },
        { type: "ui", format: "a2ui", content: "{}", isStreaming: false, version: "1" },
        { type: "text", text: "Your plan, as text" },
      ],
      { text: "Your plan, as text" },
    );
    render(item(message, { generatedUI: <Text>The plan's card</Text> }));

    expect(screen.queryByText("Your plan, as text")).toBeNull();
    const markers = ["#ai-tool-call", "The plan's card"];
    expect(shownInOrder(screen.toJSON()).filter((shown) => markers.includes(shown))).toEqual(markers);
  });

  it("is busy while the agent writes it", () => {
    render(item(replyWith([{ type: "text", text: "Partial" }]), { isGenerating: true }));

    expect(screen.getByTestId("ai-assistant-message").props.accessibilityState).toEqual({ busy: true });
  });

  it("says a part it does not read can't be shown, without its payload, and the reply's other parts around it", () => {
    render(
      item(
        replyWith([
          { type: "text", text: "Here's your boarding pass." },
          { type: "other", id: "o1", kind: "boarding_pass", payload: { seat: "12A" } },
        ]),
      ),
    );

    expect(screen.getByText("Here's your boarding pass.")).toBeTruthy();
    expect(screen.getByText("A step this app version can't show")).toBeTruthy();
    expect(screen.queryByText(/12A/)).toBeNull();
  });

  it("hands a part it does not read to the OtherPart slot", () => {
    render(
      withFactory(
        { OtherPart: ({ part }) => <Text>{`Seat ${String(part.payload.seat)}`}</Text> },
        item(replyWith([{ type: "other", id: "o1", kind: "boarding_pass", payload: { seat: "12A" } }])),
      ),
    );

    expect(screen.getByText("Seat 12A")).toBeTruthy();
    expect(screen.queryByText("A step this app version can't show")).toBeNull();
  });

  it("offers Allow and Don't Allow only for a tool call that has an approval and waits for it", () => {
    const { rerender } = render(
      item(replyWith([{ type: "tool", call: toolCall({ status: "awaiting_approval", approval: approval() }) }])),
    );
    expect(screen.getByText("Book the flight?")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Allow" })).toBeTruthy();

    // Waiting for approval, but with nothing to ask: no buttons that would answer nothing.
    rerender(item(replyWith([{ type: "tool", call: toolCall({ status: "awaiting_approval" }) }])));
    expect(screen.queryByRole("button", { name: "Allow" })).toBeNull();

    // An approval already answered, its call running: no buttons either.
    rerender(item(replyWith([{ type: "tool", call: toolCall({ status: "running", approval: approval({ decision: "allowed" }) }) }])));
    expect(screen.queryByRole("button", { name: "Allow" })).toBeNull();
  });

  it("answers a tool call's question with the app's own action over the conversation's", () => {
    const decisions: [string, boolean][] = [];
    const message = replyWith([{ type: "tool", call: toolCall({ status: "awaiting_approval", approval: approval() }) }]);
    render(
      <AssistantMessageItem
        attachments={[]}
        isGenerating={false}
        message={message}
        onDecideTool={(id, allowed) => decisions.push([id, allowed])}
        parts={message.parts}
        state={state}
        text=""
      />,
    );

    fireEvent.press(screen.getByRole("button", { name: "Don't Allow" }));
    expect(decisions).toEqual([["call-1", false]]);
  });

  it("shows the agent's attachments with the Attachment slot", () => {
    const Mine = ({ attachment: file, role }: AttachmentParams) => <Text>{`mine:${role}:${file.name}`}</Text>;
    render(withFactory({ Attachment: Mine }, item(replyWith([], { text: "x", attachments: [attachment({ kind: "file", name: "b.csv" })] }))));

    expect(screen.getByText("mine:assistant:b.csv")).toBeTruthy();
  });

  it("shows every attachment, two of the same address or one with none among them, without mixing them up", () => {
    const view = (attachments: MessageAttachment[]) =>
      withFactory({ Attachment: NamedAttachment }, item(replyWith([], { text: "", attachments })));

    const errors = reactErrorsWhile(() => {
      const { rerender } = render(view(CLASHING));
      expect(shownAttachments()).toEqual(["file:a.png", "file:again.png", "file:three.pdf", "file:none.pdf"]);
      rerender(view(CLASHING.slice(1)));
    });

    expect(shownAttachments()).toEqual(["file:again.png", "file:three.pdf", "file:none.pdf"]);
    expect(errors.filter((error) => error.includes("same key"))).toEqual([]);
  });

  // Whether the view `testID` comes in: an entrance on the way up to the reply.
  const comesIn = (testID: string) => {
    let node = screen.getByTestId(testID).parent;
    while (node && node.props.testID !== "ai-assistant-message") {
      if (node.props.entering) return true;
      node = node.parent;
    }
    return false;
  };

  it("brings in the steps of a reply being written, and shows those of one written before at once", () => {
    const parts: MessagePart[] = [{ type: "tool", call: toolCall() }];
    const { rerender } = render(item(replyWith(parts), { isGenerating: true }));
    expect(comesIn("ai-tool-call")).toBe(true);

    // The step came in once; the reply finishing doesn't take its entrance away mid-way.
    rerender(item(replyWith(parts), { isGenerating: false }));
    expect(comesIn("ai-tool-call")).toBe(true);

    render(item(previewMessage({ id: "r2", role: "assistant", parts: [{ type: "tool", call: toolCall({ id: "call-9" }) }] })));
    expect(comesIn("ai-tool-call")).toBe(false);
  });

  it("shows at once the round of thinking that carries on the agent's thinking", () => {
    const clock = new AIThinkingClock();
    clock.update("t1", true, false, false);
    render(
      <AIThinkingTurnContext.Provider value={{ clock, firstStepId: "think-1", key: "t1" }}>
        {item(replyWith([{ type: "reasoning", id: "think-1", text: "Hmm", summary: undefined, isStreaming: true, durationMs: undefined }]), {
          isGenerating: true,
        })}
      </AIThinkingTurnContext.Provider>,
    );

    expect(comesIn("ai-reasoning")).toBe(false);
  });

  it("starts a round of thinking afresh for another reply, whose round ids may repeat", () => {
    // Every reply's first round can be `think-1`: only the message tells them apart.
    const round = (text: string): MessagePart => ({ type: "reasoning", id: "think-1", text, summary: undefined, isStreaming: false, durationMs: 3000 });
    const { rerender } = render(item(replyWith([round("First")])));
    fireEvent.press(screen.getByRole("button", { name: /Thought for 3s/ }));
    expect(screen.getByRole("button", { expanded: true })).toBeTruthy();

    // As when a list reuses the view for another reply.
    rerender(item(previewMessage({ id: "r2", role: "assistant", parts: [round("Second")] })));
    expect(screen.getByRole("button", { expanded: false, name: /Thought for 3s/ })).toBeTruthy();
    expect(screen.queryByText("Second")).toBeNull();
  });
});

describe("AIReplyActionsView", () => {
  const message = reply("r1", "The answer");
  const actions = (fields: Partial<AIReplyActions> = {}): AIReplyActions => ({
    rating: undefined,
    onRegenerate: undefined,
    onRate: undefined,
    branch: undefined,
    ...fields,
  });
  const view = (replyActions: AIReplyActions | undefined = undefined, text = "The answer") => (
    <AIReplyActionsView actions={replyActions} isLatestReply message={message} text={text} />
  );

  it("copies the reply, says so for a moment, then offers to copy again", () => {
    jest.useFakeTimers();
    render(view());

    fireEvent.press(screen.getByRole("button", { name: "Copy" }));
    expect(mockCopied).toEqual(["The answer"]);
    expect(screen.getByRole("button", { name: "Copied" })).toBeTruthy();

    act(() => jest.advanceTimersByTime(1500));
    expect(screen.getByRole("button", { name: "Copy" })).toBeTruthy();
  });

  it("forgets it copied once the view shows another reply", () => {
    const { rerender } = render(view());
    fireEvent.press(screen.getByRole("button", { name: "Copy" }));

    rerender(view(undefined, "Another answer"));
    expect(screen.getByRole("button", { name: "Copy" })).toBeTruthy();
  });

  it("shares the text through the system share sheet, without copying", () => {
    render(view());

    fireEvent.press(screen.getByRole("button", { name: "Share" }));
    expect(shared).toEqual([{ message: "The answer" }]);
    expect(mockCopied).toEqual([]);
  });

  it("offers no Copy or Share for a reply without text, and nothing at all with nothing to offer", () => {
    const { rerender } = render(view(actions({ onRegenerate: () => undefined }), ""));
    expect(screen.queryByRole("button", { name: "Copy" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Share" })).toBeNull();
    expect(screen.getByRole("button", { name: "Regenerate" })).toBeTruthy();

    rerender(view(undefined, ""));
    expect(screen.queryByTestId("ai-reply-actions")).toBeNull();
  });

  it("offers to regenerate and rate only as its actions do", () => {
    const regenerated: string[] = [];
    const { rerender } = render(view());
    expect(screen.queryByRole("button", { name: "Regenerate" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Good response" })).toBeNull();

    rerender(view(actions({ onRegenerate: () => regenerated.push("r1") })));
    fireEvent.press(screen.getByRole("button", { name: "Regenerate" }));
    expect(regenerated).toEqual(["r1"]);
    expect(screen.queryByRole("button", { name: "Good response" })).toBeNull();
  });

  it("rates, and takes a rating back", () => {
    const Rated = () => {
      const [rating, setRating] = useState<MessageRating | undefined>(undefined);
      return view(actions({ rating, onRate: (next) => setRating(next ?? undefined) }));
    };
    render(<Rated />);
    const selected = () =>
      ["Good response", "Bad response"].map((name) => screen.getByRole("button", { name }).props.accessibilityState?.selected);
    expect(selected()).toEqual([false, false]);

    fireEvent.press(screen.getByRole("button", { name: "Bad response" }));
    expect(selected()).toEqual([false, true]);
    fireEvent.press(screen.getByRole("button", { name: "Good response" }));
    expect(selected()).toEqual([true, false]);
    fireEvent.press(screen.getByRole("button", { name: "Good response" }));
    expect(selected()).toEqual([false, false]);
  });

  it("leads with the switcher when the reply has several versions, in a toolbar named for it", () => {
    const { rerender } = render(view(actions({ branch: { count: 2, index: 2, onNext: undefined, onPrevious: () => undefined } })));
    const toolbar = screen.getByTestId("ai-reply-actions");
    expect(toolbar.props.accessibilityRole).toBe("toolbar");
    expect(toolbar.props.accessibilityLabel).toBe("Reply actions");
    expect(shownInOrder(screen.toJSON())[1]).toBe("#ai-branch-switcher");

    rerender(view(actions({ branch: { count: 1, index: 1, onNext: undefined, onPrevious: undefined } })));
    expect(screen.queryByTestId("ai-branch-switcher")).toBeNull();
  });
});

describe("AIBranchSwitcher", () => {
  // A message with `count` versions, whose arrows show another the way a list would.
  const Versions = ({ count, start }: { count: number; start: number }) => {
    const [index, setIndex] = useState(start);
    return (
      <AIBranchSwitcher
        count={count}
        index={index}
        onNext={index < count ? () => setIndex(index + 1) : undefined}
        onPrevious={index > 1 ? () => setIndex(index - 1) : undefined}
      />
    );
  };
  const label = () => screen.getByTestId("ai-branch-switcher").props.accessibilityLabel;
  const disabled = (name: string) => screen.getByRole("button", { name }).props.accessibilityState?.disabled;

  it("shows which version shows, out of how many, and says so to assistive technology", () => {
    render(<AIBranchSwitcher count={3} index={2} onNext={() => undefined} onPrevious={() => undefined} />);

    expect(label()).toBe("Version 2 of 3");
    // The position is read out through the label, not twice.
    const position = screen.getByText("2/3", { includeHiddenElements: true });
    expect(screen.queryByText("2/3")).toBeNull();
    // Hidden on iOS and on Android both.
    expect(position.props.accessibilityElementsHidden).toBe(true);
    expect(position.props.importantForAccessibility).toBe("no-hide-descendants");
  });

  it("renders nothing while there is one version", () => {
    render(<AIBranchSwitcher count={1} index={1} onNext={() => undefined} onPrevious={() => undefined} />);

    expect(screen.toJSON()).toBeNull();
  });

  it("moves through the versions, each arrow disabled at its end", () => {
    render(<Versions count={3} start={1} />);
    expect(disabled("Previous version")).toBe(true);

    fireEvent.press(screen.getByRole("button", { name: "Next version" }));
    expect(label()).toBe("Version 2 of 3");
    fireEvent.press(screen.getByRole("button", { name: "Next version" }));
    expect(label()).toBe("Version 3 of 3");
    expect(disabled("Next version")).toBe(true);
    fireEvent.press(screen.getByRole("button", { name: "Next version" }));
    expect(label()).toBe("Version 3 of 3");

    fireEvent.press(screen.getByRole("button", { name: "Previous version" }));
    expect(label()).toBe("Version 2 of 3");
  });

  it("disables an arrow that has nothing to call, even inside the range", () => {
    render(<AIBranchSwitcher count={3} index={2} onNext={undefined} onPrevious={undefined} />);

    expect(disabled("Previous version")).toBe(true);
    expect(disabled("Next version")).toBe(true);
  });
});

describe("SourcesRow", () => {
  const source = (id: string, url: string, title = "") => ({ type: "source" as const, id, title, url, citation: undefined });

  it("opens each web page, shown with its title and site", () => {
    render(<SourcesRow sources={[source("s1", "https://www.example.com/fares", "Fares")]} />);

    expect(screen.getByText("Fares")).toBeTruthy();
    expect(screen.getByText("example.com")).toBeTruthy();
    fireEvent.press(screen.getByRole("link"));
    expect(opened).toEqual(["https://www.example.com/fares"]);
  });

  it("shows a javascript: source without any link, so pressing it runs nothing", () => {
    render(<SourcesRow sources={[source("s1", "javascript:alert(document.cookie)", "Click me"), source("s2", " JavaScript:alert(1)", "Me too")]} />);

    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText("Click me")).toBeTruthy();
    expect(screen.getByText("Me too")).toBeTruthy();
  });

  it("names a page without a title by its site", () => {
    render(<SourcesRow sources={[source("s1", "https://user@docs.stream.io:443/a")]} />);

    expect(screen.getAllByText("docs.stream.io")).toHaveLength(2);
  });

  it("renders nothing without sources", () => {
    render(<SourcesRow sources={[]} />);

    expect(screen.toJSON()).toBeNull();
  });
});
