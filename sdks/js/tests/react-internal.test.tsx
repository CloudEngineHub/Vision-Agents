import assert from "node:assert/strict";
import { afterEach, describe, it, mock } from "node:test";

import type { AIToolCall, ThinkingStatus } from "../src/agent-session-state.js";
import {
  createMergedContext,
  formatCallDuration,
  isAnswering,
  isRecord,
  isToolCallFinished,
  isToolCallWaiting,
  useStableCallback,
} from "../src/react.js";
import { formatMinutesAndSeconds } from "../src/react/internal/format.js";
import { useNow } from "../src/react/internal/hooks.js";
import { hooked } from "./hooked.js";
import { mounted } from "./mounted.js";

type Format = typeof import("../src/react/internal/format.js");

/** The format module loaded afresh, so it reads `Intl` as it is now. */
let loads = 0;
const loadFormat = async (): Promise<Format> =>
  (await import(`../src/react/internal/format.js?load=${++loads}`)) as Format;

describe("formatCallDuration", () => {
  const NumberFormat = Intl.NumberFormat;
  afterEach(() => {
    Intl.NumberFormat = NumberFormat;
  });

  it("writes narrow units", () => {
    assert.equal(formatCallDuration(0.42), "0.4s");
    assert.equal(formatCallDuration(65), "1m 5s");
    assert.equal(formatMinutesAndSeconds(120), "2m");
    assert.equal(formatMinutesAndSeconds(-3), "0s");
  });

  it("writes the same where Intl ignores the narrow width, as Hermes on iOS does", async () => {
    Intl.NumberFormat = function () {
      return { format: (value: number) => `${value} sec` };
    } as unknown as typeof Intl.NumberFormat;
    const format = await loadFormat();
    assert.equal(format.formatCallDuration(0.42), "0.4s");
    assert.equal(format.formatCallDuration(65), "1m 5s");
    assert.equal(format.formatMinutesAndSeconds(7), "7s");
  });

  it("writes the same where Intl has no units", async () => {
    Intl.NumberFormat = function () {
      throw new RangeError("unit");
    } as unknown as typeof Intl.NumberFormat;
    const format = await loadFormat();
    assert.equal(format.formatCallDuration(125), "2m 5s");
  });
});

describe("the views' checks", () => {
  it("tells a JSON object from an array, null and a scalar", () => {
    assert.equal(isRecord({}), true);
    assert.equal(isRecord([]), false);
    assert.equal(isRecord(null), false);
    assert.equal(isRecord("a"), false);
  });

  it("tells an answering status, and a finished or waiting call", () => {
    const status = (kind: ThinkingStatus["kind"]) => ({ kind }) as ThinkingStatus;
    assert.deepEqual(
      (["idle", "thinking", "streaming", "error"] as const).map((kind) => isAnswering(status(kind))),
      [false, true, true, false],
    );
    const call = (status: AIToolCall["status"]) => ({ status }) as AIToolCall;
    assert.deepEqual(
      (["running", "completed", "failed", "cancelled", "awaiting_approval"] as const).map((s) =>
        isToolCallFinished(call(s)),
      ),
      [false, true, true, true, false],
    );
    assert.deepEqual(
      (["running", "awaiting_approval", "awaiting_authorization", "completed"] as const).map((s) =>
        isToolCallWaiting(call(s)),
      ),
      [false, true, true, false],
    );
  });
});

describe("useStableCallback", () => {
  it("keeps one function that calls the latest callback", async () => {
    const view = hooked(({ n }: { n: number }) => useStableCallback(() => n), { n: 1 });
    const first = view.current;
    view.rerender({ n: 2 });
    assert.equal(view.current, first);
    assert.equal(first(), 2);
    await view.unmount();
  });
});

describe("useNow", () => {
  afterEach(() => mock.timers.reset());

  it("reads the clock again every interval while active, and stops when not", async () => {
    mock.timers.enable({ apis: ["setInterval", "Date"], now: 1000 });
    const view = hooked(({ active }: { active: boolean }) => useNow(active, 500), { active: true });
    assert.equal(view.current, 1000);
    mock.timers.tick(500);
    await view.settle((now) => now === 1500);
    view.rerender({ active: false });
    mock.timers.tick(1000);
    assert.equal(view.current, 1500);
    await view.unmount();
  });
});

describe("createMergedContext", () => {
  const Words = createMergedContext({ hello: "Hello", bye: "Bye" });
  function Show() {
    const { hello, bye } = Words.useValue();
    return (
      <p>
        {hello} {bye}
      </p>
    );
  }

  it("answers the defaults outside a provider", async () => {
    const view = mounted(<Show />);
    assert.equal(view.html(), "<p>Hello Bye</p>");
    await view.unmount();
  });

  it("merges each provider's fields over those of the one above", async () => {
    const outer = { hello: "Bonjour" };
    const view = mounted(
      <Words.Provider value={outer}>
        <Words.Provider value={{ bye: "Au revoir" }}>
          <Show />
        </Words.Provider>
        <Words.Provider value={undefined}>
          <Show />
        </Words.Provider>
      </Words.Provider>,
    );
    assert.equal(view.html(), "<p>Bonjour Au revoir</p><p>Bonjour Bye</p>");
    await view.unmount();
  });
});
