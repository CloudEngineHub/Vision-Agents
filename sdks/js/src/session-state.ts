import type { Schemas } from "./client.js";
import { mergeOpenUIStatements, type OpenUIKeep, splitOpenUIStatements } from "./openui-program.js";
import {
  participantOf,
  type ReasoningStep,
  type ToolCallStep,
  type TranscriptCaptureStatus,
  type TranscriptFinality,
  type Turn,
  type TurnStep,
  type TurnUI,
} from "./conversation.js";
import type { ConnectionState } from "./reconnect.js";
import { randomUUID } from "./responses.js";
import type { Participant, ToolApprovalRequest } from "./session.js";
import { flag, number, text, type Frame } from "./socket.js";
import type { SpeechSnapshot } from "./speech.js";
import type { AgentFailure, SessionActivity, SessionState, ToolCall } from "./state-types.js";
import { toolCallStateOf } from "./tool-calls.js";

/**
 * Something that moves a session's state: a frame off its socket, or one of the few things that
 * happen on this side of it.
 *
 * - `frame`: one frame, as the socket read it.
 * - `said`: what the caller typed, shown before the router has confirmed hearing it, under an
 *   id of the caller's choosing; `unsaid` takes it back out, for a question that could not be asked.
 * - `connection`: where the socket is now. `disconnected` is the end: nothing is in flight after it.
 * - `resumed`: the socket came back. Not `complete`, some of what happened while it was away
 *   is gone, so what was in flight is no longer waited for.
 * - `session`: the session as the router last described it, which also says whether the agent
 *   is on its call.
 * - `approvals`: the calls waiting for the person, as the session now holds them.
 * - `speech`: where the agent's voice is, as the speech clock has it.
 */
export type SessionInput =
  | { readonly type: "frame"; readonly frame: Frame }
  | { readonly type: "said"; readonly id: string; readonly text: string }
  | { readonly type: "unsaid"; readonly id: string }
  | { readonly type: "connection"; readonly connection: ConnectionState }
  | { readonly type: "resumed"; readonly complete: boolean }
  | {
      readonly type: "session";
      readonly session: Schemas["Session"];
      /** Asked before the socket last said whether the agent is on the call, which then stands. */
      readonly keepOnCall?: boolean;
    }
  | { readonly type: "approvals"; readonly approvals: readonly ToolApprovalRequest[] }
  | { readonly type: "speech"; readonly speech: SpeechSnapshot | undefined; readonly awaiting: boolean };

/** How a fold starts, and where it gets what a frame does not carry. */
export interface SessionFoldOptions {
  /** The session as it was opened. */
  session: Schemas["Session"];
  /** Where its socket is to begin with. */
  connection: ConnectionState;
  /** Names a participant's turn the router gave no id. Random by default. */
  newId?: () => string;
}

/** A background task a skill is thinking on. */
interface Task {
  readonly id: string;
  readonly skill: string;
}

/** What a turn's UI was written to. */
interface PendingUI {
  readonly format: string;
  readonly version: string;
  readonly mode: string;
  readonly raw: string;
}

/** The failures of a reply being written, which end it. A call's speech failures are not these. */
const REPLY_FAILURES: ReadonlySet<string> = new Set(["llm", ""]);

/**
 * The codes of a reply the prompt injection screen held back: refused, or not checked in time
 * under a policy that fails closed. The router drops either from the kept conversation.
 */
const WITHHELD: ReadonlySet<string> = new Set(["prompt_injection", "prompt_injection_unchecked"]);

const NO_SKILLS: readonly string[] = Object.freeze([]);
const ACTIVITIES = {
  idle: Object.freeze({ kind: "idle", skills: NO_SKILLS }),
  listening: Object.freeze({ kind: "listening", skills: NO_SKILLS }),
  responding: Object.freeze({ kind: "responding", skills: NO_SKILLS }),
} satisfies Record<string, SessionActivity>;

/**
 * A session's state, folded from everything that moves it: `apply` takes one input, and `state`
 * is what a session publishes afterwards. The same object until something in it changed, and
 * each field the same until that field did.
 *
 * It notifies nobody and reads no clock or socket: the session does those, and publishes `state`
 * once per input, so nobody ever sees one part of a frame without the rest.
 *
 * @internal
 */
