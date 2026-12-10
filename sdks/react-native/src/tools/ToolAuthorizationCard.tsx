import type { AIToolAuthorization } from "@stream-io/stream-agents/chat";
import { toolAuthorizationOutcome } from "@stream-io/stream-agents/react";

import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { ToolCard, ToolCardButton } from "./ToolCard";

export type ToolAuthorizationCardProps = {
  readonly authorization: AIToolAuthorization;
  readonly onConnect: () => void;
  readonly onDecline: () => void;
};

/**
 * Asks the person to sign in at the provider a connector's call needs, such as "Connect Linear",
 * with a Connect and a Not now button. Once the sign-in is over it says how it ended (connected,
 * declined, expired or failed).
 */
export const ToolAuthorizationCard = ({ authorization, onConnect, onDecline }: ToolAuthorizationCardProps) => {
  const strings = useAgentStrings();
  const card = useAgentTheme().messageParts?.authorizationCard;
  const busy = authorization.isSending;
  return (
    <ToolCard
      actions={
        authorization.status === undefined ? (
          <>
            <ToolCardButton
              disabled={busy || !authorization.url}
              label={busy ? strings.connectingAccount : (authorization.connectTitle ?? strings.connect)}
              onPress={onConnect}
              primary
              style={card?.connectButton}
              textStyle={card?.connectButtonText}
            />
            <ToolCardButton
              disabled={busy}
              label={authorization.declineTitle ?? strings.notNow}
              onPress={onDecline}
              style={card?.declineButton}
              textStyle={card?.declineButtonText}
            />
          </>
        ) : null
      }
      busy={busy}
      failure={authorization.failed ? strings.signInCouldntOpen : undefined}
      lines={authorization.message ? [authorization.message] : []}
      outcome={toolAuthorizationOutcome(authorization, strings)}
      style={card}
      testID="ai-tool-authorization-card"
      title={authorization.title}
    />
  );
};
