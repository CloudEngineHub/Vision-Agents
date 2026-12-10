import { type AIMessage, AgentSessionState, type ThinkingStatus } from "@stream-io/stream-agents/chat";
import { render, fireEvent, screen, within } from "@testing-library/react-native";

import { MessageComposerState } from "../src/composer/MessageComposerState";
import { AIReplyActionsView } from "../src/message/AIReplyActionsView";
import type { BranchSwitch, UserMessageParams } from "../src/session/AgentSessionComponentFactory";
import { MessageList, type MessageListProps } from "../src/session/MessageList";
import { renderList, reply, update, user } from "./list";

const THINKING: ThinkingStatus = { kind: "thinking", label: undefined };
const IDLE: ThinkingStatus = { kind: "idle" };

const preview = (messages: readonly AIMessage[], status: ThinkingStatus = IDLE) =>
  AgentSessionState.preview({ messages, reply: null, status });

const show = (state: AgentSessionState, props: Partial<MessageListProps> = {}) =>
  renderList(<MessageList componentFactory={{ ReplyActions: AIReplyActionsView }} state={state} {...props} />);

const question = user("u1", "Name a colour");

/** The `index`th of reply a1's three versions. Each version of a reply is a message of its own. */
const version = (index: number, text: string) => reply(`a1-${index}`, text, { branch: { count: 3, index, of: "reply" } });
const versions = [version(1, "Red"), version(2, "Green"), version(3, "Blue")];

/**
 * A session that keeps reply a1's versions and shows another when asked, as the chat's does. The
 * preview has no versions to switch to.
 */
const withVersions = (start: number) => {
  const state = preview([question, versions[start - 1]!]);
  state.switchBranch = (message, to) => {
    const index = message.branch!.index + (to === "next" ? 1 : -1);
    state.state.partialNext({ messages: [question, versions[index - 1]!] });
  };
  return state;
};

const toolbar = () => screen.getByTestId("ai-reply-actions");
const arrow = (name: "Previous version" | "Next version", within_ = toolbar()) =>
  within(within_).getByRole("button", { name });
const isDisabled = (button: ReturnType<typeof arrow>) => !!button.props.accessibilityState?.disabled;

