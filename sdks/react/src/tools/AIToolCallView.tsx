import type { AIToolCall } from "@stream-io/stream-agents/chat";
import {
  formatCallDuration,
  isToolCallFinished,
  isToolCallWaiting,
  toolCallDetail,
  useToolCallElapsed,
} from "@stream-io/stream-agents/react";

import {
  IconAIHandRaised,
  IconAIKey,
  IconCheckmark,
  IconExclamationCircleFill,
  IconLoading,
  IconMinusCircle,
} from "../icons.js";
import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";

// A status this package doesn't know reads as still running.
const StatusIcon = ({ call }: { call: AIToolCall }) => {
  switch (call.status) {
    case "awaiting_approval":
      return <IconAIHandRaised />;
    case "awaiting_authorization":
      return <IconAIKey />;
    case "completed":
      return <IconCheckmark />;
    case "failed":
      return <IconExclamationCircleFill />;
    case "cancelled":
      return <IconMinusCircle />;
    default:
      return <IconLoading />;
  }
};

export type AIToolCallViewProps = {
  readonly part: AIToolCall;
  readonly className?: string | undefined;
};

/**
 * One tool call: what it does, how it is going, and how long it ran, ticking while it runs and
 * fixed once it is done.
 */
export const AIToolCallView = ({ className, part }: AIToolCallViewProps) => {
  const strings = useAgentStrings();
  const finished = isToolCallFinished(part);
  const waiting = isToolCallWaiting(part);
  const running = !finished && !waiting;
  const elapsedMs = useToolCallElapsed(part);
  const detail = toolCallDetail(part, strings);
  return (
    <div
      className={cx("str-agents__tool-call", `str-agents__tool-call--${running ? "running" : part.status}`, className)}
      data-status={part.status}
    >
      <span
        className={cx(
          "str-agents__tool-call__icon",
          waiting && "str-agents__shimmer",
          running && "str-agents__tool-call__icon--spinning",
        )}
      >
        <StatusIcon call={part} />
      </span>
      <span className="str-agents__tool-call__text">
        <span className="str-agents__tool-call__title">{part.title}</span>
        {detail && <span className="str-agents__tool-call__detail">{detail}</span>}
      </span>
      {elapsedMs !== undefined && (
        <span className="str-agents__tool-call__duration">{formatCallDuration(elapsedMs / 1000)}</span>
      )}
    </div>
  );
};
