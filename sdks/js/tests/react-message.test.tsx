import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it, mock } from "node:test";
import { act } from "react";

import type {
  AIToolApproval,
  AIToolAuthorization,
  AIToolCall,
  MessageAttachment,
  MessagePart,
  ToolPart,
} from "../src/agent-session-state.js";
import {
  attachmentDetails,
  attachmentDisplayName,
  fileTypeIcon,
  hostOf,
  isImageAttachment,
  safeAttachmentUrl,
  safeLinkUrl,
  shownParts,
  toolCallActions,
  toolPartView,
  useCopiedFlag,
  useStreamingMessage,
  type UseStreamingMessageProps,
  visibleToolParts,
} from "../src/react.js";
import { extensionOf, formatFileSize } from "../src/react/message/attachments.js";
import { linkScheme } from "../src/react/message/links.js";
import { hooked } from "./hooked.js";

/** Moves the clock on by `ms`, with what React does for the timers that fire, at once. */
const tick = (ms: number): void => {
  const globals = globalThis as Record<string, unknown>;
  globals["IS_REACT_ACT_ENVIRONMENT"] = true;
  try {
    act(() => mock.timers.tick(ms));
  } finally {
    globals["IS_REACT_ACT_ENVIRONMENT"] = false;
  }
};

const attachment = (fields: Partial<MessageAttachment> & Pick<MessageAttachment, "kind">): MessageAttachment => ({
  url: undefined,
  name: undefined,
  size: undefined,
  mimeType: undefined,
  extraData: {},
  ...fields,
});

const toolCall = (fields: Partial<AIToolCall> = {}): AIToolCall => ({
  id: "call-1",
  name: "search_flights",
  title: "Searching flights",
  status: "running",
  detail: undefined,
  startedAt: undefined,
  durationMs: undefined,
  executor: "server",
  approval: undefined,
  authorization: undefined,
  ...fields,
});

const approval: AIToolApproval = {
  id: "call-1",
  title: "Book the flight?",
  message: "Books SKP to AMS.",
  reason: undefined,
  allowTitle: undefined,
  declineTitle: undefined,
  decision: undefined,
  isSending: false,
  failed: false,
};

const authorization = (fields: Partial<AIToolAuthorization> = {}): AIToolAuthorization => ({
  id: "call-1",
  title: "Connect GitHub",
  providerName: "GitHub",
  message: "Sign in to read your issues.",
  url: "https://router.example.com/connect/github",
  connectTitle: undefined,
  declineTitle: undefined,
  status: undefined,
  isSending: false,
  failed: false,
  canRetry: false,
  ...fields,
});

