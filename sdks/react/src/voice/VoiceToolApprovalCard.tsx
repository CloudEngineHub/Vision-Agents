import { voiceToolApprovalOf } from "@stream-io/stream-agents/react";
import type { VoiceToolApproval } from "@stream-io/stream-agents/video";

import { cx } from "../internal/utils.js";
import { ToolApprovalCard } from "../tools/ToolApprovalCard.js";

export type VoiceToolApprovalCardProps = {
  /** What a tool asks before it runs, and how the answer is getting on: `voice.state`'s `pendingApproval`. */
  readonly approval: VoiceToolApproval;
  /** Answers it, such as `voice.decideTool(approval.request.id, allowed)`. */
  readonly onDecide: (allowed: boolean) => void;
  readonly className?: string | undefined;
};

/**
 * A tool's question, asked over the call: the tool runs only once it is allowed. The counterpart
 * of iOS's `VoiceToolApprovalCard`.
 */
export const VoiceToolApprovalCard = ({ approval, className, onDecide }: VoiceToolApprovalCardProps) => (
  <ToolApprovalCard
    approval={voiceToolApprovalOf(approval)}
    className={cx("str-agents__voice-tool-approval", className)}
    onDecide={onDecide}
  />
);