export class SessionFold {
  private current: SessionState;
  private readonly newId: () => string;
  /** What each turn's UI block has written so far, unmerged, until the turn's UI is settled. */
  private readonly uiRawByTurn = new Map<string, PendingUI>();
  /** When the model last took each turn in flight up again, which a round of thinking is timed from. */
  private readonly resumedAt = new Map<string, number>();
  /** The agent turns with UI that were interrupted: the router never merges a patch onto theirs. */
  private readonly cut = new Set<string>();
  /**
   * When `speech_started` anchored a participant `line_id` before any text arrived, so an
   * incoming `hearing` or async `heard` keeps the original onset timestamp without leaving
   * empty placeholder turns in `state.turns`. Bounded to recent utterances.
   */
  private readonly anchored = new Map<string, { readonly at: number; readonly participant: Participant | undefined }>();
  /**
   * What the caller typed that the router has not yet said it heard, by turn id. One the router
   * answers without hearing it back, as a text session does, is heard by then.
   */
  private readonly unconfirmed = new Set<string>();
  /**
   * The words of the typed questions heard back whose `responding` has not come yet. On a call
   * the router hears a typed question back before it answers it, so that `responding` is not
   * another question of the same words being answered unheard.
   */
  private echoed: readonly string[] = [];
  /**
   * The lines the agent said as written (`said`), by turn id, until any of them is heard: an
   * `interrupted` before then means the caller heard none of it.
   */
  private readonly unspoken = new Set<string>();
  /** The calls the router has described with a `tool_call.*` frame, which then has the last word. */
  private readonly described = new Set<string>();
  /**
   * When each call this side heard begin arrived, on this device's clock: what a call ended by
   * `tool_ran` is timed from. The router's `started_at` is another machine's clock.
   */
  private readonly calledAt = new Map<string, number>();
  /** The replies that ended with tools or work still to come, open until a turn carries each on. */
  private readonly owed = new Set<string>();
  /** The skills thinking, by the task each was given. */
  private tasks: readonly Task[] = [];
  /** Somebody is talking and being transcribed. */
  private hearing = false;

  constructor(options: SessionFoldOptions) {
    this.newId = options.newId ?? randomUUID;
    this.current = Object.freeze({
      session: options.session,
      connection: options.connection,
      turns: Object.freeze([]),
      toolCalls: new Map(),
      approvals: Object.freeze([]),
      activity: ACTIVITIES.idle,
      failure: undefined,
      isOnCall: Boolean(options.session.call_id),
      speech: undefined,
      isAwaitingSpeech: false,
    });
  }

  /** The state as the inputs so far leave it. */
  get state(): SessionState {
    return this.current;
  }

  /** Folds one input in. Whatever has no bearing on the state leaves it the object it was. */
  apply(input: SessionInput, now = Date.now()): void {
    switch (input.type) {
      case "frame":
        this.frame(input.frame, now);
        break;
      case "said": {
        this.unconfirmed.add(input.id);
        this.turns([...this.current.turns, participantTurn(input.id, input.text, undefined, now)]);
        // A new question is the person trying again: what failed before is no longer the news.
        if (this.current.failure) {
          this.change({ failure: undefined });
        }
        break;
      }
      case "unsaid": {
        this.unconfirmed.delete(input.id);
        const turns = this.current.turns;
        if (turns.some((turn) => turn.speaker === "participant" && turn.id === input.id)) {
          this.turns(turns.filter((turn) => turn.speaker !== "participant" || turn.id !== input.id));
        }
        break;
      }
      case "connection":
        if (input.connection !== this.current.connection) {
          this.change({ connection: input.connection });
        }
        if (input.connection.kind === "disconnected") {
          // Nothing more comes: what was in flight is not, and nobody is asked anything.
          this.settleInFlight(now);
          this.cut.clear();
          if (this.current.approvals.length > 0) {
            this.change({ approvals: Object.freeze([]) });
          }
        }
        break;
      case "resumed":
        if (!input.complete) {
          this.settleInFlight(now);
        }
        break;
      case "session": {
        // The record names a call while voice is started, and nothing on the socket does: an
        // agent in writing sends `joined` too, and on a switch the new one's comes before the
        // old one's `left`.
        const isOnCall = input.keepOnCall ? this.current.isOnCall : Boolean(input.session.call_id);
        if (input.session !== this.current.session || isOnCall !== this.current.isOnCall) {
          this.change({ session: input.session, isOnCall });
        }
        break;
      }
      case "approvals":
        if (!sameList(input.approvals, this.current.approvals)) {
          this.change({ approvals: Object.freeze([...input.approvals]) });
        }
        break;
      case "speech":
        if (input.speech !== this.current.speech || input.awaiting !== this.current.isAwaitingSpeech) {
          this.change({ speech: input.speech, isAwaitingSpeech: input.awaiting });
        }
        break;
    }
    if (!this.current.isOnCall && (this.unconfirmed.size > 0 || this.echoed.length > 0)) {
      // Only a call hears what was typed back. Off one, a question typed in writing, or one whose
      // call ended before it came back, is never echoed, and left waiting it would be taken for
      // words said in the same words on a call later.
      this.unconfirmed.clear();
      this.echoed = [];
    }
    this.act();
  }