describe("useStreamingMessage", () => {
  beforeEach(() => mock.timers.enable({ apis: ["setInterval"] }));
  afterEach(() => mock.timers.reset());

  const streamed = (props: UseStreamingMessageProps) => hooked(useStreamingMessage, props);

  it("keeps up with what arrives when no pace is given", async () => {
    const view = streamed({ text: "" });
    const chunk = "x".repeat(250);
    view.rerender({ text: chunk });
    tick(16);
    // 250 letters in 0.4 seconds: 10 a frame.
    assert.equal(view.current.streamedMessageText.length, 10);
    assert.equal(view.current.isWriting, true);

    tick(420);
    assert.equal(view.current.streamedMessageText, chunk);
    assert.equal(view.current.isWriting, false);
    await view.unmount();
  });

  it("types at least a letter a frame when little arrives", async () => {
    const view = streamed({ text: "Hi" });
    view.rerender({ text: "Hi there" });
    tick(16);
    assert.equal(view.current.streamedMessageText, "Hi ");
    await view.unmount();
  });

  it("speeds up to catch up with text that keeps arriving while it types", async () => {
    const view = streamed({ text: "" });
    view.rerender({ text: "a".repeat(100) });
    tick(16 * 5);
    view.rerender({ text: "a".repeat(1100) });
    tick(400);
    assert.equal(view.current.streamedMessageText, "a".repeat(1100));
    await view.unmount();
  });

  it("shows the whole text at once when the animation is skipped", async () => {
    const view = streamed({ letterInterval: 50, renderingLetterCount: 1, text: "" });
    view.rerender({ letterInterval: 50, renderingLetterCount: 1, text: "A long answer" });
    const globals = globalThis as Record<string, unknown>;
    globals["IS_REACT_ACT_ENVIRONMENT"] = true;
    act(() => view.current.skipAnimation());
    globals["IS_REACT_ACT_ENVIRONMENT"] = false;
    assert.equal(view.current.streamedMessageText, "A long answer");
    assert.equal(view.current.isWriting, false);
    await view.unmount();
  });

  it("renders the initial text immediately and types text appended later at a fixed pace", async () => {
    const paced = (text: string) => ({ letterInterval: 10, renderingLetterCount: 2, text });
    const view = streamed(paced("Hello"));
    assert.equal(view.current.streamedMessageText, "Hello");

    view.rerender(paced("Hello world"));
    tick(10);
    assert.equal(view.current.streamedMessageText, "Hello w");
    tick(100);
    assert.equal(view.current.streamedMessageText, "Hello world");
    await view.unmount();
  });

  it("shows another text at once rather than typing it out, from the render it arrives in", async () => {
    const paced = (text: string) => ({ letterInterval: 10, renderingLetterCount: 2, text });
    const view = streamed(paced("Hi"));

    // As when a list reuses the view for another, longer message.
    view.rerender(paced("Goodbye, and thanks for all the fish"));
    assert.equal(view.results.at(-1)?.streamedMessageText, "Goodbye, and thanks for all the fish");
    tick(100);
    assert.equal(view.current.streamedMessageText, "Goodbye, and thanks for all the fish");

    // And one shorter than what was shown.
    view.rerender(paced("Bye"));
    assert.equal(view.current.streamedMessageText, "Bye");

    // Text added to the end of it is still typed out.
    view.rerender(paced("Bye now"));
    tick(10);
    assert.equal(view.current.streamedMessageText, "Bye n");
    await view.unmount();
  });

  it("shows another text of the same length at once, rather than typing it from where the last stopped", async () => {
    const view = streamed({ text: "" });
    view.rerender({ text: "First answer" });
    tick(16 * 3);
    view.rerender({ text: "Other answer" });
    assert.equal(view.current.streamedMessageText, "Other answer");
    tick(16);
    assert.equal(view.current.streamedMessageText, "Other answer");
    await view.unmount();
  });

  it("says whether text is still being typed out", async () => {
    const paced = (text: string) => ({ letterInterval: 10, renderingLetterCount: 2, text });
    const view = streamed(paced("Hello"));
    assert.equal(view.current.isWriting, false);

    view.rerender(paced("Hello world"));
    assert.equal(view.current.isWriting, true);
    tick(100);
    assert.equal(view.current.isWriting, false);

    // Another text shows at once, so nothing is being typed.
    view.rerender(paced("Bye"));
    assert.equal(view.current.isWriting, false);
    await view.unmount();
  });

  it("closes a code fence it is still typing, on a line of its own, so every Markdown reads it as code", async () => {
    const view = streamed({ text: "" });
    view.rerender({ text: `\`\`\`js\n${"x".repeat(400)}\n\`\`\`` });
    tick(16);
    // 410 letters in 0.4 seconds: 17 a frame.
    assert.equal(view.current.streamedMessageText, `\`\`\`js\n${"x".repeat(11)}\n\`\`\``);
    tick(400);
    assert.equal(view.current.streamedMessageText, `\`\`\`js\n${"x".repeat(400)}\n\`\`\``);
    await view.unmount();
  });

  it("shows a whole text as written, three backticks within a line and all", async () => {
    const text = "Write ``` on a line of its own to start code.";
    // As a reply opened from the history shows: all of it at once.
    const opened = streamed({ text });
    tick(16);
    assert.equal(opened.current.streamedMessageText, text);
    await opened.unmount();

    // And once typing catches up with it.
    const typed = streamed({ text: "" });
    typed.rerender({ text });
    tick(1000);
    assert.equal(typed.current.streamedMessageText, text);
    await typed.unmount();
  });

  it("closes a fence right after a line break without another one", async () => {
    const view = streamed({ letterInterval: 10, renderingLetterCount: 6, text: "" });
    view.rerender({ letterInterval: 10, renderingLetterCount: 6, text: "```js\ncode" });
    tick(10);
    assert.equal(view.current.streamedMessageText, "```js\n```");
    await view.unmount();
  });
});

