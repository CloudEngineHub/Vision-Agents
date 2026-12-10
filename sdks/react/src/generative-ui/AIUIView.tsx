import {
  type AIUIDocument,
  AIUIEntranceContext,
  AIUIErrorBoundary,
  type AIUIHost,
  useAIUIHostRefresh,
} from "@stream-io/stream-agents/react";
import type { ReactNode } from "react";

import { AIUIEntrance, AIUIEntranceStage } from "./AIUIEntrance.js";

/**
 * A reply's generated UI as it shows in place of the reply's text: as wide as the reply, coming
 * in as it first shows while the agent writes it. UI that throws while it renders shows nothing,
 * and `onError` is told, such as to have the host show the reply's text. An app's component
 * that throws only leaves itself out.
 */
export const AIUIGenerated = ({
  children,
  isStreaming,
  onError,
}: {
  children: ReactNode;
  isStreaming: boolean;
  onError: (error: unknown) => void;
}) => {
  return (
    <AIUIEntranceStage className="str-agents__ui" isStreaming={isStreaming}>
      <AIUIEntranceContext.Provider value={AIUIEntrance}>
        <AIUIErrorBoundary onError={onError}>{children}</AIUIErrorBoundary>
      </AIUIEntranceContext.Provider>
    </AIUIEntranceStage>
  );
};

export type AIUIViewProps = {
  document: AIUIDocument;
  host: AIUIHost;
  /** The reply the document belongs to. */
  messageId: string;
};

/**
 * One reply's generated UI, for showing replies outside `MessageList`. It shows nothing when
 * none of the host's renderers shows the document, and the reply's text should show instead:
 * `host.content(document, messageId) !== null` tells which, and `host.subscribe` when that may
 * have changed. Give the host the conversation's messages with `host.receive(messages)` as they
 * change. The counterpart of `AIUIView` in StreamChatAI.
 */
export const AIUIView = ({ document, host, messageId }: AIUIViewProps) => {
  useAIUIHostRefresh(host);
  const content = host.content(document, messageId);
  return content === null ? null : (
    <AIUIGenerated
      isStreaming={document.isStreaming}
      onError={(error) => host.fail(messageId, error)}
    >
      {content}
    </AIUIGenerated>
  );
};