  private frame(frame: Frame, now: number): void {
    const turns = this.current.turns;
    if (
      this.current.failure &&
      (frame.type === "heard" || frame.type === "responding" || frame.type === "ui_delta" || frame.type === "spoke")
    ) {
      // The agent works again.
      this.change({ failure: undefined });
    }
    const call = toolCallStateOf(frame);
    if (call) {
      // The router's own account of the call, whole each time: it has the last word on
      // everything but what whoever runs the call says of it.
      this.described.add(call.tool_call_id);
      this.call(Object.freeze({ ...call, summary: this.current.toolCalls.get(call.tool_call_id)?.summary ?? "" }));
      // Its `tool_started` may have been missed, as after a socket that came back: the turn it
      // is part of still shows it, when that turn is here.
      this.amend(call.turn_id, now, (turn) => called(turn, call.tool_call_id), false);
      // Stopped rather than declined, which the model answers: the router asks for no reply to
      // a call it cancelled, so once none of the reply's calls is out, no turn carries it on.
      if (call.status === "cancelled" && !call.rejected_at && this.owed.has(call.turn_id) && !this.calling(call.turn_id)) {
        this.close(call.turn_id, now);
      }
      return;
    }
    switch (frame.type) {
      case "joined":
        // Sent each time voice starts or stops, `on_call` saying which, and the one frame that
        // says so of a change made elsewhere. `left` says nothing: switching, the agent taking
        // over joins before the one it took over from leaves. An older router sends no `on_call`.
        const wasOnCall = this.current.isOnCall;
        if (typeof frame["on_call"] === "boolean" && frame["on_call"] !== wasOnCall) {
          this.change({ isOnCall: frame["on_call"] });
        }
        // A call that ended carries on none of its replies still owed their work, but those
        // with a call still running or waiting, which settles as usual: on a call every reply
        // is owed while the agent speaks it, and nothing would carry it on after. Only the
        // change from on a call to off one ends a call: each text agent's `joined` says off.
        if (frame["on_call"] === false && wasOnCall) {
          for (const owed of [...this.owed]) {
            if (!this.calling(owed)) {
              this.close(owed, now);
            }
          }
        }
        return;
      case "speech_started": {
        this.hearing = true;
        const lineId = text(frame, "line_id");
        if (lineId && !this.anchored.has(lineId)) {
          this.anchored.set(lineId, { at: now, participant: participantOf(frame) });
          if (this.anchored.size > 32) {
            const oldest = this.anchored.keys().next().value;
            if (oldest !== undefined) {
              this.anchored.delete(oldest);
            }
          }
        }
        return;
      }
      case "speech_stopped":
        this.hearing = false;
        return;
      case "hearing": {
        this.hearing = true;
        const partial = text(frame, "text");
        const lineId = text(frame, "line_id");
        if (!partial) {
          return;
        }
        const who = participantOf(frame);
        const meta = transcriptMetaOf(frame, lineId, true);
        const existingIndex = this.participantTurnIndex(lineId);
        if (existingIndex !== -1) {
          const existing = turns[existingIndex]!;
          if (meta.revision !== undefined && existing.revision !== undefined && meta.revision < existing.revision) {
            return;
          }
          if (
            existing.text === partial &&
            existing.interim === true &&
            existing.revision === meta.revision &&
            existing.providerFinality === meta.providerFinality &&
            existing.captureStatus === meta.captureStatus &&
            (!who || existing.participant?.id === who.id)
          ) {
            return;
          }
          this.replaceParticipantTurn(existingIndex, partial, who ?? existing.participant, meta);
          return;
        }
        const anchor = lineId ? this.anchored.get(lineId) : undefined;
        const turn = participantTurn(
          lineId || this.newId(),
          partial,
          who ?? anchor?.participant,
          anchor?.at ?? now,
          meta,
        );
        this.insertParticipantTurn(turn, lineId);
        return;
      }
      case "decision": {
        if (text(frame, "kind") === "ignore") {
          const lineId = text(frame, "line_id");
          if (lineId) {
            this.anchored.delete(lineId);
            const index = this.participantTurnIndex(lineId);
            if (index !== -1 && turns[index]?.interim) {
              this.turns(turns.filter((_, each) => each !== index));
            }
          }
        }
        return;
      }
      case "heard": {
        this.hearing = false;
        // What the caller typed is already here, so its echo confirms that turn rather than
        // adding one: the oldest typed turn not heard back yet with these words, not only the
        // last, since a second question can be typed, or a reply begun, before the first comes
        // back. A turn already heard is not, so a "yes" said twice, or the same words from a
        // second person, each show.
        const heard = text(frame, "text");
        const who = participantOf(frame);
        const lineId = text(frame, "line_id");
        const anchor = lineId ? this.anchored.get(lineId) : undefined;
        if (lineId) {
          this.anchored.delete(lineId);
        }
        const index = this.typedAndUnheard(heard);
        const typed = turns[index];
        if (typed) {
          this.unconfirmed.delete(typed.id);
          this.echoed = [...this.echoed, heard];
          if (who) {
            const next = turns.slice();
            next[index] = Object.freeze({ ...typed, participant: who });
            this.turns(next);
          }
          return;
        }
        const meta = transcriptMetaOf(frame, lineId, false);
        const anchoredIndex = this.participantTurnIndex(lineId);
        if (anchoredIndex !== -1) {
          const existing = turns[anchoredIndex]!;
          this.replaceParticipantTurn(anchoredIndex, heard, who ?? existing.participant, meta);
          return;
        }
        const settledTurn = participantTurn(
          lineId || this.newId(),
          heard,
          who ?? anchor?.participant,
          anchor?.at ?? now,
          meta,
        );
        this.insertParticipantTurn(settledTurn, lineId);
        return;
      }
      case "responding": {
        this.hearing = false;
        // The question it answers: one heard back already, or else one typed here that the
        // router never hears back, as a text session's, which a line said later in the same
        // words is not. A reply that carries on after its tools names no question.
        const prompt = text(frame, "prompt");
        const echo = this.echoed.indexOf(prompt);
        if (echo !== -1) {
          this.echoed = this.echoed.filter((_, each) => each !== echo);
        } else if (prompt) {
          const typed = turns[this.typedAndUnheard(prompt)];
          if (typed) {
            this.unconfirmed.delete(typed.id);
          }
        }
        const turnId = text(frame, "turn_id");
        const inReplyTo = text(frame, "in_reply_to");
        this.uiRawByTurn.delete(turnId);
        this.resumedAt.set(turnId, now);
        // A turn an early delta already started, or a `responding` delivered again, is the one
        // there: a second copy would split the reply, the rest of it written to the newer one.
        const existingIndex = this.agentTurnIndex(turnId);
        if (existingIndex === -1) {
          // The turn that carries on the replies still owed their work: they are done with.
          for (const owed of [...this.owed]) {
            this.close(owed, now);
          }
          this.turns([...this.current.turns, agentTurn(turnId, "", now, inReplyTo || undefined)]);
        } else if (inReplyTo && !this.current.turns[existingIndex]?.inReplyTo) {
          const next = this.current.turns.slice();
          next[existingIndex] = Object.freeze({ ...next[existingIndex]!, inReplyTo });
          this.turns(next);
        }
        return;
      }
      case "response_delta": {
        const delta = text(frame, "text");
        const turnId = text(frame, "turn_id");
        const replace = flag(frame, "replace");
        if (delta) {
          this.amend(turnId, now, (turn) => settled(turn, now), false);
          this.resumedAt.set(turnId, now);
        }
        this.write(turnId, delta, now, replace ? () => delta : (was) => was + delta);
        return;
      }
      case "reasoning_delta": {
        const delta = text(frame, "text");
        const turnId = text(frame, "turn_id");
        if (delta) {
          const began = this.resumedAt.get(turnId) ?? now;
          this.amend(turnId, now, (turn) => thought(turn, delta, began), true);
        }
        return;
      }
      case "tool_started": {
        const id = text(frame, "tool_call_id");
        const tool = text(frame, "tool");
        // The router's own question to itself about a call, never a call a page shows.
        if (!id || tool === "confirm_tool_call") {
          return;
        }
        const turnId = text(frame, "turn_id");
        if (!this.calledAt.has(id)) {
          this.calledAt.set(id, now);
        }
        if (!this.current.toolCalls.has(id)) {
          this.call(
            Object.freeze({
              type: "tool_call.started",
              tool_call_id: id,
              tool,
              turn_id: turnId,
              status: "in_progress",
              started_at: text(frame, "started_at") || new Date(now).toISOString(),
              duration_ms: 0,
              summary: "",
            }),
          );
        }
        this.amend(turnId, now, (turn) => called(settled(turn, now), id), true);
        return;
      }
      case "tool_updated": {
        // Words to say as written are a line of the reply, not how the call is going.
        const said = text(frame, "text");
        const known = this.current.toolCalls.get(text(frame, "id"));
        if (frame["verbatim"] !== true && said && known && known.summary !== said) {
          this.call(Object.freeze({ ...known, summary: said }));
        }
        return;
      }
      case "tool_ran": {
        // Only a call the router never described is ended here: one it did has its own
        // `tool_call.finished`, and a call that was answered with a question is still waiting.
        const id = text(frame, "tool_call_id");
        const known = this.current.toolCalls.get(id);
        const began = this.calledAt.get(id);
        this.calledAt.delete(id);
        if (known && !this.described.has(id) && known.status === "in_progress") {
          const failed = text(frame, "error");
          this.call(
            Object.freeze({
              ...known,
              type: "tool_call.finished",
              status: failed ? "failed" : "success",
              duration_ms: Math.max(0, now - (began ?? now)),
              ...(failed ? { error: failed } : {}),
            }),
          );
        }
        return;
      }
      case "ui_delta": {
        const delta = text(frame, "delta");
        if (!delta) {
          return;
        }
        const turnId = text(frame, "turn_id");
        this.amend(turnId, now, (turn) => settled(turn, now), false);
        this.resumedAt.set(turnId, now);
        const format = text(frame, "format");
        if (!format) {
          return;
        }
        const pending: PendingUI = {
          format,
          version: text(frame, "version"),
          mode: text(frame, "mode") || "replace",
          raw: (this.uiRawByTurn.get(turnId)?.raw ?? "") + delta,
        };
        this.uiRawByTurn.set(turnId, pending);
        if (format === "openui" && !delta.includes("\n")) {
          // Only the line still being written grew, so no statement finished: nothing shown changes.
          return;
        }
        this.showUI(turnId, pending, "finished", now);
        return;
      }
      case "ui_completed": {
        const turnId = text(frame, "turn_id");
        const format = text(frame, "format");
        if (!format) {
          return;
        }
        const pending: PendingUI = {
          format,
          version: text(frame, "version"),
          mode: text(frame, "mode") || "replace",
          raw: text(frame, "content") || (this.uiRawByTurn.get(turnId)?.raw ?? ""),
        };
        this.uiRawByTurn.delete(turnId);
        this.showUI(turnId, pending, "all", now);
        return;
      }
      case "responded": {
        // The final text is authoritative: the deltas are what was being written, this is
        // what was said. An empty one adds nothing, which is what a spoken-only turn is.
        const turnId = text(frame, "turn_id");
        this.settleUI(turnId, now);
        const said = text(frame, "text");
        if (said) {
          this.write(turnId, said, now, () => said);
        }
        // A reply whose tools or work are still to come is carried on by a turn of its own,
        // and stays open until that turn begins: the agent is still on it.
        const done = frame["pending_work"] !== true;
        if (!done && this.agentTurnIndex(turnId) !== -1) {
          this.owed.add(turnId);
        }
        this.resumedAt.delete(turnId);
        this.amend(turnId, now, (turn) => (done ? ended(settled(turn, now)) : settled(turn, now)), false);
        return;
      }
      case "said": {
        // A line the agent says as written, such as a call's greeting, which a voice reports in
        // place of `responded`, before any of it is heard. It is the whole turn, and done:
        // nothing more is written.
        const turnId = text(frame, "turn_id");
        const said = text(frame, "text");
        this.write(turnId, said, now, () => said);
        this.amend(turnId, now, ended, false);
        this.unspoken.add(turnId);
        return;
      }
      case "speaking":
        this.unspoken.delete(text(frame, "turn_id"));
        return;
      case "interrupted": {
        const turnId = text(frame, "turn_id");
        // A line said as written that was cut off before any of it was heard, as when the voice
        // refused it, was never said: the router takes it back out of what the model was told,
        // and the transcript does the same.
        if (this.unspoken.delete(turnId) && !text(frame, "synthesis_id")) {
          this.removeAgentTurn(turnId);
          return;
        }
        this.settleUI(turnId, now);
        if (this.current.turns[this.agentTurnIndex(turnId)]?.ui) {
          this.cut.add(turnId);
        }
        this.close(turnId, now);
        return;
      }
      case "delegated": {
        const skill = text(frame, "skill");
        const id = text(frame, "task_id") || skill;
        if (!this.tasks.some((task) => task.id === id)) {
          this.tasks = [...this.tasks, { id, skill }];
        }
        return;
      }
      case "task_settled":
      case "task_cancelled": {
        // By the task, so two tasks of one skill are not both taken to be over with the first.
        const id = text(frame, "task_id") || text(frame, "skill");
        const index = this.tasks.findIndex((task) => task.id === id);
        if (index !== -1) {
          this.tasks = this.tasks.filter((_, each) => each !== index);
        }
        return;
      }
      case "error": {
        const failure: AgentFailure = Object.freeze({
          message: text(frame, "error"),
          code: text(frame, "code"),
          context: text(frame, "context"),
          at: now,
        });
        if (WITHHELD.has(failure.code)) {
          this.refused();
        }
        if (REPLY_FAILURES.has(failure.context)) {
          // The reply being written will not be finished.
          this.closeOpenReplies(now);
        }
        this.change({ failure });
        return;
      }
      default:
        return;
    }
  }

