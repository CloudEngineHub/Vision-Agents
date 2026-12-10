import type { AIToolApproval } from "@stream-io/stream-agents/chat";
import { approvalLines } from "@stream-io/stream-agents/react";

import { IconLoading } from "../icons.js";
import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";

export type ToolApprovalCardProps = {
  readonly approval: AIToolApproval;
  /** Called with the person's answer. */
  readonly onDecide: (allowed: boolean) => void;
  readonly className?: string | undefined;
};

/**
 * Asks the person a tool call's question, such as "Share your location?", with the agent's reason
 * and what allowing it shares, and an Allow and a Don't Allow button. The buttons wait while the
 * answer is on its way (`isSending`), and one that could not be sent (`failed`) can be given again.
 */
export const ToolApprovalCard = ({ approval, className, onDecide }: ToolApprovalCardProps) => {
  const strings = useAgentStrings();
  return (
    <div aria-busy={approval.isSending} className={cx("str-agents__tool-approval-card", className)} role="group">
      <div className="str-agents__tool-approval-card__text">
        <div className="str-agents__tool-approval-card__title">{approval.title}</div>
        {approvalLines(approval).map((line) => (
          <div className="str-agents__tool-approval-card__message" key={line}>
            {line}
          </div>
        ))}
      </div>
      <div className="str-agents__tool-approval-card__actions">
        <button
          className="str-agents__button str-agents__button--primary"
          disabled={approval.isSending}
          onClick={() => onDecide(true)}
          type="button"
        >
          {approval.allowTitle ?? strings.allow}
        </button>
        <button
          className="str-agents__button str-agents__button--secondary"
          disabled={approval.isSending}
          onClick={() => onDecide(false)}
          type="button"
        >
          {approval.declineTitle ?? strings.dontAllow}
        </button>
        {approval.isSending && (
          <span className="str-agents__spinner">
            <IconLoading />
          </span>
        )}
      </div>
      {approval.failed && (
        <div className="str-agents__tool-approval-card__failure" role="alert">
          {strings.answerNotSent}
        </div>
      )}
    </div>
  );
};
