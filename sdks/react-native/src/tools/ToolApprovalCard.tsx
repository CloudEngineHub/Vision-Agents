import type { AIToolApproval } from "@stream-io/stream-agents/chat";
import { approvalLines } from "@stream-io/stream-agents/react";

import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { ToolCard, ToolCardButton } from "./ToolCard";

export type ToolApprovalCardProps = {
  readonly approval: AIToolApproval;
  /** Called with the person's answer. */
  readonly onDecide: (allowed: boolean) => void;
};

/**
 * Asks the person a tool call's question, such as "Share your location?", with the agent's reason
 * and what allowing it shares, and an Allow and a Don't Allow button. The buttons wait while the
 * answer is on its way (`isSending`), and one that could not be sent (`failed`) can be given again.
 */
export const ToolApprovalCard = ({ approval, onDecide }: ToolApprovalCardProps) => {
  const strings = useAgentStrings();
  const card = useAgentTheme().messageParts?.approvalCard;
  const busy = approval.isSending;
  const decide = (allowed: boolean) => {
    if (!busy) {
      onDecide(allowed);
    }
  };
  return (
    <ToolCard
      actions={
        <>
          <ToolCardButton
            disabled={busy}
            label={approval.allowTitle ?? strings.allow}
            onPress={() => decide(true)}
            primary
            style={card?.allowButton}
            textStyle={card?.allowButtonText}
          />
          <ToolCardButton
            disabled={busy}
            label={approval.declineTitle ?? strings.dontAllow}
            onPress={() => decide(false)}
            style={card?.declineButton}
            textStyle={card?.declineButtonText}
          />
        </>
      }
      busy={busy}
      failure={approval.failed ? strings.answerNotSent : undefined}
      lines={approvalLines(approval)}
      style={card}
      testID="ai-tool-approval-card"
      title={approval.title}
    />
  );
};
