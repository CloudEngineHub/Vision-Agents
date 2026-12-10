import { nested, text, type Frame } from "./socket.js";
import type { Participant } from "./session.js";

/** Interactive UI streamed alongside an agent turn. */
export interface TurnUI {
  readonly format: string;
  readonly version?: string;
  readonly status: "streaming" | "complete";
  /**
   * The UI to show. While OpenUI streams, that is its finished statements only: the one no
   * newline has ended yet is held back, so a card grows a statement at a time rather than
   * reflowing with every delta (a gauge reading 8 before 86). Empty until one is finished.
   */
  readonly content: string;
}

/** Provider recognition finality for a transcript update. */
export type TranscriptFinality = "provisional" | "final" | "unspecified";

/** Completeness of transcript capture for a segment. */
export type TranscriptCaptureStatus = "complete_so_far" | "gap_detected" | "incomplete";

/** One line of a conversation. */
export interface Turn {
  /** The router's turn id for an agent turn, and one of our own for a participant's. */
  readonly id: string;
  /** Who said it: a person, on the call or typing, or the agent. */
  readonly speaker: "participant" | "agent";
  /** The person, when the router said who. Never set on the agent's turns. */
  readonly participant?: Participant;
  /** What was said. The agent's turn in flight grows as its deltas arrive. */
  readonly text: string;
  /**
   * True while a participant turn is still being spoken or transcribed (`speech_started` /
   * `hearing`). Absent once settled by `heard`.
   */
  readonly interim?: boolean;
  /** Stable router line id tying `speech_started`, `hearing`, `heard`, and `inReplyTo` together. */
  readonly lineId?: string;
  /** Monotonic revision within `lineId` or `id`, when reported by the router. */
  readonly revision?: number;
  /** Provider recognition finality, distinct from application turn closure. */
  readonly providerFinality?: TranscriptFinality;
  /** Capture completeness status, surfacing gaps or incomplete drain. */
  readonly captureStatus?: TranscriptCaptureStatus;
  /** The participant `lineId` that this agent turn answers, when known. */
  readonly inReplyTo?: string;
  /** Interactive UI generated for an agent turn, streaming in and then complete. */
  readonly ui?: TurnUI;
  /**
   * What the agent did on its way to the turn's text, in order: each round of the model's
   * thinking on a written reply, and each tool it called. Never set on a participant's turn.
   */
  readonly steps?: readonly TurnStep[];
  /**
   * Set once the agent is done with the turn: it answered with no tools or work left to come,
   * or it was interrupted. A turn whose tools are still running is not. Never set on a
   * participant's turn.
   */
  readonly done?: boolean;
  /** When the turn began, in milliseconds since the epoch. */
  readonly at: number;
}

/** A round of the model's thinking in an agent turn, which is read, never spoken. */
export interface ReasoningStep {
  readonly kind: "reasoning";
  /** `r1`, `r2` and on, in the order the turn thought. */
  readonly id: string;
  /** `streaming` while the model thinks, `completed` once it writes, calls a tool or finishes. */
  readonly status: "streaming" | "completed";
  /** The thinking so far. */
  readonly text: string;
  /**
   * When the model began on it, in milliseconds since the epoch: when it was asked, or took the
   * reply up again after writing or a tool, as a kept reply's step is timed.
   */
  readonly at: number;
  /** How long the model thought, in milliseconds, once it is completed. */
  readonly durationMs?: number;
}

/**
 * A tool call in an agent turn: only which call, since what was called and how it is going is
 * the call's own record, `SessionState.toolCalls.get(id)`.
 */
export interface ToolCallStep {
  readonly kind: "tool_call";
  /** The call's id, which `session.decide` answers it by while it waits in `approvals`. */
  readonly id: string;
}

/** One thing the agent did in a turn. More kinds can be added in a minor release. */
export type TurnStep = ReasoningStep | ToolCallStep;

/** @internal The person a frame says spoke, when it says who. */
export function participantOf(frame: Frame): Participant | undefined {
  const who = nested(frame, "participant");
  return who
    ? Object.freeze({ id: text(who, "id"), userId: text(who, "user_id"), name: text(who, "name") })
    : undefined;
}
