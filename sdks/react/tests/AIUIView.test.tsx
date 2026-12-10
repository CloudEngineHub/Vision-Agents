import { describe, expect, it } from "vitest";

import { AIUIHost, type AIUIRenderer } from "../src/index.js";
import { conversation, question, replyWithUI } from "./a2ui-conversation.js";
import { render } from "./render.js";

describe("a reply's generated UI", () => {
  // Regression: the message list asks the host for a reply's UI outside the UI's error boundary,
  // so a renderer that threw there took the whole conversation down.
  it("shows the reply's text when its renderer throws, and says so", () => {
    const errors: string[] = [];
    const throwing: AIUIRenderer = {
      createEngine: () => ({
        view: (document) => JSON.parse(document.content) as string,
      }),
      format: "a2ui",
    };
    const ui = new AIUIHost({
      onRenderError: (_, messageId) => errors.push(messageId),
      renderers: [throwing],
      send: () => undefined,
    });

    const { container } = render(conversation([question, replyWithUI("a2ui", '{"unterminated')], ui));

    expect(container.textContent).toContain("A weekend in Ohrid.");
    expect(errors).toEqual(["a1"]);
  });
});
