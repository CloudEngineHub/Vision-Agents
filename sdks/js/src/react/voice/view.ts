import { useEffect, useMemo, useRef } from "react";

import type { AIToolApproval, AIToolCall } from "../../agent-session-state.js";
import type { VoicePhase } from "../../voice-presence.js";

/**
 * What a `VoiceView` reads from `voice.state`, as `VoiceStateValue` has it. `call` is for a view
 * that plays the agent from it, as the web's does; one that plays it otherwise need not have it.
 */
type VoiceShown = {
  readonly phase: VoicePhase;
  readonly canStart: boolean;
  readonly caption: unknown;
  readonly error: unknown;
  readonly isActive: boolean;
  readonly isCallJoined: boolean;
  readonly isMuted: boolean;
  readonly pendingApproval: unknown;
  readonly toolCalls: readonly AIToolCall[];
  readonly call?: unknown;
};

/**
 * The part of `voice.state` a `VoiceView` shows, the selector it reads the store with:
 * `useStateStore(voice.state, shownOf)`. The view renders again only as one of these changes.
 */
export function shownOf<V extends VoiceShown>({
  call,
  canStart,
  caption,
  error,
  isActive,
  isCallJoined,
  isMuted,
  pendingApproval,
  phase,
  toolCalls,
}: V): Pick<V, keyof VoiceShown> {
  return { call, canStart, caption, error, isActive, isCallJoined, isMuted, pendingApproval, phase, toolCalls };
}

/**
 * Starts the call once, as the view shows with `autoStart` (or as `autoStart` first turns on),
 * and never again for the life of the view. `voice` is the `VoiceState`, or the view's own start,
 * such as one that asks for the microphone first.
 */
export function useAutoStartOnce(voice: { start(): unknown }, autoStart: boolean): void {
  const started = useRef(false);
  useEffect(() => {
    if (autoStart && !started.current) {
      started.current = true;
      void voice.start();
    }
    // Once, as the view shows.
  }, [autoStart]);
}

/** The views of a `VoiceView`: `defaults`, with the slots `viewFactory` changes. */
export function useVoiceViewFactory<F extends object>(defaults: F, viewFactory: Partial<F> | undefined): F {
  return useMemo(() => (viewFactory ? { ...defaults, ...viewFactory } : defaults), [defaults, viewFactory]);
}

/**
 * A tool's question asked over a call, as the chat's approval card shows it: `voice.state`'s
 * `pendingApproval`. Nobody has answered it yet, since it waits for the person.
 */
export function voiceToolApprovalOf(approval: {
  readonly request: {
    readonly id: string;
    readonly reason: string;
    readonly approval: {
      readonly title: string;
      readonly message?: string | undefined;
      readonly allowTitle?: string | undefined;
      readonly declineTitle?: string | undefined;
    };
  };
  readonly isSending: boolean;
  readonly failed: boolean;
}): AIToolApproval {
  const { request, isSending, failed } = approval;
  return {
    id: request.id,
    title: request.approval.title,
    message: request.approval.message ?? "",
    reason: request.reason || undefined,
    allowTitle: request.approval.allowTitle,
    declineTitle: request.approval.declineTitle,
    decision: undefined,
    isSending,
    failed,
  };
}
