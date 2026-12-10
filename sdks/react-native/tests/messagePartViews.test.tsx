import type { AIToolAuthorization, AIToolCall, ReasoningPart } from "@stream-io/stream-agents/chat";
import type { ToolCallActions } from "@stream-io/stream-agents/react";
import { act, fireEvent, render, screen } from "@testing-library/react-native";
import { ActivityIndicator, I18nManager, StyleSheet, Text } from "react-native";
import type { ReactTestInstance } from "react-test-renderer";

import { AIToolCallPartView } from "../src/message/AIMessagePartView";
import { AIThinkingView, StreamingReasoningView } from "../src/reasoning/StreamingReasoningView";
import { ComponentFactoryProvider } from "../src/session/AgentSessionComponentFactory";
import { AIToolCallView } from "../src/tools/AIToolCallView";
import { ToolApprovalCard } from "../src/tools/ToolApprovalCard";
import { ToolAuthorizationCard } from "../src/tools/ToolAuthorizationCard";
import { ToolCallsPanel } from "../src/tools/ToolCallsPanel";
import { approval, toolCall } from "./fixtures";

afterEach(() => {
  jest.useRealTimers();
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

const disabled = (name: string) => screen.getByRole("button", { name }).props.accessibilityState?.disabled;

describe("AIToolCallView", () => {
  it("names the call by its title", () => {
    render(<AIToolCallView part={toolCall({ title: "Checking the weather" })} />);

    expect(screen.getByText("Checking the weather")).toBeTruthy();
  });

  it.each([
    ["awaiting_approval", "Waiting for approval"],
    ["awaiting_authorization", "Waiting for you to sign in"],
    ["failed", "Didn't complete"],
    ["cancelled", "Cancelled"],
  ] as const)("says what a %s call is waiting for or how it ended", (status, detail) => {
    render(<AIToolCallView part={toolCall({ status })} />);

    expect(screen.getByText(detail)).toBeTruthy();
  });

  it("says nothing under a running or completed call without a detail of its own", () => {
    const { rerender } = render(<AIToolCallView part={toolCall({ status: "running" })} />);
    expect(screen.getAllByText(/./).map((text) => text.props.children)).toEqual(["Searching flights"]);

    rerender(<AIToolCallView part={toolCall({ status: "completed" })} />);
    expect(screen.getAllByText(/./).map((text) => text.props.children)).toEqual(["Searching flights"]);
  });

  it("prefers the call's own detail, and says a declined call was declined", () => {
    const { rerender } = render(<AIToolCallView part={toolCall({ status: "failed", detail: "No network" })} />);
    expect(screen.getByText("No network")).toBeTruthy();
    expect(screen.queryByText("Didn't complete")).toBeNull();

    rerender(<AIToolCallView part={toolCall({ status: "cancelled", approval: approval({ decision: "declined" }) })} />);
    expect(screen.getByText("Declined")).toBeTruthy();

    rerender(<AIToolCallView part={toolCall({ status: "cancelled", authorization: signIn({ status: "declined" }) })} />);
    expect(screen.getByText("Declined")).toBeTruthy();
  });

  it("reads a status it does not know as still running", () => {
    render(<AIToolCallView part={toolCall({ status: "queued" as AIToolCall["status"] })} />);

    expect(screen.UNSAFE_getAllByType(ActivityIndicator)).toHaveLength(1);
  });

  it("shows how long a finished call took, in tenths below a second", () => {
    const { rerender } = render(<AIToolCallView part={toolCall({ status: "completed", durationMs: 420 })} />);
    expect(screen.getByText("0.4s")).toBeTruthy();

    rerender(<AIToolCallView part={toolCall({ status: "completed", durationMs: 65_000 })} />);
    expect(screen.getByText("1m 5s")).toBeTruthy();
  });

  it("ticks while a call runs, shows no time while it waits for the person, and stops once it is done", () => {
    jest.useFakeTimers();
    const startedAt = Date.now();
    const { rerender } = render(<AIToolCallView part={toolCall({ status: "running", startedAt })} />);
    expect(screen.getByText("0s")).toBeTruthy();

    act(() => jest.advanceTimersByTime(3_000));
    expect(screen.getByText("3s")).toBeTruthy();

    rerender(<AIToolCallView part={toolCall({ status: "awaiting_approval", startedAt, durationMs: 3_000 })} />);
    expect(screen.queryByText("3s")).toBeNull();

    rerender(<AIToolCallView part={toolCall({ status: "completed", startedAt, durationMs: 3_000 })} />);
    act(() => jest.advanceTimersByTime(5_000));
    expect(screen.getByText("3s")).toBeTruthy();
  });
});

describe("ToolCallsPanel", () => {
  const expired = toolCall({
    id: "call-2",
    title: "Connect Linear",
    status: "failed",
    authorization: signIn({ url: undefined, status: "expired", canRetry: true }),
  });

  it("shows a row per call, and offers to try again a sign-in that expired", () => {
    const retried: string[] = [];
    render(<ToolCallsPanel onRetryAuthorization={(call) => retried.push(call.id)} toolCalls={[toolCall(), expired]} />);

    expect(screen.getAllByTestId("ai-tool-call")).toHaveLength(2);
    fireEvent.press(screen.getByRole("button", { name: "Try again" }));
    expect(retried).toEqual(["call-2"]);
  });

  it("keeps a sign-in to retry while the rows are hidden, and renders nothing with nothing to show", () => {
    const { rerender } = render(<ToolCallsPanel onRetryAuthorization={() => undefined} showToolCalls={false} toolCalls={[toolCall(), expired]} />);
    expect(screen.getByText("Connect Linear")).toBeTruthy();
    expect(screen.queryByText("Searching flights")).toBeNull();

    rerender(<ToolCallsPanel showToolCalls={false} toolCalls={[toolCall()]} />);
    expect(screen.toJSON()).toBeNull();
  });

  it("offers no retry without a way to retry", () => {
    render(<ToolCallsPanel toolCalls={[expired]} />);

    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });
});

describe("ToolApprovalCard", () => {
  it("asks with the reason as a sentence, then what allowing it shares", () => {
    render(
      <ToolApprovalCard
        approval={approval({ title: "Share your location?", reason: "  to check the local weather ", message: "Only your city is shared." })}
        onDecide={() => undefined}
      />,
    );

    expect(screen.getByText("Share your location?")).toBeTruthy();
    expect(screen.getByText("To check the local weather.")).toBeTruthy();
    expect(screen.getByText("Only your city is shared.")).toBeTruthy();
  });

  it("keeps a reason that already ends a sentence as it is", () => {
    render(<ToolApprovalCard approval={approval({ reason: "Is it raining?", message: "" })} onDecide={() => undefined} />);

    expect(screen.getByText("Is it raining?")).toBeTruthy();
    expect(screen.queryByText("Is it raining?.")).toBeNull();
  });

  it("answers with the agent's own button titles, else Allow and Don't Allow", () => {
    const decisions: boolean[] = [];
    const { rerender } = render(<ToolApprovalCard approval={approval({ allowTitle: "Share" })} onDecide={(allowed) => decisions.push(allowed)} />);
    fireEvent.press(screen.getByRole("button", { name: "Share" }));
    fireEvent.press(screen.getByRole("button", { name: "Don't Allow" }));

    rerender(<ToolApprovalCard approval={approval({ declineTitle: "Keep private" })} onDecide={(allowed) => decisions.push(allowed)} />);
    fireEvent.press(screen.getByRole("button", { name: "Allow" }));
    fireEvent.press(screen.getByRole("button", { name: "Keep private" }));

    expect(decisions).toEqual([true, false, true, false]);
  });

  it("waits while the answer is on its way, and says when it could not be sent, letting the person answer again", () => {
    const decisions: boolean[] = [];
    const { rerender } = render(<ToolApprovalCard approval={approval({ isSending: true })} onDecide={(allowed) => decisions.push(allowed)} />);
    expect(disabled("Allow")).toBe(true);
    expect(disabled("Don't Allow")).toBe(true);
    expect(screen.getByTestId("ai-tool-approval-card").props.accessibilityState).toEqual({ busy: true });
    fireEvent.press(screen.getByRole("button", { name: "Allow" }));
    expect(decisions).toEqual([]);

    rerender(<ToolApprovalCard approval={approval({ failed: true })} onDecide={(allowed) => decisions.push(allowed)} />);
    expect(screen.getByRole("alert").props.children).toBe("Your answer couldn't be sent. Try again.");
    fireEvent.press(screen.getByRole("button", { name: "Allow" }));
    expect(decisions).toEqual([true]);
  });
});

describe("ToolAuthorizationCard", () => {
  const card = (authorization: AIToolAuthorization, answers: string[] = []) => (
    <ToolAuthorizationCard
      authorization={authorization}
      onConnect={() => answers.push("connect")}
      onDecline={() => answers.push("decline")}
    />
  );

  it("asks the person to connect, or not now", () => {
    const answers: string[] = [];
    render(card(signIn(), answers));

    expect(screen.getByText("Connect Linear")).toBeTruthy();
    fireEvent.press(screen.getByRole("button", { name: "Connect" }));
    fireEvent.press(screen.getByRole("button", { name: "Not now" }));
    expect(answers).toEqual(["connect", "decline"]);
  });

  it("uses the router's own button titles", () => {
    render(card(signIn({ connectTitle: "Sign in", declineTitle: "Skip" })));

    expect(screen.getAllByRole("button")).toHaveLength(2);
    expect(screen.getByRole("button", { name: "Sign in" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Skip" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
  });

  it("can't connect before the reply names the page to sign in at", () => {
    const answers: string[] = [];
    render(card(signIn({ url: undefined }), answers));

    expect(disabled("Connect")).toBe(true);
    expect(disabled("Not now")).toBe(false);
    fireEvent.press(screen.getByRole("button", { name: "Connect" }));
    expect(answers).toEqual([]);
  });

  it("says it is connecting while the answer is on its way, and when the sign-in couldn't open", () => {
    const { rerender } = render(card(signIn({ isSending: true })));
    expect(disabled("Connecting…")).toBe(true);
    expect(disabled("Not now")).toBe(true);

    rerender(card(signIn({ failed: true })));
    expect(screen.getByRole("alert").props.children).toBe("The sign-in couldn't be opened. Try again.");
    expect(disabled("Connect")).toBe(false);
  });

  it.each([
    ["connected", "Connected to Linear"],
    ["declined", "Not connected"],
    ["failed", "The sign-in didn't complete."],
    ["expired", "This sign-in has expired."],
    ["revoked", "The sign-in didn't complete."],
  ])("says how a %s sign-in ended, without buttons", (status, outcome) => {
    render(card(signIn({ status })));

    expect(screen.getByText(outcome)).toBeTruthy();
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  });

  it("names the account by the card's title when the router gives no provider name", () => {
    render(card(signIn({ providerName: undefined, title: "GitHub", status: "connected" })));

    expect(screen.getByText("Connected to GitHub")).toBeTruthy();
  });
});

describe("AIToolCallPartView", () => {
  const recorded = () => {
    const answers: string[] = [];
    const actions: ToolCallActions = {
      onDecideTool: (id, allowed) => answers.push(`${id}:${allowed ? "allow" : "decline"}`),
      onConnectTool: (id) => answers.push(`${id}:connect`),
      onDeclineAuthorization: (id) => answers.push(`${id}:not now`),
      onRetryAuthorization: (call) => answers.push(`${call.id}:retry`),
    };
    return { actions, answers };
  };
  const waitingForSignIn = (fields: Partial<AIToolAuthorization> = {}) =>
    toolCall({ id: "call-2", title: "Connect Linear", status: "awaiting_authorization", authorization: signIn(fields) });

  it("asks for the sign-in a call waits for, answering for that call", () => {
    const { actions, answers } = recorded();
    render(<AIToolCallPartView actions={actions} call={waitingForSignIn()} />);

    fireEvent.press(screen.getByRole("button", { name: "Connect" }));
    fireEvent.press(screen.getByRole("button", { name: "Not now" }));
    expect(answers).toEqual(["call-2:connect", "call-2:not now"]);
  });

  it("asks for no sign-in without the page to sign in at, or with nothing to answer it", () => {
    const { actions } = recorded();
    const { rerender } = render(<AIToolCallPartView actions={actions} call={waitingForSignIn({ url: undefined })} />);
    expect(screen.queryByTestId("ai-tool-authorization-card")).toBeNull();

    rerender(<AIToolCallPartView actions={{ ...actions, onConnectTool: undefined }} call={waitingForSignIn()} />);
    expect(screen.queryByTestId("ai-tool-authorization-card")).toBeNull();
  });

  it("hands the sign-in to the ToolAuthorization slot", () => {
    const { actions, answers } = recorded();
    render(
      <ComponentFactoryProvider
        componentFactory={{
          ToolAuthorization: ({ authorization, call, onConnect }) => (
            <Text onPress={onConnect}>{`Sign in to ${authorization.providerName} for ${call.id}`}</Text>
          ),
        }}
      >
        <AIToolCallPartView actions={actions} call={waitingForSignIn()} />
      </ComponentFactoryProvider>,
    );

    fireEvent.press(screen.getByText("Sign in to Linear for call-2"));
    expect(answers).toEqual(["call-2:connect"]);
  });

  it("offers to retry a sign-in that expired in place of its row, even with the rows hidden", () => {
    const { actions, answers } = recorded();
    render(
      <AIToolCallPartView
        actions={actions}
        call={toolCall({ id: "call-2", status: "failed", authorization: signIn({ status: "expired", canRetry: true }) })}
        showToolCalls={false}
      />,
    );

    expect(screen.getAllByTestId("ai-tool-call")).toHaveLength(1);
    fireEvent.press(screen.getByRole("button", { name: "Try again" }));
    expect(answers).toEqual(["call-2:retry"]);
  });

  it("hides a passive row when told, but never the question it asks", () => {
    const { actions } = recorded();
    render(
      <AIToolCallPartView
        actions={actions}
        call={toolCall({ status: "awaiting_approval", approval: approval() })}
        showToolCalls={false}
      />,
    );

    expect(screen.queryByTestId("ai-tool-call")).toBeNull();
    expect(screen.getByText("Book the flight?")).toBeTruthy();
  });
});

describe("StreamingReasoningView", () => {
  const thoughts = "First thought.\n\n## Plan\nSecond thought.";
  // The style a piece of text shows with: nested texts inherit from the texts around them.
  const textStyle = (node: ReactTestInstance) => {
    const styles = [];
    for (let at: ReactTestInstance | null = node; at; at = at.parent) {
      if ((at.type as string) === "Text") styles.unshift(StyleSheet.flatten(at.props.style));
    }
    return Object.assign({}, ...styles);
  };
  const round = (fields: Partial<ReasoningPart> = {}): ReasoningPart => ({
    type: "reasoning",
    id: "r1",
    text: "The whole thought",
    summary: undefined,
    isStreaming: false,
    durationMs: 2_000,
    ...fields,
  });
  const header = (name: RegExp | string = /./) => screen.getByRole("button", { name });
  const expanded = () => header().props.accessibilityState?.expanded;

  it("counts the seconds while thinking, open, then folds when done, saying for how long and in short", () => {
    jest.useFakeTimers();
    const { rerender } = render(<StreamingReasoningView isThinking text={thoughts} />);
    expect(header("Thinking…").props.accessibilityState?.expanded).toBe(true);
    expect(screen.getByText("Second thought.")).toBeTruthy();

    act(() => jest.advanceTimersByTime(7_000));
    expect(header("Thinking… 7s")).toBeTruthy();

    rerender(<StreamingReasoningView duration={12} isThinking={false} summary="Planned the day" text={thoughts} />);
    expect(header("Thought for 12s").props.accessibilityState?.expanded).toBe(false);
    expect(screen.getByText("Planned the day")).toBeTruthy();
  });

  it("opens and folds on the header, hiding the summary while open", () => {
    render(<StreamingReasoningView duration={3} isThinking={false} summary="Checked fares" text={thoughts} />);
    expect(screen.queryByText("Second thought.")).toBeNull();

    fireEvent.press(header());
    expect(expanded()).toBe(true);
    expect(screen.queryByText("Checked fares")).toBeNull();
    expect(screen.getByText("Second thought.")).toBeTruthy();

    fireEvent.press(header());
    expect(expanded()).toBe(false);
    expect(screen.getByText("Checked fares")).toBeTruthy();
  });

  it("keeps the reader's choice to keep it open once the model is done", () => {
    const { rerender } = render(<StreamingReasoningView isThinking={false} text={thoughts} />);
    fireEvent.press(header());

    rerender(<StreamingReasoningView isThinking text={`${thoughts}\n\nMore.`} />);
    rerender(<StreamingReasoningView isThinking={false} text={`${thoughts}\n\nMore.`} />);
    expect(expanded()).toBe(true);
  });

  it("says how long it watched the model think when the reply gives no duration", () => {
    jest.useFakeTimers();
    const { rerender } = render(<StreamingReasoningView isThinking text={thoughts} />);
    act(() => jest.advanceTimersByTime(3_000));

    rerender(<StreamingReasoningView isThinking={false} text={thoughts} />);
    expect(header("Thought for 3s")).toBeTruthy();
  });

  it("shows a heading in the thinking as a bold line, not a heading", () => {
    render(<StreamingReasoningView isThinking text={thoughts} />);

    const plan = textStyle(screen.getByText("Plan"));
    expect(plan.fontWeight).toBe("bold");
    // The panel's size, a little smaller than an answer, not a heading's.
    const body = textStyle(screen.getByText("Second thought."));
    expect(plan.fontSize).toBe(body.fontSize);
    expect(screen.queryByText(/##/)).toBeNull();
  });

  it("shows a round of a reply: its text, and how long it thought", () => {
    render(<StreamingReasoningView initiallyExpanded part={round()} />);

    expect(header("Thought for 2s").props.accessibilityState?.expanded).toBe(true);
    expect(screen.getByText("The whole thought")).toBeTruthy();
  });

  it("prefers the text it is handed over the round's own", () => {
    render(<StreamingReasoningView initiallyExpanded part={round()} text="The live thought" />);

    expect(screen.getByText("The live thought")).toBeTruthy();
    expect(screen.queryByText("The whole thought")).toBeNull();
  });

  it("counts from when the thinking began, not from when it showed", () => {
    render(<StreamingReasoningView isThinking since={Date.now() - 5_000} text="" />);

    expect(header("Thinking… 5s")).toBeTruthy();
  });

  it("says Thought process for a finished round of unknown length", () => {
    render(<StreamingReasoningView part={round({ durationMs: undefined })} />);

    expect(header("Thought process")).toBeTruthy();
  });

  it("shows the footnote only once the reader opens the finished thinking", () => {
    render(<StreamingReasoningView footnote={<Text>Kept for 30 days</Text>} isThinking={false} text={thoughts} />);
    expect(screen.queryByText("Kept for 30 days")).toBeNull();

    fireEvent.press(header());
    expect(screen.getByText("Kept for 30 days")).toBeTruthy();
  });

  it("starts afresh for another round, as when a list reuses the view", () => {
    const { rerender } = render(<StreamingReasoningView part={round({ text: "First", durationMs: 3_000 })} stepKey="m1:r1" />);
    fireEvent.press(header(/Thought for 3s/));
    expect(screen.getByText("First")).toBeTruthy();

    // The same round id in another message is another round: folded until its reader opens it.
    rerender(<StreamingReasoningView part={round({ text: "Second", durationMs: 3_000 })} stepKey="m2:r1" />);
    expect(expanded()).toBe(false);
    expect(screen.queryByText("Second")).toBeNull();

    // While the round stays the same, what its reader chose stays too.
    fireEvent.press(header());
    rerender(<StreamingReasoningView part={round({ text: "Second, longer", durationMs: 3_000 })} stepKey="m2:r1" />);
    expect(screen.getByText("Second, longer")).toBeTruthy();
  });

  it("turns the open chevron the other way in RTL", () => {
    const rotatedBy = (degrees: string) =>
      screen.UNSAFE_root.findAll((node) => JSON.stringify(node.props?.style ?? "").includes(`"rotate":"${degrees}"`)).length > 0;
    const originalIsRTL = I18nManager.isRTL;
    const setRTL = (value: boolean) => Object.defineProperty(I18nManager, "isRTL", { configurable: true, value });
    try {
      setRTL(false);
      const { unmount } = render(<StreamingReasoningView initiallyExpanded text="A thought" />);
      expect(rotatedBy("90deg")).toBe(true);
      unmount();

      setRTL(true);
      render(<StreamingReasoningView initiallyExpanded text="A thought" />);
      expect(rotatedBy("-90deg")).toBe(true);
    } finally {
      setRTL(originalIsRTL);
    }
  });
});

describe("AIThinkingView", () => {
  it("says Thinking… with nothing to open", () => {
    render(<AIThinkingView />);

    expect(screen.getByRole("button", { name: "Thinking…" }).props.accessibilityState?.expanded).toBe(false);
  });

  it("counts afresh for thinking that began later, in the same view", () => {
    const { rerender } = render(<AIThinkingView since={Date.now() - 5000} />);
    const view = screen.getByTestId("ai-reasoning");
    expect(screen.getByRole("button", { name: "Thinking… 5s" })).toBeTruthy();

    rerender(<AIThinkingView since={Date.now()} />);
    expect(screen.getByTestId("ai-reasoning")).toBe(view);
    expect(screen.getByRole("button", { name: "Thinking…" })).toBeTruthy();
  });
});
