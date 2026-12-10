import assert from "node:assert/strict";
import { afterEach, describe, it, mock } from "node:test";

import type { AIToolApproval, AIToolAuthorization, AIToolCall } from "../src/agent-session-state.js";
import {
  approvalLines,
  ConnectorSignInError,
  coreAgentStrings,
  isConnectorSignInStatus,
  readConnectorSignInResult,
  toolAuthorizationOutcome,
  toolCallDetail,
  useToolCallElapsed,
} from "../src/react.js";
import { hooked } from "./hooked.js";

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

const approval = (fields: Partial<AIToolApproval> = {}): AIToolApproval => ({
  id: "call-1",
  title: "Book the flight?",
  message: "Books SKP to AMS on 12 May for €240.",
  reason: undefined,
  allowTitle: undefined,
  declineTitle: undefined,
  decision: undefined,
  isSending: false,
  failed: false,
  ...fields,
});

const signIn = (fields: Partial<AIToolAuthorization> = {}): AIToolAuthorization => ({
  id: "call-2",
  title: "Connect Linear",
  providerName: "Linear",
  message: "Linear needs you to sign in before the agent files the issue.",
  url: "https://router.example.com/launch/abc",
  connectTitle: undefined,
  declineTitle: undefined,
  status: undefined,
  isSending: false,
  failed: false,
  canRetry: false,
  ...fields,
});

describe("toolCallDetail", () => {
  it("says what a call is waiting for or how it ended", () => {
    assert.equal(toolCallDetail(toolCall({ status: "awaiting_approval" }), coreAgentStrings), "Waiting for approval");
    assert.equal(
      toolCallDetail(toolCall({ status: "awaiting_authorization" }), coreAgentStrings),
      "Waiting for you to sign in",
    );
    assert.equal(toolCallDetail(toolCall({ status: "failed" }), coreAgentStrings), "Didn't complete");
    assert.equal(toolCallDetail(toolCall({ status: "cancelled" }), coreAgentStrings), "Cancelled");
  });

  it("says nothing of a running, completed or unknown call without a detail of its own", () => {
    for (const status of ["running", "completed", "queued"]) {
      assert.equal(toolCallDetail(toolCall({ status }), coreAgentStrings), undefined);
    }
    assert.equal(toolCallDetail(toolCall({ status: "running", detail: "Page 2" }), coreAgentStrings), "Page 2");
  });

  it("prefers the call's own detail, and says a declined call was declined", () => {
    assert.equal(toolCallDetail(toolCall({ status: "failed", detail: "No network" }), coreAgentStrings), "No network");
    const declined = toolCall({ status: "cancelled", approval: approval({ decision: "declined" }) });
    assert.equal(toolCallDetail(declined, coreAgentStrings), "Declined");
    assert.equal(toolCallDetail({ ...declined, detail: "Not today" }, coreAgentStrings), "Not today");
  });

  it("says it in an app's own words", () => {
    assert.equal(
      toolCallDetail(toolCall({ status: "failed" }), { ...coreAgentStrings, toolCallFailed: "Ne uspea" }),
      "Ne uspea",
    );
  });
});

describe("useToolCallElapsed", () => {
  afterEach(() => mock.timers.reset());

  it("is the time a finished call took", async () => {
    const view = hooked(useToolCallElapsed, toolCall({ status: "completed", durationMs: 420 }));
    assert.equal(view.current, 420);
    view.rerender(toolCall({ status: "failed", durationMs: 65_000 }));
    assert.equal(view.current, 65_000);
    await view.unmount();
  });

  it("ticks every second while a call runs, and stops at the time it took once it is done", async () => {
    mock.timers.enable({ apis: ["setInterval", "Date"], now: 10_000 });
    const startedAt = Date.now();
    const view = hooked(useToolCallElapsed, toolCall({ status: "running", startedAt }));
    assert.equal(view.current, 0);
    mock.timers.tick(1_000);
    await view.settle((elapsed) => elapsed === 1_000);
    mock.timers.tick(2_000);
    await view.settle((elapsed) => elapsed === 3_000);

    view.rerender(toolCall({ status: "completed", startedAt, durationMs: 3_000 }));
    mock.timers.tick(5_000);
    assert.equal(view.current, 3_000);
    await view.unmount();
  });

  it("is undefined while a call waits for the person, or runs without a known start", async () => {
    mock.timers.enable({ apis: ["setInterval", "Date"], now: 10_000 });
    const startedAt = Date.now();
    const view = hooked(useToolCallElapsed, toolCall({ status: "awaiting_approval", startedAt, durationMs: 3_000 }));
    assert.equal(view.current, undefined);
    view.rerender(toolCall({ status: "awaiting_authorization", startedAt }));
    assert.equal(view.current, undefined);
    view.rerender(toolCall({ status: "running" }));
    assert.equal(view.current, undefined);
    await view.unmount();
  });
});