  /** Works out what the agent is doing from everything it follows from. */
  private act(): void {
    const next = this.activity();
    const was = this.current.activity;
    if (next.kind !== was.kind || !sameList(next.skills, was.skills)) {
      this.change({ activity: next });
    }
  }

  private activity(): SessionActivity {
    if (this.current.connection.kind === "disconnected") {
      return ACTIVITIES.idle;
    }
    if (this.hearing) {
      return ACTIVITIES.listening;
    }
    if (this.tasks.length > 0) {
      return Object.freeze({ kind: "working", skills: Object.freeze(this.tasks.map((task) => task.skill)) });
    }
    const reply = this.current.turns.findLast((turn) => turn.speaker === "agent");
    return reply && !reply.done ? ACTIVITIES.responding : ACTIVITIES.idle;
  }

  /** What was under way is no longer waited for: its end may never be heard. */
  private settleInFlight(now: number): void {
    this.hearing = false;
    this.tasks = [];
    this.anchored.clear();
    this.closeOpenReplies(now);
    const turns = this.current.turns;
    if (turns.some((turn) => turn.speaker === "participant" && turn.interim)) {
      this.turns(
        turns.map((turn) => {
          if (turn.speaker !== "participant" || !turn.interim) {
            return turn;
          }
          const { interim: _dropped, ...settled } = turn;
          return Object.freeze(settled);
        }),
      );
    }
    this.uiRawByTurn.clear();
    this.resumedAt.clear();
  }