describe("attachments", () => {
  it("writes a size to three significant digits in the largest unit of 1024 that fits, as the Chat SDK does", () => {
    assert.equal(formatFileSize(0), "0 B");
    assert.equal(formatFileSize(5), "5 B");
    assert.equal(formatFileSize(512), "512 B");
    assert.equal(formatFileSize(2_453_000), "2.34 MB");
    assert.equal(formatFileSize(5 * 1024 ** 3), "5.00 GB");
  });

  it("rounds a size just below the next unit instead of turning exponential", () => {
    assert.equal(formatFileSize(1000), "1000 B");
    assert.equal(formatFileSize(1023 * 1024), "1023 kB");
  });

  it("joins the type and the size, in units of 1024", () => {
    assert.equal(attachmentDetails(attachment({ kind: "file", name: "report.pdf", size: 2_453_000 })), "PDF · 2.34 MB");
    // In units of 1000 this was "2.34 MB".
    assert.equal(attachmentDetails(attachment({ kind: "file", name: "itinerary.pdf", size: 2_340_000 })), "PDF · 2.23 MB");
    assert.equal(attachmentDetails(attachment({ kind: "file", name: "notes.txt", size: 1536 })), "TXT · 1.50 kB");
    assert.equal(attachmentDetails(attachment({ kind: "file", name: "notes.txt", size: 5 })), "TXT · 5 B");
    assert.equal(attachmentDetails(attachment({ kind: "file", name: "notes.txt", size: 12 })), "TXT · 12 B");
  });

  it("takes the type from the name or URL, then the media type, never from a data URL", () => {
    assert.equal(attachmentDetails(attachment({ kind: "file", url: "https://x.io/a/notes.txt?v=1" })), "TXT");
    assert.equal(attachmentDetails(attachment({ kind: "file", url: "https://cdn.example.com/a/report.csv#top" })), "CSV");
    assert.equal(attachmentDetails(attachment({ kind: "file", mimeType: "image/svg+xml" })), "SVG");
    assert.equal(
      attachmentDetails(attachment({ kind: "image", url: "data:image/png;base64,iVBORw0KGgo=", mimeType: "image/png" })),
      "PNG",
    );
    assert.equal(extensionOf(attachment({ kind: "file", name: ".env", mimeType: "text/plain; charset=utf-8" })), "plain");
  });

  it("says nothing with nothing to say", () => {
    assert.equal(attachmentDetails(attachment({ kind: "file" })), "");
  });

  it("names an attachment by its name, else by the file its URL names, else by its kind", () => {
    const strings = { image: "Image", file: "File" };
    assert.equal(attachmentDisplayName(attachment({ kind: "file", name: "a.pdf" }), strings, "https://x.io/b.pdf"), "a.pdf");
    assert.equal(attachmentDisplayName(attachment({ kind: "file" }), strings, "https://x.io/files/b.pdf?sig=1"), "b.pdf");
    assert.equal(attachmentDisplayName(attachment({ kind: "image" }), strings, "data:image/png;base64,AA"), "Image");
    assert.equal(attachmentDisplayName(attachment({ kind: "file" }), strings, undefined), "File");
    // A URL the view refused names nothing.
    assert.equal(attachmentDisplayName(attachment({ kind: "file", url: "javascript:alert(1)" }), strings, undefined), "File");
  });

  it("picks a file type's icon by media type, else by extension, else by kind", () => {
    assert.deepEqual(
      [
        attachment({ kind: "file", mimeType: "application/pdf" }),
        attachment({ kind: "file", name: "photo.JPG" }),
        attachment({ kind: "file", mimeType: "audio/mpeg; charset=binary" }),
        attachment({ kind: "file", name: "clip.mov" }),
        attachment({ kind: "file", mimeType: "application/zip" }),
        attachment({ kind: "file", name: "backup.tgz" }),
        attachment({ kind: "video" }),
        attachment({ kind: "image", mimeType: "application/octet-stream" }),
        attachment({ kind: "file", name: "notes.txt" }),
      ].map(fileTypeIcon),
      ["Pdf", "Image", "Audio", "Video", "Archive", "Archive", "Video", "File", "File"],
    );
  });

  it("calls a picture one of type image/, however it is cased, or one without a type, and nothing else", () => {
    // The composer's row and its photo sources used to disagree on `imagery/` and `image`.
    assert.deepEqual(
      [undefined, "", "image/png", "IMAGE/JPEG", "image", "imagery/x", "application/pdf"].map(isImageAttachment),
      [true, true, true, true, false, false, false],
    );
  });
});