describe("approvalLines", () => {
  it("writes the agent's reason as a sentence, then what allowing the call shares", () => {
    assert.deepEqual(approvalLines(approval({ reason: "  to book your seat " })), [
      "To book your seat.",
      "Books SKP to AMS on 12 May for €240.",
    ]);
    assert.deepEqual(approvalLines(approval({ reason: "Is this okay?", message: "" })), ["Is this okay?"]);
    assert.deepEqual(approvalLines(approval({ reason: "Checking…", message: "" })), ["Checking…"]);
  });

  it("leaves out a blank reason and an empty message", () => {
    assert.deepEqual(approvalLines(approval({ reason: "   ", message: "" })), []);
    assert.deepEqual(approvalLines(approval()), ["Books SKP to AMS on 12 May for €240."]);
  });
});

describe("toolAuthorizationOutcome", () => {
  it("says nothing while the sign-in is open, then how it ended", () => {
    assert.equal(toolAuthorizationOutcome(signIn(), coreAgentStrings), undefined);
    assert.equal(toolAuthorizationOutcome(signIn({ status: "connected" }), coreAgentStrings), "Connected to Linear");
    assert.equal(toolAuthorizationOutcome(signIn({ status: "declined" }), coreAgentStrings), "Not connected");
    assert.equal(toolAuthorizationOutcome(signIn({ status: "expired" }), coreAgentStrings), "This sign-in has expired.");
    assert.equal(toolAuthorizationOutcome(signIn({ status: "failed" }), coreAgentStrings), "The sign-in didn't complete.");
  });

  it("names the card's title when the router gives no provider, and reads an unknown ending as not completed", () => {
    assert.equal(
      toolAuthorizationOutcome(signIn({ providerName: undefined, status: "connected" }), coreAgentStrings),
      "Connected to Connect Linear",
    );
    assert.equal(toolAuthorizationOutcome(signIn({ status: "revoked" }), coreAgentStrings), "The sign-in didn't complete.");
  });
});

describe("readConnectorSignInResult", () => {
  it("reads only an outcome the router sends, from a return URL", () => {
    assert.deepEqual(readConnectorSignInResult("myapp://x?status=connected&connection_id=conn-1"), {
      connectionId: "conn-1",
      status: "connected",
    });
    assert.deepEqual(readConnectorSignInResult("myapp://x?status=account_mismatch&connection_id=conn-1#frag"), {
      connectionId: "conn-1",
      status: "account_mismatch",
    });
    assert.equal(readConnectorSignInResult("myapp://x?status=maybe&connection_id=conn-1"), null);
    assert.equal(readConnectorSignInResult("myapp://x?status=connected&connection_id=a/b"), null);
    // A value runs to the end of its pair: this id is `abc=def`, which the router never sends.
    assert.equal(readConnectorSignInResult("myapp://x?status=connected&connection_id=abc=def"), null);
    assert.equal(readConnectorSignInResult("myapp://x?status=connected"), null);
    assert.equal(readConnectorSignInResult("myapp://x"), null);
  });

  it("reads only an outcome the router sends, from the return page's query", () => {
    assert.deepEqual(readConnectorSignInResult("?connection_id=conn_1&status=account_mismatch"), {
      connectionId: "conn_1",
      status: "account_mismatch",
    });
    assert.equal(readConnectorSignInResult("?connection_id=conn_1&status=hacked"), null);
    assert.equal(readConnectorSignInResult("?connection_id=../x&status=connected"), null);
    assert.equal(readConnectorSignInResult(""), null);
  });

  // Both views read it with this parser now: React Native's took only a whole URL, the web's only
  // a query, so each rejected what the other is given.
  it("reads a query without its `?`, and a whole URL served over HTTPS", () => {
    assert.deepEqual(readConnectorSignInResult("connection_id=conn_1&status=denied"), {
      connectionId: "conn_1",
      status: "denied",
    });
    assert.deepEqual(readConnectorSignInResult("https://app.example.com/connected?connection_id=conn_1&status=failed"), {
      connectionId: "conn_1",
      status: "failed",
    });
  });

  it("decodes percent-encoding and leaves out a parameter that isn't valid", () => {
    assert.deepEqual(readConnectorSignInResult("?connection_id=conn%2D1&status=connected&bad=%E0%A4%A"), {
      connectionId: "conn-1",
      status: "connected",
    });
  });
});

describe("isConnectorSignInStatus", () => {
  it("accepts only the statuses the router ends a sign-in with", () => {
    for (const status of ["connected", "denied", "failed", "account_mismatch"]) {
      assert.equal(isConnectorSignInStatus(status), true);
    }
    for (const value of ["maybe", "", undefined, null, 1]) {
      assert.equal(isConnectorSignInStatus(value), false);
    }
  });
});

describe("ConnectorSignInError", () => {
  it("says why the sign-in couldn't open, in its own words or the platform's", () => {
    const blocked = new ConnectorSignInError("blocked");
    assert.ok(blocked instanceof Error);
    assert.equal(blocked.name, "ConnectorSignInError");
    assert.equal(blocked.reason, "blocked");
    assert.equal(blocked.message, "The sign-in couldn't be opened (blocked).");

    const failed = new ConnectorSignInError("failed", "No browser");
    assert.equal(failed.reason, "failed");
    assert.equal(failed.message, "No browser");
  });
});