  /** Ends every agent turn still open, with what its UI had written so far. */
  private closeOpenReplies(now: number): void {
    for (const turn of this.current.turns) {
      if (turn.speaker === "agent" && !turn.done) {
        this.settleUI(turn.id, now);
        this.close(turn.id, now);
      }
    }
  }

  /** Ends the agent turn `turnId`: nothing more of it is waited for. */
  private close(turnId: string, now: number): void {
    this.owed.delete(turnId);
    this.resumedAt.delete(turnId);
    this.amend(turnId, now, (turn) => ended(settled(turn, now)), false);
  }

  /** Whether a call of the agent turn `turnId` is still running or waiting for the person. */
  private calling(turnId: string): boolean {
    for (const call of this.current.toolCalls.values()) {
      if (call.turn_id === turnId && (call.status === "in_progress" || call.status === "waiting")) {
        return true;
      }
    }
    return false;
  }

  private call(call: ToolCall): void {
    const next = new Map(this.current.toolCalls);
    next.set(call.tool_call_id, call);
    this.change({ toolCalls: next });
  }

  /**
   * Applies a change to the text of the agent turn `turnId`, starting one if the router sent a
   * delta for a turn this never saw begin.
   */
  private write(turnId: string, given: string, now: number, change: (was: string) => string): void {
    const turns = this.current.turns;
    const index = this.agentTurnIndex(turnId);
    if (index === -1) {
      this.turns([...turns, agentTurn(turnId, given, now)]);
      return;
    }
    const turn = turns[index]!;
    const nextText = change(turn.text);
    if (nextText === turn.text) {
      // An empty delta, or a final text the deltas already spelled: nothing for a page to redraw.
      return;
    }
    const next = turns.slice();
    next[index] = Object.freeze({ ...turn, text: nextText });
    this.turns(next);
  }

