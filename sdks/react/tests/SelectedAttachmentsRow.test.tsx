import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { type ComposerAttachment, SelectedAttachmentsRow } from "../src/index.js";
import { byLabel, click, render } from "./render.js";

const attachment = (id: string, file: File): ComposerAttachment => ({ id, file });
const picture = (id: string, name = `${id}.png`) => attachment(id, new File(["x"], name, { type: "image/png" }));
const notes = (id: string, name = "notes.txt", size = 2048) => attachment(id, new File([new Uint8Array(size)], name, { type: "text/plain" }));

// The browser's object URLs, as a fixture that hands out numbered URLs and records which were let go.
const objectURLs = { made: [] as string[], revoked: [] as string[] };
const { createObjectURL, revokeObjectURL } = URL;

describe("SelectedAttachmentsRow", () => {
  beforeEach(() => {
    objectURLs.made = [];
    objectURLs.revoked = [];
    URL.createObjectURL = () => {
      const url = `blob:test/${objectURLs.made.length + 1}`;
      objectURLs.made.push(url);
      return url;
    };
    URL.revokeObjectURL = (url: string) => {
      objectURLs.revoked.push(url);
    };
  });
  afterEach(() => {
    URL.createObjectURL = createObjectURL;
    URL.revokeObjectURL = revokeObjectURL;
  });

  it("shows a picture as a thumbnail named by its file, without its name below", () => {
    const { container } = render(<SelectedAttachmentsRow attachments={[picture("p1", "boarding.png")]} onRemove={() => undefined} />);

    const image = container.querySelector("img");
    expect(image?.getAttribute("src")).toBe("blob:test/1");
    expect(image?.getAttribute("alt")).toBe("boarding.png");
    expect(container.querySelector(".str-agents__attachment-preview__file-name")).toBeNull();
  });

  // Regression: the size showed in units of 1000 ("2.6MB" for 2.5 MiB), unlike the sent message's.
  it("shows another file as a card with its name and its size as a sent message shows it", () => {
    const { container } = render(
      <SelectedAttachmentsRow
        attachments={[notes("f1", "notes.txt", 2048), notes("f2", "slides.txt", 2.5 * 1024 * 1024)]}
        onRemove={() => undefined}
      />,
    );

    expect(container.querySelector(".str-agents__attachment-preview__file-name")?.textContent).toBe("notes.txt");
    expect([...container.querySelectorAll(".str-agents__attachment-preview__file-size")].map((size) => size.textContent)).toEqual([
      "2.00 kB",
      "2.50 MB",
    ]);
    expect(container.querySelector("img")).toBeNull();
    expect(objectURLs.made).toEqual([]);
  });

  it("names a file without a name Unknown file name", () => {
    const { container } = render(<SelectedAttachmentsRow attachments={[notes("f1", "")]} onRemove={() => undefined} />);

    expect(container.querySelector(".str-agents__attachment-preview__file-name")?.textContent).toBe("Unknown file name");
    expect(byLabel(container, "Remove Unknown file name")).toBeDefined();
  });

  it("removes the file whose button is pressed", () => {
    const removed: string[] = [];
    const { container } = render(<SelectedAttachmentsRow attachments={[picture("p1", "a.png"), notes("f1", "b.txt")]} onRemove={(id) => removed.push(id)} />);

    click(byLabel(container, "Remove b.txt"));
    expect(removed).toEqual(["f1"]);
  });

  it("renders nothing while nothing is picked", () => {
    const { container } = render(<SelectedAttachmentsRow attachments={[]} onRemove={() => undefined} />);

    expect(container.innerHTML).toBe("");
  });

  it("makes one object URL per picture, lets go of a removed one's, and of the rest when it leaves", () => {
    const first = picture("p1");
    const second = picture("p2");
    const { container, rerender, unmount } = render(<SelectedAttachmentsRow attachments={[first, second]} onRemove={() => undefined} />);
    rerender(<SelectedAttachmentsRow attachments={[first, second]} onRemove={() => undefined} />);
    expect(objectURLs.made).toEqual(["blob:test/1", "blob:test/2"]);

    rerender(<SelectedAttachmentsRow attachments={[second]} onRemove={() => undefined} />);
    expect(objectURLs.revoked).toEqual(["blob:test/1"]);
    expect(container.querySelector("img")?.getAttribute("src")).toBe("blob:test/2");

    unmount();
    expect(objectURLs.revoked).toEqual(["blob:test/1", "blob:test/2"]);
  });
});
