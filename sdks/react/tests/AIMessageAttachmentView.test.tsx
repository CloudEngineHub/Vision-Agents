import type { MessageAttachment } from "@stream-io/stream-agents/chat";
import { describe, expect, it } from "vitest";

import { AIMessageAttachmentView } from "../src/index.js";
import { render } from "./render.js";

const attachment = (fields: Partial<MessageAttachment> & Pick<MessageAttachment, "kind">): MessageAttachment => ({
  url: undefined,
  name: undefined,
  size: undefined,
  mimeType: undefined,
  extraData: {},
  ...fields,
});

describe("AIMessageAttachmentView", () => {
  it("shows a picture as a thumbnail, named by its file, that opens it", () => {
    const { container } = render(
      <AIMessageAttachmentView attachment={attachment({ kind: "image", url: "https://cdn.example.com/boarding.png", name: "boarding.png" })} />,
    );

    const link = container.querySelector("a");
    expect(link?.getAttribute("href")).toBe("https://cdn.example.com/boarding.png");
    expect(link?.rel).toBe("noopener noreferrer");
    expect(link?.querySelector("img")?.getAttribute("alt")).toBe("boarding.png");
  });

  it("shows a picture sent as a data URL", () => {
    const url = "data:image/png;base64,iVBORw0KGgo=";
    const { container } = render(<AIMessageAttachmentView attachment={attachment({ kind: "image", url })} />);

    expect(container.querySelector("img")?.getAttribute("src")).toBe(url);
    expect(container.querySelector("img")?.getAttribute("alt")).toBe("Image");
  });

  it("puts no javascript: or data:text/html URL in a link or an image", () => {
    const { container } = render(
      <>
        <AIMessageAttachmentView attachment={attachment({ kind: "image", url: "javascript:alert(1)", name: "cat.png" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "file", url: "data:text/html,<script>alert(1)</script>", name: "invoice.html" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "video", url: "JAVASCRIPT:alert(1)", name: "clip.mp4" })} />
      </>,
    );

    expect(container.querySelectorAll("a, img, video, audio")).toHaveLength(0);
    expect(container.innerHTML).not.toMatch(/javascript:|data:text/i);
    expect([...container.querySelectorAll(".str-agents__message-attachment__file-name")].map((name) => name.textContent)).toEqual([
      "cat.png",
      "invoice.html",
      "clip.mp4",
    ]);
  });

  it("links a file on the web with its name, type and size, to download", () => {
    const { container } = render(
      <AIMessageAttachmentView
        attachment={attachment({ kind: "file", url: "https://cdn.example.com/files/itinerary.pdf?sig=1", name: "itinerary.pdf", size: 2_340_000 })}
      />,
    );

    const link = container.querySelector("a");
    expect(link?.getAttribute("href")).toBe("https://cdn.example.com/files/itinerary.pdf?sig=1");
    expect(link?.getAttribute("download")).toBe("itinerary.pdf");
    expect(container.querySelector(".str-agents__message-attachment__file-name")?.textContent).toBe("itinerary.pdf");
    expect(container.querySelector(".str-agents__message-attachment__file-details")?.textContent).toBe("PDF · 2.23 MB");
  });

  it("names a file without a name by its URL, and its type by its media type when the URL has no extension", () => {
    const { container } = render(
      <>
        <AIMessageAttachmentView attachment={attachment({ kind: "file", url: "https://cdn.example.com/a/report.csv#top" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "file", url: "https://cdn.example.com/blob", mimeType: "application/pdf" })} />
      </>,
    );

    const names = [...container.querySelectorAll(".str-agents__message-attachment__file-name")].map((name) => name.textContent);
    const details = [...container.querySelectorAll(".str-agents__message-attachment__file-details")].map((detail) => detail.textContent);
    expect(names).toEqual(["report.csv", "blob"]);
    expect(details).toEqual(["CSV", "PDF"]);
  });

  it("plays a sound or a video, named for assistive technology", () => {
    const { container } = render(
      <>
        <AIMessageAttachmentView attachment={attachment({ kind: "audio", url: "https://cdn.example.com/note.mp3", name: "note.mp3" })} />
        <AIMessageAttachmentView attachment={attachment({ kind: "video", url: "blob:https://app.example.com/1", name: "clip.mp4" })} />
      </>,
    );

    expect(container.querySelector("audio")?.getAttribute("aria-label")).toBe("note.mp3");
    expect(container.querySelector("audio")?.hasAttribute("controls")).toBe(true);
    expect(container.querySelector("video")?.getAttribute("src")).toBe("blob:https://app.example.com/1");
  });

  it("leans to the side of who sent it", () => {
    const { container } = render(<AIMessageAttachmentView attachment={attachment({ kind: "file", name: "a.txt" })} role="user" />);

    expect(container.firstElementChild?.classList.contains("str-agents__message-attachment--user")).toBe(true);
  });
});