  /**
   * Applies `change` to the agent turn `turnId`. A turn this never saw begin is started when
   * `start` says the frame begins something, and left alone otherwise.
   */
  private amend(turnId: string, now: number, change: (turn: Turn) => Turn, start: boolean): void {
    const turns = this.current.turns;
    const index = this.agentTurnIndex(turnId);
    if (index === -1) {
      if (start) {
        this.turns([...turns, change(agentTurn(turnId, "", now))]);
      }
      return;
    }
    const turn = turns[index]!;
    const next = change(turn);
    if (next === turn) {
      return;
    }
    const changed = turns.slice();
    changed[index] = next;
    this.turns(changed);
  }

  /**
   * Where the oldest question typed here, not heard back yet, that `heard` is stands, or -1. The
   * router hears back and answers a question as typed, but for a note it adds after a blank
   * line, such as what the person did in a card.
   */
  private typedAndUnheard(heard: string): number {
    if (this.unconfirmed.size === 0) {
      return -1;
    }
    return this.current.turns.findIndex(
      (turn) =>
        turn.speaker === "participant" &&
        this.unconfirmed.has(turn.id) &&
        (heard === turn.text || heard.startsWith(`${turn.text}\n\n`)),
    );
  }

  /** Takes the agent turn `turnId` out of the transcript. */
  private removeAgentTurn(turnId: string): void {
    const index = this.agentTurnIndex(turnId);
    if (index !== -1) {
      this.turns(this.current.turns.filter((_, each) => each !== index));
    }
  }

  /**
   * The prompt injection screen refused the reply being written, or could not check it in time
   * under a policy that fails closed. What it streamed before the verdict is not the answer, so
   * its text and UI go, as they do from the kept conversation; its thinking and tool calls stay.
   */
  private refused(): void {
    const turns = this.current.turns;
    const index = turns.findLastIndex((turn) => turn.speaker === "agent");
    const turn = turns[index];
    if (!turn || turn.done) {
      return;
    }
    this.uiRawByTurn.delete(turn.id);
    const { ui, ...kept } = turn;
    if (!kept.text && !ui) {
      return;
    }
    const next = turns.slice();
    next[index] = Object.freeze({ ...kept, text: "" });
    this.turns(next);
  }

