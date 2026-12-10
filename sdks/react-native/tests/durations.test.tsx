import type { ReasoningPart } from "@stream-io/stream-agents/chat";
import { render, screen } from "@testing-library/react-native";

import { StreamingReasoningView } from "../src/reasoning/StreamingReasoningView";
import { AIToolCallView } from "../src/tools/AIToolCallView";
import { toolCall } from "./fixtures";

let mockDeviceLocale = "en-US";
jest.mock("../src/internal/locale", () => ({ deviceLocale: () => mockDeviceLocale }));

const round: ReasoningPart = {
  type: "reasoning",
  id: "r1",
  text: "The whole thought",
  summary: undefined,
  isStreaming: false,
  durationMs: 65_000,
};

describe("durations", () => {
  it("are written in the device's language", () => {
    mockDeviceLocale = "de-DE";

    render(<AIToolCallView part={toolCall({ status: "completed", durationMs: 420 })} />);
    expect(screen.getByText("0,4 Sek.")).toBeTruthy();

    render(<StreamingReasoningView part={round} />);
    expect(screen.getByRole("button", { name: "Thought for 1 Min. 5 Sek." })).toBeTruthy();
  });

  it("are written in English on an English device", () => {
    mockDeviceLocale = "en-GB";

    render(<AIToolCallView part={toolCall({ status: "completed", durationMs: 65_000 })} />);
    expect(screen.getByText("1m 5s")).toBeTruthy();

    render(<StreamingReasoningView part={round} />);
    expect(screen.getByRole("button", { name: "Thought for 1m 5s" })).toBeTruthy();
  });
});

describe("deviceLocale", () => {
  const load = (): typeof import("../src/internal/locale") => {
    let locale: typeof import("../src/internal/locale") | undefined;
    jest.isolateModules(() => {
      locale = jest.requireActual("../src/internal/locale");
    });
    return locale!;
  };

  afterEach(() => {
    jest.restoreAllMocks();
  });

  it("is the locale the device formats in", () => {
    jest
      .spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions")
      .mockReturnValue({ ...new Intl.DateTimeFormat("en-US").resolvedOptions(), locale: "fr-FR" });

    expect(load().deviceLocale()).toBe("fr-FR");
  });

  it("is US English where the device names none", () => {
    jest.spyOn(Intl, "DateTimeFormat").mockImplementation(() => {
      throw new RangeError("no locale");
    });

    expect(load().deviceLocale()).toBe("en-US");
  });
});
