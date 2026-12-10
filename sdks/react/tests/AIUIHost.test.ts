// What the web package adds to the core's AIUIHost: links opened in the browser, given to the
// app as `URL`s. The host itself is tested in the core.
import { describe, expect, it } from "vitest";

import { type AIUIComponentContext, AIUIHost, type AIUIRenderer, isWebOrEmailLink } from "../src/index.js";
import { aiUILinkOpener } from "../src/generative-ui/AIUIHelpers.js";

const hostOf = (renderers: AIUIRenderer[], fields: Partial<ConstructorParameters<typeof AIUIHost>[0]> = {}) =>
  new AIUIHost({ renderers, send: () => undefined, ...fields });

const scriptLink = ["java", "script:alert(1)"].join("");

describe("AIUIHost", () => {
  it("opens a URL from where an app's component or renderer reaches the host, as it opens text", () => {
    const opened: string[] = [];
    const renderer: AIUIRenderer = {
      // A renderer gets the host it opens links with, which takes a `URL` as the web has it.
      createEngine: (host) => {
        host.open(new URL("https://example.com/from-renderer"));
        return { view: () => null };
      },
      format: "a2ui",
    };
    const ui = hostOf([renderer], { open: (url) => opened.push(url.href) });
    const context: AIUIComponentContext = { emit: () => undefined, host: ui, isStreaming: false, messageId: "m1" };
    context.host.open(new URL("https://example.com/from-component"));
    context.host.open("https://example.com/as-text");
    renderer.createEngine(ui);

    expect(opened).toEqual([
      "https://example.com/from-component",
      "https://example.com/as-text",
      "https://example.com/from-renderer",
    ]);
  });

  it("opens a link of a reply's UI on a click or a middle click, and leaves the menu's button alone", () => {
    const opened: string[] = [];
    const ui = hostOf([], { open: (url) => opened.push(url.href) });
    const link = document.createElement("a");
    link.href = "https://en.wikipedia.org/wiki/Ohrid";
    const inner = link.appendChild(document.createElement("span"));
    const follow = aiUILinkOpener(ui);
    const event = (type: string, button: number, target: EventTarget = link) => {
      const happened = { prevented: false, stopped: false };
      return {
        happened,
        button,
        preventDefault: () => (happened.prevented = true),
        stopPropagation: () => (happened.stopped = true),
        target,
        type,
      };
    };

    const menu = event("auxclick", 2);
    follow(menu);
    expect(opened).toEqual([]);
    expect(menu.happened).toEqual({ prevented: false, stopped: false });

    const click = event("click", 0, inner);
    follow(event("auxclick", 1));
    follow(click);
    expect(opened).toEqual(["https://en.wikipedia.org/wiki/Ohrid", "https://en.wikipedia.org/wiki/Ohrid"]);
    expect(click.happened).toEqual({ prevented: true, stopped: true });
  });

  it("opens only web and email links by default, as the agent writes them", () => {
    expect(isWebOrEmailLink(new URL("https://example.com"))).toBe(true);
    expect(isWebOrEmailLink(new URL("mailto:hi@example.com"))).toBe(true);
    for (const link of ["tel:+123", "sms:+123", scriptLink, "file:///etc/passwd"]) {
      expect(isWebOrEmailLink(new URL(link))).toBe(false);
    }
    // The browser's window.open and console.warn, as fixtures that record what they were handed.
    const opened: unknown[][] = [];
    const warnings: unknown[][] = [];
    const { open } = window;
    const { warn } = console;
    window.open = (...args: unknown[]) => {
      opened.push(args);
      return null;
    };
    console.warn = (...args: unknown[]) => warnings.push(args);
    try {
      const ui = hostOf([]);
      ui.open(scriptLink);
      ui.open("not a link");
      expect(opened).toEqual([]);
      expect(warnings.map(([message]) => String(message))).toEqual([
        `A reply's UI asked to open ${scriptLink}, which isn't a web or email link`,
        "A reply's UI asked to open not a link, which isn't a link",
      ]);

      ui.open("https://en.wikipedia.org/wiki/Ohrid");
      ui.open(new URL("https://en.wikipedia.org/wiki/Struga"));
      expect(opened).toEqual([
        ["https://en.wikipedia.org/wiki/Ohrid", "_blank", "noopener,noreferrer"],
        ["https://en.wikipedia.org/wiki/Struga", "_blank", "noopener,noreferrer"],
      ]);
    } finally {
      window.open = open;
      console.warn = warn;
    }
  });

  it("opens links the app's way when it says how", () => {
    const opened: string[] = [];
    hostOf([], { open: (url) => opened.push(url.href) }).open("tel:+123");

    expect(opened).toEqual(["tel:+123"]);
  });
});