  /**
   * The turn ended with no `ui_completed`, as an interrupted reply does: the router dropped its
   * UI block with the turn. What was written shows, but for a statement it ended in the middle
   * of, and the UI is complete, since nothing more of it will come.
   */
  private settleUI(turnId: string, now: number): void {
    const pending = this.uiRawByTurn.get(turnId);
    this.uiRawByTurn.delete(turnId);
    if (pending) {
      this.showUI(turnId, pending, "closed", now);
    }
  }

  /**
   * Shows `pending` as the UI of the turn `turnId`: streaming while only its `finished`
   * statements count, complete otherwise. A UI with nothing to show yet sets none.
   */
  private showUI(turnId: string, pending: PendingUI, keep: OpenUIKeep, now: number): void {
    const content = this.resolveUIContent(turnId, pending, keep);
    if (content === undefined) {
      return;
    }
    if (content === null) {
      this.clearUI(turnId);
      return;
    }
    this.writeUI(
      turnId,
      Object.freeze({
        format: pending.format,
        ...(pending.version ? { version: pending.version } : {}),
        status: keep === "finished" ? "streaming" : "complete",
        content,
      }),
      now,
    );
  }

  private writeUI(turnId: string, ui: TurnUI, now: number): void {
    const turns = this.current.turns;
    const index = this.agentTurnIndex(turnId);
    if (index === -1) {
      this.turns([...turns, Object.freeze({ ...agentTurn(turnId, "", now), ui })]);
      return;
    }
    const turn = turns[index]!;
    if (
      turn.ui?.format === ui.format &&
      turn.ui.version === ui.version &&
      turn.ui.status === ui.status &&
      turn.ui.content === ui.content
    ) {
      return;
    }
    const next = turns.slice();
    next[index] = Object.freeze({ ...turn, ui });
    this.turns(next);
  }

  /** The agent turn `turnId` without the UI it showed, such as a preview merged onto the wrong base. */
  private clearUI(turnId: string): void {
    const turns = this.current.turns;
    const index = this.agentTurnIndex(turnId);
    const turn = turns[index];
    if (!turn?.ui) {
      return;
    }
    const { ui, ...kept } = turn;
    const next = turns.slice();
    next[index] = Object.freeze(kept);
    this.turns(next);
  }

  /**
   * A turn's UI as it shows: what was written, or a patch merged onto the router's base. The base
   * is the UI of the latest earlier turn that is complete and was not cut off, whatever its
   * format, earlier than this one even when its UI comes late. Of OpenUI, only the statements
   * `keep` says count. Undefined when there is nothing to show yet. Null for a patch whose base
   * is not OpenUI, or that has none here, such as after a reload: the turn then shows no UI, even
   * one merged onto an earlier base, and Stream Chat's copy, which the router merged, is the one
   * that shows.
   */
  private resolveUIContent(turnId: string, { format, mode, raw }: PendingUI, keep: OpenUIKeep): string | null | undefined {
    if (format !== "openui") {
      return raw;
    }
    const written = keep === "all" ? raw : splitOpenUIStatements(raw, keep).join("\n");
    if (keep !== "all" && !written) {
      return undefined;
    }
    if (mode !== "patch") {
      return written;
    }
    const turns = this.current.turns;
    const index = this.agentTurnIndex(turnId);
    // A turn we never saw begin starts after every one there is.
    const earlier = index === -1 ? turns : turns.slice(0, index);
    // The router's base is the card it last completed whatever its format, never one it cut off
    // or one still streaming; only OpenUI takes a patch.
    const base = earlier.findLast(
      (turn) =>
        turn.speaker === "agent" &&
        turn.id !== turnId &&
        !this.cut.has(turn.id) &&
        turn.ui?.status === "complete" &&
        turn.ui.content !== "",
    )?.ui;
    if (base?.format !== "openui") {
      return null;
    }
    return mergeOpenUIStatements(base.content, written);
  }

  /**
   * Where the agent turn `turnId` is, or -1. The turn being written is almost always the last
   * one, and a reply streams a delta per few words, so that one is looked at first rather than
   * the transcript searched each time.
   */
  private agentTurnIndex(turnId: string): number {
    const turns = this.current.turns;
    const last = turns.length - 1;
    const matches = (turn: Turn | undefined) => turn?.speaker === "agent" && turn.id === turnId;
    if (matches(turns[last])) {
      return last;
    }
    for (let index = last - 1; index >= 0; index--) {
      if (matches(turns[index])) {
        return index;
      }
    }
    return -1;
  }

  private participantTurnIndex(lineId: string): number {
    return this.current.turns.findLastIndex((turn) =>
      turn.speaker === "participant" &&
      (lineId ? turn.lineId === lineId || turn.id === lineId : Boolean(turn.interim)),
    );
  }

  private replaceParticipantTurn(
    index: number,
    said: string,
    participant: Participant | undefined,
    meta: ParticipantMeta,
  ): void {
    const existing = this.current.turns[index]!;
    const next = this.current.turns.slice();
    next[index] = participantTurn(existing.id, said, participant, existing.at, meta);
    this.turns(next);
  }

