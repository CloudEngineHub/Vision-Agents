// What this package adds to the core's AIUIHost: links opened with the device's `Linking`, the
// app's tools listed by name, and their output as the agent reads it. The host itself is tested
// in the core.
import { Linking } from "react-native";

import { AIUIHost, type AIUIRenderer } from "../src";

const hostOf = (renderers: AIUIRenderer[], fields: Partial<ConstructorParameters<typeof AIUIHost>[0]> = {}) =>
  new AIUIHost({ renderers, send: () => undefined, ...fields });

const scriptLink = ["java", "script:alert(1)"].join("");

describe("AIUIHost", () => {
  it("opens only web and email links by default, with the device's Linking", () => {
    // The device's Linking.openURL and console.warn, as fixtures that record what they were handed.
    const opened: string[] = [];
    const warnings: string[] = [];
    const { openURL } = Linking;
    const { warn } = console;
    Linking.openURL = (url: string) => {
      opened.push(url);
      return Promise.resolve();
    };
    console.warn = (message: unknown) => warnings.push(String(message));
    try {
      const ui = hostOf([]);
      ui.open(scriptLink);
      ui.open("not a link");
      expect(opened).toEqual([]);
      expect(warnings).toEqual([
        `A reply's UI asked to open ${scriptLink}, which isn't a web or email link`,
        "A reply's UI asked to open not a link, which isn't a link",
      ]);

      ui.open(" https://en.wikipedia.org/wiki/Ohrid ");
      expect(opened).toEqual(["https://en.wikipedia.org/wiki/Ohrid"]);
    } finally {
      Linking.openURL = openURL;
      console.warn = warn;
    }
  });

  it("opens links the app's way when it says how", () => {
    const opened: string[] = [];
    hostOf([], { open: (url) => opened.push(url) }).open("tel:+123");

    expect(opened).toEqual(["tel:+123"]);
  });

  it("hands a reply's UI a tool's output as the agent would read it: through JSON", async () => {
    const ui = hostOf([], {
      tools: [{ name: "agenda", readOnly: true, run: () => ({ at: new Date(0), count: Number.NaN, note: undefined }) }],
    });

    await expect(ui.runTool("agenda")).resolves.toEqual({ at: "1970-01-01T00:00:00.000Z", count: null });
  });

  it("lists the app's tools by name, whatever order the app gives them in", () => {
    const ui = hostOf([], {
      tools: [
        { name: "weather", readOnly: true, run: () => null },
        { name: "agenda", readOnly: true, run: () => null },
      ],
    });

    expect(ui.toolNames).toEqual(["agenda", "weather"]);
    expect(ui.toolDefinitions.map(({ name }) => name)).toEqual(["agenda", "weather"]);
  });

  it("keeps the first of two tools of one name", async () => {
    const ui = hostOf([], {
      tools: [
        { name: "weather", readOnly: true, run: () => "first" },
        { name: "weather", readOnly: true, run: () => "second" },
      ],
    });

    await expect(ui.runTool("weather")).resolves.toBe("first");
  });
});