describe("links", () => {
  const scripts = [
    "javascript:alert(1)",
    "JaVaScRiPt:alert(1)",
    "  javascript:alert(1)",
    "\njavascript:alert(1)",
    "\u0000javascript:alert(1)",
    "java\tscript:alert(1)",
    "java\nscript:alert(1)",
    "vbscript:msgbox(1)",
  ];
  const page = { allowRelative: true };
  const browser = { allow: ["relative", "blob", "dataMedia"] as const };

  it("reads a scheme as a browser does, however it is cased, padded or split", () => {
    assert.deepEqual(scripts.map(linkScheme), [...scripts.slice(0, 7).map(() => "javascript"), "vbscript"]);
    assert.deepEqual(["https://x.io", "HTTP://x.io", "mailto:a@x.io"].map(linkScheme), ["https", "http", "mailto"]);
    assert.deepEqual(["/help", "faq#refunds", "//cdn.example.com/a", " javascript:alert(1)"].map(linkScheme), [
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
  });

  it("names a web page's host without www, and anything else as it is", () => {
    assert.deepEqual(
      [
        "https://www.stream.io/docs",
        "https://user:pass@example.com:8080/a",
        "HTTP://WWW.Example.com",
        "javascript:alert(1)",
        "/relative/path",
        "https://[2001:db8::1]/docs",
        "http://user@[::1]:8080",
      ].map(hostOf),
      ["stream.io", "example.com", "Example.com", "javascript:alert(1)", "/relative/path", "[2001:db8::1]", "[::1]"],
    );
  });

  it("refuses a script as a link or an attachment, however its scheme is cased, padded or split", () => {
    for (const url of scripts) {
      assert.equal(safeLinkUrl(url, page), undefined, url);
      assert.equal(safeAttachmentUrl(url, browser), undefined, url);
    }
  });

  it("keeps a web link as written, and a relative one only where a page resolves it", () => {
    const web = ["https://stream.io/docs", "HTTP://example.com"];
    const relative = ["/help/billing", "faq#refunds", "//cdn.example.com/a"];
    assert.deepEqual([...web, ...relative].map((url) => safeLinkUrl(url, page)), [...web, ...relative]);
    assert.deepEqual(web.map((url) => safeLinkUrl(url)), web);
    assert.deepEqual(relative.map((url) => safeLinkUrl(url)), relative.map(() => undefined));
  });

  it("refuses every other scheme as a link: data, blob, file, mail", () => {
    const others = [
      "data:text/html,<script>alert(1)</script>",
      "data:image/png;base64,iVBORw0KGgo=",
      "blob:https://example.com/0b1c",
      "file:///etc/passwd",
      "mailto:a@example.com",
    ];
    assert.deepEqual(others.map((url) => safeLinkUrl(url, page)), others.map(() => undefined));
  });

  it("gives nothing for nothing", () => {
    assert.deepEqual([safeLinkUrl(undefined), safeLinkUrl(""), safeAttachmentUrl(undefined), safeAttachmentUrl("")], [
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
  });

  it("opens an attachment from a web URL, and from a relative or object URL only where the platform allows", () => {
    const urls = ["https://cdn.example.com/a.pdf", "/uploads/receipt.png", "blob:https://example.com/0b1c"];
    assert.deepEqual(urls.map((url) => safeAttachmentUrl(url, browser)), urls);
    assert.deepEqual(urls.map((url) => safeAttachmentUrl(url)), ["https://cdn.example.com/a.pdf", undefined, undefined]);
  });

  it("keeps a picture, sound or video as a data URL where allowed, and refuses a page or text as one", () => {
    const media = [
      "data:image/png;base64,iVBORw0KGgo=",
      "DATA:IMAGE/JPEG;base64,/9j/",
      "data:audio/mpeg;base64,SUQz",
      "data:video/mp4;base64,AAAA",
    ];
    const pages = ["data:text/html,<script>alert(1)</script>", "data:text/plain,hi", "data:,hi", "data:application/pdf;base64,JVBE"];
    assert.deepEqual(media.map((url) => safeAttachmentUrl(url, browser)), media);
    assert.deepEqual(media.map((url) => safeAttachmentUrl(url)), media.map(() => undefined));
    assert.deepEqual(pages.map((url) => safeAttachmentUrl(url, browser)), pages.map(() => undefined));
  });

  it("reads the media type at the start of a data URL, not one named later inside it", () => {
    assert.equal(
      safeAttachmentUrl("data:text/html,<img src='data:image/png;base64,AA'><script>alert(1)</script>", browser),
      undefined,
    );
  });
});

describe("message parts", () => {
  const tool = (call: Partial<AIToolCall>): ToolPart => ({ type: "tool", call: toolCall(call) });

  it("keeps the parts in order, the sources next to each other in one row, each keyed by what it is", () => {
    const parts: MessagePart[] = [
      { type: "reasoning", id: "r1", text: "Hm", summary: undefined, isStreaming: false, durationMs: 1000 },
      tool({ id: "c1" }),
      { type: "text", text: "Two fares." },
      { type: "source", id: "s1", title: "Fares", url: "https://example.com/fares", citation: undefined },
      { type: "source", id: "s2", title: "Deals", url: "https://example.com/deals", citation: undefined },
      { type: "text", text: "Shall I book?" },
      { type: "source", id: "s3", title: "More", url: "https://example.com/more", citation: undefined },
    ];
    const shown = shownParts(parts);
    assert.deepEqual(
      shown.map((item) => item.key),
      ["reasoning-r1", "tool-c1", "text-2", "sources-s1", "text-5", "sources-s3"],
    );
    const sources = shown[3];
    assert.ok(sources && "sources" in sources);
    assert.deepEqual(
      sources.sources.map((source) => source.id),
      ["s1", "s2"],
    );
  });

  it("drops the rows of the calls that are over once the reply has words, but keeps those under way and failures", () => {
    const calls = [
      tool({ id: "c1", status: "completed" }),
      tool({ id: "c2", status: "running" }),
      tool({ id: "c3", status: "failed" }),
      tool({ id: "c4", status: "cancelled" }),
    ];
    const ids = (visible: ReadonlySet<ToolPart>) => calls.filter((call) => visible.has(call)).map((call) => call.call.id);
    assert.deepEqual(ids(visibleToolParts(calls, "")), ["c1", "c2", "c3", "c4"]);
    assert.deepEqual(ids(visibleToolParts([...calls, { type: "text", text: "  " }], " ")), ["c1", "c2", "c3", "c4"]);
    assert.deepEqual(ids(visibleToolParts([...calls, { type: "text", text: "Tuesday." }], "")), ["c2", "c3"]);
    // The reply's text without a text part.
    assert.deepEqual(ids(visibleToolParts(calls, "Tuesday.")), ["c2", "c3"]);
  });

  it("answers a tool call with the app's own actions over the conversation's", () => {
    const asked: string[] = [];
    const state = {
      decideTool: (id: string, allowed: boolean) => asked.push(`state decide ${id} ${allowed}`),
      connectTool: (id: string) => asked.push(`state connect ${id}`),
      declineToolAuthorization: (id: string) => asked.push(`state decline ${id}`),
      retryToolAuthorization: (call: AIToolCall) => asked.push(`state retry ${call.id}`),
    } as unknown as Parameters<typeof toolCallActions>[0];
    const actions = toolCallActions(state, { onDecideTool: (id, allowed) => asked.push(`app decide ${id} ${allowed}`) });
    actions.onDecideTool?.("c1", true);
    actions.onConnectTool?.("c1");
    actions.onDeclineAuthorization?.("c1");
    actions.onRetryAuthorization?.(toolCall({ id: "c1" }));
    assert.deepEqual(asked, ["app decide c1 true", "state connect c1", "state decline c1", "state retry c1"]);
    assert.deepEqual(Object.values(toolCallActions(undefined)), [undefined, undefined, undefined, undefined]);
  });

  describe("toolPartView", () => {
    const done: string[] = [];
    const actions = {
      onDecideTool: (id: string, allowed: boolean) => void done.push(`decide ${id} ${allowed}`),
      onConnectTool: (id: string) => void done.push(`connect ${id}`),
      onDeclineAuthorization: (id: string) => void done.push(`decline ${id}`),
      onRetryAuthorization: (call: AIToolCall) => void done.push(`retry ${call.id}`),
    };
    const none = { onDecideTool: undefined, onConnectTool: undefined, onDeclineAuthorization: undefined, onRetryAuthorization: undefined };

    it("shows a call's row, unless told not to", () => {
      const view = toolPartView(toolCall(), actions);
      assert.deepEqual([view.showsRow, view.retry, view.question, view.signIn], [true, undefined, undefined, undefined]);
      assert.equal(toolPartView(toolCall(), actions, false).showsRow, false);
    });

    it("asks its question with the row, answering for that call, only with an approval and what answers it", () => {
      const view = toolPartView(toolCall({ status: "awaiting_approval", approval }), actions, false);
      assert.equal(view.question?.approval, approval);
      view.question?.decide(false);
      assert.deepEqual(done.splice(0), ["decide call-1 false"]);
      assert.equal(toolPartView(toolCall({ status: "awaiting_approval", approval }), actions).showsRow, true);
      assert.equal(toolPartView(toolCall({ status: "awaiting_approval" }), actions).question, undefined);
      assert.equal(toolPartView(toolCall({ status: "awaiting_approval", approval }), none).question, undefined);
      assert.equal(toolPartView(toolCall({ status: "running", approval }), actions).question, undefined);
    });

    it("asks for the sign-in a call waits for, only with the page to sign in at and both answers", () => {
      const view = toolPartView(toolCall({ status: "awaiting_authorization", authorization: authorization() }), actions);
      view.signIn?.connect();
      view.signIn?.decline();
      assert.deepEqual(done.splice(0), ["connect call-1", "decline call-1"]);
      const pageless = authorization({ url: undefined });
      assert.equal(toolPartView(toolCall({ status: "awaiting_authorization", authorization: pageless }), actions).signIn, undefined);
      const halfAnswered = { ...actions, onDeclineAuthorization: undefined };
      const waiting = toolCall({ status: "awaiting_authorization", authorization: authorization() });
      assert.equal(toolPartView(waiting, halfAnswered).signIn, undefined);
    });

    it("offers to retry a sign-in that expired in place of its row, even with the rows hidden", () => {
      const expired = toolCall({ status: "failed", authorization: authorization({ canRetry: true, status: "expired" }) });
      const view = toolPartView(expired, actions, false);
      assert.equal(view.showsRow, false);
      view.retry?.(expired);
      assert.deepEqual(done.splice(0), ["retry call-1"]);
      const unanswerable = toolPartView(expired, none);
      assert.deepEqual([unanswerable.retry, unanswerable.showsRow], [undefined, true]);
    });
  });
});

describe("useCopiedFlag", () => {
  beforeEach(() => mock.timers.enable({ apis: ["setTimeout"] }));
  afterEach(() => mock.timers.reset());

  const mark = (view: { current: { markCopied: () => void } }) => {
    const globals = globalThis as Record<string, unknown>;
    globals["IS_REACT_ACT_ENVIRONMENT"] = true;
    act(() => view.current.markCopied());
    globals["IS_REACT_ACT_ENVIRONMENT"] = false;
  };

  it("says it copied for a moment after the last copy", async () => {
    const view = hooked(({ text }: { text: string }) => useCopiedFlag(text), { text: "The answer" });
    assert.equal(view.current.isCopied, false);
    mark(view);
    assert.equal(view.current.isCopied, true);
    tick(1000);
    mark(view);
    tick(1000);
    assert.equal(view.current.isCopied, true);
    tick(500);
    assert.equal(view.current.isCopied, false);
    await view.unmount();
  });

  it("forgets it copied once the text is another reply's", async () => {
    const view = hooked(({ text }: { text: string }) => useCopiedFlag(text, 3000), { text: "The answer" });
    mark(view);
    view.rerender({ text: "Another answer" });
    assert.equal(view.current.isCopied, false);
    await view.unmount();
  });
});