  private insertParticipantTurn(turn: Turn, lineId: string): void {
    const turns = this.current.turns;
    if (lineId) {
      const replyIndex = turns.findLastIndex((each) => each.speaker === "agent" && each.inReplyTo === lineId);
      if (replyIndex !== -1) {
        const next = turns.slice();
        next.splice(replyIndex, 0, turn);
        this.turns(next);
        return;
      }
    }
    this.turns([...turns, turn]);
  }

  private turns(turns: Turn[]): void {
    this.change({ turns: Object.freeze(turns) });
  }

  private change(patch: Partial<SessionState>): void {
    this.current = Object.freeze({ ...this.current, ...patch });
  }
}

/**
 * Whether the conversation a session holds still goes on, as far as its state says: its socket
 * is there or coming back, or it was opened with `watch: false` and has not been closed.
 */
export function isLive({ connection }: Pick<SessionState, "connection">): boolean {
  return connection.kind !== "disconnected" || connection.reason === "unwatched";
}

function sameList(a: readonly unknown[], b: readonly unknown[]): boolean {
  return a === b || (a.length === b.length && a.every((each, index) => each === b[index]));
}

interface ParticipantMeta {
  readonly interim?: boolean;
  readonly lineId?: string;
  readonly revision?: number;
  readonly providerFinality?: TranscriptFinality;
  readonly captureStatus?: TranscriptCaptureStatus;
}

function transcriptMetaOf(frame: Frame, lineId: string, interim: boolean): ParticipantMeta {
  const rev = number(frame, "revision");
  const finality = finalityOf(text(frame, "provider_finality"));
  const status = captureStatusOf(text(frame, "capture_status"));
  return {
    ...(interim ? { interim: true } : {}),
    ...(lineId ? { lineId } : {}),
    ...(rev > 0 ? { revision: rev } : {}),
    ...(finality ? { providerFinality: finality } : {}),
    ...(status ? { captureStatus: status } : {}),
  };
}

function finalityOf(raw: string): TranscriptFinality | undefined {
  return raw === "provisional" || raw === "final" || raw === "unspecified" ? raw : undefined;
}

function captureStatusOf(raw: string): TranscriptCaptureStatus | undefined {
  return raw === "complete_so_far" || raw === "gap_detected" || raw === "incomplete" ? raw : undefined;
}

function agentTurn(id: string, said: string, now: number, inReplyTo?: string): Turn {
  return Object.freeze({
    id,
    speaker: "agent",
    text: said,
    ...(inReplyTo ? { inReplyTo } : {}),
    at: now,
  });
}

function participantTurn(
  id: string,
  said: string,
  participant: Participant | undefined,
  now: number,
  meta?: ParticipantMeta,
): Turn {
  return Object.freeze({
    id,
    speaker: "participant",
    ...(participant ? { participant } : {}),
    text: said,
    ...meta,
    at: now,
  });
}

/**
 * `turn` with `delta` added to the round of thinking under way, or to a new one when the model
 * did something else since: every round is numbered from `r1`, as a kept reply's steps are.
 */
function thought(turn: Turn, delta: string, began: number): Turn {
  const steps = turn.steps ?? [];
  const last = steps[steps.length - 1];
  if (last?.kind === "reasoning" && last.status === "streaming") {
    return withSteps(turn, [...steps.slice(0, -1), Object.freeze({ ...last, text: last.text + delta })]);
  }
  const round: ReasoningStep = {
    kind: "reasoning",
    id: `r${steps.filter((step) => step.kind === "reasoning").length + 1}`,
    status: "streaming",
    text: delta,
    at: began,
  };
  return withSteps(turn, [...steps, Object.freeze(round)]);
}

/** `turn` with its round of thinking under way completed, or `turn` itself when none is. */
function settled(turn: Turn, now: number): Turn {
  const steps = turn.steps ?? [];
  const last = steps[steps.length - 1];
  if (last?.kind !== "reasoning" || last.status !== "streaming") {
    return turn;
  }
  const done: ReasoningStep = { ...last, status: "completed", durationMs: now - last.at };
  return withSteps(turn, [...steps.slice(0, -1), Object.freeze(done)]);
}

/** `turn` with the call `id` among what it did, or `turn` itself for a call it already shows. */
function called(turn: Turn, id: string): Turn {
  const steps = turn.steps ?? [];
  // A round of thinking's id is ours, so a call may share it.
  if (steps.some((step) => step.kind === "tool_call" && step.id === id)) {
    return turn;
  }
  const step: ToolCallStep = Object.freeze({ kind: "tool_call", id });
  return withSteps(turn, [...steps, step]);
}

function ended(turn: Turn): Turn {
  return turn.done ? turn : Object.freeze({ ...turn, done: true });
}

function withSteps(turn: Turn, steps: TurnStep[]): Turn {
  return Object.freeze({ ...turn, steps: Object.freeze(steps) });
}