describe("AIReplyActionsView branch", () => {
  it("shows the switcher under a reply with nothing else to offer, the only way back to the others", () => {
    const branch: BranchSwitch = { count: 2, index: 1, onNext: () => undefined, onPrevious: undefined };
    render(
      <AIReplyActionsView
        actions={{ branch, onRate: undefined, onRegenerate: undefined, rating: undefined }}
        isLatestReply
        message={reply("a1", "")}
        text=""
      />,
    );
    expect(within(toolbar()).getByLabelText("Version 1 of 2")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Copy" })).toBeNull();
  });
});

describe("MessageList branches", () => {
  it("shows the switcher of each message with several versions: a question's on it, a reply's in its actions", async () => {
    await show(
      preview([
        user("u1", "Hi"),
        reply("a1", "Hello", { branch: { count: 3, index: 2, of: "reply" } }),
        user("u2", "Plan my day", { branch: { count: 2, index: 2, of: "question" } }),
        reply("a2", "Sure"),
      ]),
    );
    const questions = screen.getAllByTestId("ai-user-message");
    const edited = questions.find((row) => within(row).queryByText("Plan my day"))!;
    expect(within(edited).getByLabelText("Version 2 of 2")).toBeTruthy();
    // The reply's versions show with its actions, not on the question it answers.
    const first = questions.find((row) => within(row).queryByText("Hi"))!;
    expect(within(first).queryByTestId("ai-branch-switcher")).toBeNull();
    const switchers = screen.getAllByTestId("ai-branch-switcher").map((node) => node.props.accessibilityLabel);
    expect(switchers.sort()).toEqual(["Version 2 of 2", "Version 2 of 3"]);
  });

  it("switches between a reply's versions, each arrow disabled at its end", async () => {
    await show(withVersions(2));
    expect(screen.getByText("Green")).toBeTruthy();

    fireEvent.press(arrow("Previous version"));
    await update(() => undefined);
    expect(screen.getByText("Red")).toBeTruthy();
    expect(within(toolbar()).getByLabelText("Version 1 of 3")).toBeTruthy();
    expect(isDisabled(arrow("Previous version"))).toBe(true);

    fireEvent.press(arrow("Next version"));
    await update(() => undefined);
    fireEvent.press(arrow("Next version"));
    await update(() => undefined);
    expect(screen.getByText("Blue")).toBeTruthy();
    expect(isDisabled(arrow("Next version"))).toBe(true);
    expect(isDisabled(arrow("Previous version"))).toBe(false);
  });

  it("disables the arrows while the agent answers, and while another version is on its way", async () => {
    const state = preview([
      user("u1", "Plan my day", { branch: { count: 2, index: 1, of: "question" } }),
      reply("a1", "Sure", { branch: { count: 3, index: 2, of: "reply" } }),
    ]);
    await show(state);
    const arrows = () =>
      [...screen.getAllByRole("button", { name: "Previous version" }), ...screen.getAllByRole("button", { name: "Next version" })]
        .map(isDisabled);
    // The question's next, and both of the reply's: only the question's previous is at its end.
    expect(arrows().filter((disabled) => !disabled)).toHaveLength(3);

    await update(() => state.state.partialNext({ status: THINKING }));
    expect(arrows()).toEqual([true, true, true, true]);

    await update(() => state.state.partialNext({ isSwitchingBranch: true, status: IDLE }));
    expect(arrows()).toEqual([true, true, true, true]);

    await update(() => state.state.partialNext({ isSwitchingBranch: false }));
    expect(arrows().filter((disabled) => !disabled)).toHaveLength(3);
  });

  it("leaves out writing again and editing only the message whose version is on its way", async () => {
    const state = preview([
      user("u1", "Hi"),
      reply("a1", "Hello", { branch: { count: 3, index: 2, of: "reply" } }),
      user("u2", "Plan my day"),
      reply("a2", "Sure"),
    ]);
    let switching: string | undefined;
    // As the session does: what is switching can't be answered again; everything else still can.
    state.canRegenerate = (message) => message.id !== switching;
    state.canEdit = (message) => message.id !== switching;
    await show(state, { actions: ["edit", "regenerate"], composerState: new MessageComposerState() });
    expect(screen.getAllByRole("button", { name: "Regenerate" })).toHaveLength(2);
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(2);

    switching = "a1";
    await update(() => state.state.partialNext({ isSwitchingBranch: true }));
    const regenerates = screen.getAllByRole("button", { name: "Regenerate" });
    expect(regenerates).toHaveLength(1);
    const latest = screen.getAllByTestId("ai-reply-actions").find((row) => within(row).queryByLabelText("Regenerate"));
    expect(within(latest!).queryByTestId("ai-branch-switcher")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(2);
    expect(isDisabled(arrow("Next version", screen.getByTestId("ai-branch-switcher")))).toBe(true);
  });

  it("keeps a version the agent couldn't write, with its switcher to the others", async () => {
    await show(preview([question, reply("a1", "", { branch: { count: 2, index: 1, of: "reply" } })]));
    expect(within(toolbar()).getByLabelText("Version 1 of 2")).toBeTruthy();
    expect(isDisabled(arrow("Next version"))).toBe(false);
    expect(screen.queryByRole("button", { name: "Copy" })).toBeNull();
  });

  it("shows no actions under a reply with nothing in it and one version", async () => {
    const state = preview([question, reply("a1", "")]);
    // A session that would write it again: still nothing to put the action under.
    state.canRegenerate = () => true;
    await show(state, { actions: ["regenerate"] });
    expect(screen.queryByTestId("ai-reply-actions")).toBeNull();
  });

  it("hands a custom UserMessage the question's versions, and no reply's", async () => {
    const shown = new Map<string, BranchSwitch | undefined>();
    const UserMessage = ({ branch, text }: UserMessageParams) => {
      shown.set(text, branch);
      return null;
    };
    await show(
      preview([
        user("u1", "Hi", { branch: { count: 2, index: 1, of: "reply" } }),
        reply("a1", "Hello"),
        user("u2", "Plan my day", { branch: { count: 2, index: 1, of: "question" } }),
        reply("a2", "Sure"),
      ]),
      { componentFactory: { ReplyActions: AIReplyActionsView, UserMessage } },
    );
    expect(shown.get("Plan my day")).toMatchObject({ count: 2, index: 1, onPrevious: undefined });
    expect(shown.get("Plan my day")?.onNext).toBeInstanceOf(Function);
    // u1's versions are its reply's: the question doesn't switch with them.
    expect(shown.has("Hi")).toBe(true);
    expect(shown.get("Hi")).toBeUndefined();
  });
});
