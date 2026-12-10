import { useRef } from "react";

import type { AgentSessionState, AgentSessionStateValue } from "../../agent-session-state.js";
import type { ImageSource } from "../../responses.js";
import { isAnswering } from "../internal/status.js";
import type { MessageComposerState } from "./state.js";

/** The part of a conversation's state a composer follows: whether the agent is answering. */
export const statusShown = ({ status }: AgentSessionStateValue) => ({ status });

/**
 * What a `MessageComposer`'s send button and Enter do: ask what the person wrote, trimmed, with
 * the pictures `toImages` makes of the photos they picked and the reasoning effort of the way to
 * ask they chose; or, while they edit a question, save the edit. Nothing is sent while `disabled`,
 * while the agent answers (the send button stops it meanwhile), or while the composer is blank.
 *
 * Photos are read before they are sent, so the draft stays, and no second send starts, until
 * then. What is taken out of the composer is only what was sent: what the person writes or picks
 * while the photos are read stays for their next question. Nothing that could be read is not
 * sent, and the draft stays for the person to change.
 */
export function useComposerSend<A extends { id: string }>(
  state: AgentSessionState,
  composer: MessageComposerState<A>,
  toImages: (attachments: readonly A[]) => Promise<ImageSource[]>,
  disabled = false,
): () => void {
  const converting = useRef(false);
  return () => {
    if (disabled || converting.current || isAnswering(state.state.getLatestValue().status)) {
      return;
    }
    const { attachments, editing, selectedChatOption, text } = composer.getSnapshot();
    const trimmed = text.trim();
    if (editing) {
      if (trimmed) {
        composer.clearAfterSending();
        editing.onSave(trimmed);
      }
      return;
    }
    if (!trimmed && !attachments.length) {
      return;
    }
    const reasoningEffort = selectedChatOption?.reasoningEffort;
    if (!attachments.length) {
      composer.clearAfterSending();
      state.createResponse(trimmed, { reasoningEffort });
      return;
    }
    converting.current = true;
    void toImages(attachments)
      .then((images) => {
        if (trimmed || images.length) {
          composer.clearSent({ attachments, text });
          state.createResponse(trimmed, { images, reasoningEffort });
        }
      })
      .finally(() => {
        converting.current = false;
      });
  };
}
