import type {
  AIMessage,
  AIToolApproval,
  AIToolAuthorization,
  AIToolCall,
  AIToolCallStatus,
  MessageAttachment,
  MessageBranch,
  MessagePart,
  SourcePart,
  ThinkingStatus,
  UIPart,
} from "./agent-session-state.js";
import { millisecondsOf, supportBranchOf } from "./branches.js";
import { messageField } from "./message-field.js";
import type { SessionState, ToolCall } from "./state-types.js";

/**
 * @internal How the Stream Chat messages of a conversation with an agent read as `AIMessage`s:
 * the router's steps on a reply (`ai_*` attachments), its text, its UI and the sources it cites,
 * as Swift's `AIMessage(_:userID:agentID:)` reads them. Shared by `AgentSessionState` and the
 * check `AgentChat.decide` makes, so a card offers an answer only where answering it is let through.
 */

/** The id the person's question shows under while it is on its way, whichever question it is. */
export const PENDING_MESSAGE_ID = "__pending_user_message__";

/** What reading a message needs besides the message: who is in the conversation, and its thinking. */
export interface MessageReading {
  /** The agent's user id, who writes its replies. Empty when it is not known. */
  readonly agentId: string;
  /** The user the agent joins a call as, who writes its spoken replies. Empty when it is not known. */
  readonly voiceAgentId?: string;
  /** The person signed in here, whom a step's `target_user_id` names when it waits for them. */
  readonly person: string;
  /**
   * Whether the messages are an incognito session's turns, which its own socket carried rather
   * than a channel anybody in it can post to.
   */
  readonly isTurn: boolean;
  /** The whole of a round of a reply's thinking, from its live updates, or undefined. */
  reasoningText(messageId: string, stepId: string): string | undefined;
  /**
   * When call `id` began, on this device's clock, in milliseconds since the epoch: when it was
   * first seen, less how long it had run by then. Undefined for one first seen once it ended.
   */
  began(id: string, status: AIToolCallStatus, durationMs: number | undefined): number | undefined;
}

/** The newest version of a step (`v`) and of a reply's `ai_ui` field this SDK reads. */
const SUPPORTED_VERSION = 1;

/** The statuses a call ends in. */
const FINISHED: ReadonlySet<string> = new Set(["completed", "failed", "cancelled"]);

/** Whether a call is over, one way or another. One in a status this SDK does not know is not. */
export function isFinished(status: AIToolCallStatus): boolean {
  return FINISHED.has(status);
}

/** Whether the agent is on the latest question: thinking about it, or writing its reply. */
export function isAnswering(status: ThinkingStatus): boolean {
  return status.kind === "thinking" || status.kind === "streaming";
}

/** Whether a call waits for the person to allow it or to sign in. */
export function waitsForPerson(status: AIToolCallStatus): boolean {
  return status === "awaiting_approval" || status === "awaiting_authorization";
}

/**
 * `message` as an `AIMessage`: each of its steps a part, in the order the agent took them, then
 * its text, its UI and the sources it cites. A call asks the person to allow it or to sign in
 * only where `asksPerson` says it is theirs to answer.
 */
export function aiMessageOf(message: object & { readonly id: string }, reading: MessageReading): AIMessage {
  const assistant = messageField(message, "ai_generated") === true;
  const text = stringOf(messageField(message, "text")) ?? "";
  const raw = messageField(message, "attachments");
  const attachments = Array.isArray(raw) ? (raw as unknown[]) : [];
  const parts: MessagePart[] = [];
  let position = -1;
  for (const attachment of attachments) {
    position += 1;
    if (typeof attachment !== "object" || attachment === null) {
      continue;
    }
    const part = partOf(message, attachment, position, reading);
    if (part) {
      parts.push(part);
    }
  }
  if (text) {
    parts.push(Object.freeze({ type: "text", text }));
  }
  // Generated UI can run the app's tools and mount its components, so only the agent's own reply
  // shows it: anybody in the channel can mark a message of theirs `ai_generated`.
  const fromAgent = reading.isTurn || writtenByAgent(message, reading.agentId) || spokenByAgent(message, reading);
  const ui = assistant && fromAgent ? uiOf(messageField(message, "ai_ui")) : undefined;
  if (ui) {
    parts.push(ui);
  }
  parts.push(...sourcesOf(messageField(message, "support_message")));
  const place = supportBranchOf(message);
  const resentFrom = stringOf(messageField(message, "resent_from"));
  const at = millisecondsOf(messageField(message, "created_at"));
  return Object.freeze({
    id: message.id,
    role: assistant ? "assistant" : "user",
    text,
    isGenerating: messageField(message, "generating") === true,
    isPending: false,
    parts: Object.freeze(parts),
    attachments: Object.freeze(attachments.flatMap((attachment) => attachmentOf(attachment))),
    responseId: place?.responseId,
    branch: place && place.count > 1 ? branchOf(place.index, place.count, place.of) : undefined,
    resentFrom,
    createdAt: Number.isFinite(at) ? new Date(at) : undefined,
  });
}

/**
 * Whether the agent wrote `message`, `agentId`: a reply the router wrote, rather than a message
 * somebody else in the channel posted, which can carry a step under a real call's id.
 */
export function writtenByAgent(message: object, agentId: string | undefined): boolean {
  if (!agentId) {
    return false;
  }
  const author = messageField(message, "user") as { id?: unknown } | undefined;
  return author?.id === agentId;
}

/** Whether `message` is a reply the agent spoke on a call, which the router writes as the user it joined as. */
function spokenByAgent(message: object, reading: MessageReading): boolean {
  const voiceAgentId = reading.voiceAgentId;
  if (!voiceAgentId || voiceAgentId === reading.person || messageField(message, "source") !== "agent") {
    return false;
  }
  const author = messageField(message, "user") as { id?: unknown } | undefined;
  return author?.id === voiceAgentId;
}

/**
 * Whether the call a step of `message` shows is for `person` to answer here: the agent wrote the
 * message, or the session's own socket carried it, and the step waits for them or names nobody.
 * Anybody in the channel can post a step under a real call's id, with arguments, or a page to
 * sign in at, of their choosing.
 */
export function asksPerson(message: object, step: object, reading: MessageReading): boolean {
  if (!reading.isTurn && !writtenByAgent(message, reading.agentId)) {
    return false;
  }
  const target = stringOf(messageField(step, "target_user_id"));
  return target === undefined || target === reading.person;
}

/**
 * The page to sign in at for call `id`, with its handoff token in its fragment, as the newest of
 * `messages` that asks the person to sign in for it shows it, or undefined when none does. Read
 * from the replies themselves, never from a card: a card is the app's to hand over.
 */
export function signInPageOf(messages: readonly AIMessage[], id: string): string | undefined {
  for (let at = messages.length - 1; at >= 0; at--) {
    for (const part of messages[at]!.parts) {
      if (part.type === "tool" && part.call.id === id && part.call.status === "awaiting_authorization" && part.call.authorization?.url) {
        return part.call.authorization.url;
      }
    }
  }
  return undefined;
}

/**
 * `url` with `handoffToken` in its fragment, which no server and no Referer sees: what a native
 * app's web authentication session opens as it is, and what a page's popup reads the token from
 * to post it to the launch page once that asks.
 */
export function launchUrlOf(url: string, handoffToken: string | undefined): string {
  if (!handoffToken) {
    return url;
  }
  const hash = url.indexOf("#");
  // The page reads its fragment as form parameters, where `+` is a space and `&` and `=` part
  // them, so the token is percent-encoded.
  return `${hash < 0 ? url : url.slice(0, hash)}#handoff_token=${encodeURIComponent(handoffToken)}`;
}

/** What skills are working on, in words: "Working on web search and calendar", or undefined for none. */
export function workingLabel(skills: readonly string[]): string | undefined {
  return skills.length > 0 ? `Working on ${skills.map(skillWords).join(" and ")}` : undefined;
}

/** A skill's name in words: `trip_planning` is "trip planning". */
export function skillWords(skill: string): string {
  return skill.replace(/_/g, " ");
}

/** A tool's name in words: `get_live_weather` is "Get live weather", `searchDocs` "Search docs". */
export function humanized(name: string): string {
  let spaced = "";
  let previous = "";
  for (const character of name) {
    if (previous && /[\p{Ll}\p{N}]/u.test(previous) && /\p{Lu}/u.test(character)) {
      spaced += " ";
    }
    spaced += character === "_" || character === "-" ? " " : character;
    previous = character;
  }
  const words = spaced.split(/\s+/).filter(Boolean).join(" ").toLowerCase();
  return words ? words[0]!.toUpperCase() + words.slice(1) : "Running tool";
}

/**
 * The calls of the agent's latest answer, every turn of it since the person last spoke: all of
 * them until the agent starts to talk; then only those running, waiting on the person, or failed;
 * none once the answer is done. A call first seen here is taken to have begun as long ago as it
 * has run, on this device's clock, which is kept in `startedAt`; `made` keeps each call as last
 * made, so one that did not change is the same object. Both forget the calls of earlier answers.
 */
export function activeToolCalls(
  state: Pick<SessionState, "turns" | "toolCalls" | "activity">,
  startedAt: Map<string, number>,
  made: Map<string, { readonly from: ToolCall; readonly call: AIToolCall }>,
  now: number,
): readonly AIToolCall[] {
  const answer: ToolCall[] = [];
  let first = state.turns.length;
  while (first > 0 && state.turns[first - 1]!.speaker === "agent") {
    first -= 1;
  }
  const turns = state.turns.slice(first);
  for (const turn of turns) {
    for (const step of turn.steps ?? []) {
      const call = step.kind === "tool_call" ? state.toolCalls.get(step.id) : undefined;
      if (call) {
        answer.push(call);
      }
    }
  }
  const ids = new Set(answer.map((call) => call.tool_call_id));
  for (const id of startedAt.keys()) {
    if (!ids.has(id)) {
      startedAt.delete(id);
    }
  }
  for (const id of made.keys()) {
    if (!ids.has(id)) {
      made.delete(id);
    }
  }
  for (const call of answer) {
    if (!startedAt.has(call.tool_call_id)) {
      startedAt.set(call.tool_call_id, now - Math.max(0, call.duration_ms));
    }
  }
  const active =
    state.activity.kind === "responding" || state.activity.kind === "working" || turns.some((turn) => turn.done !== true);
  if (!active) {
    return [];
  }
  const calls = answer.map((from) => {
    const known = made.get(from.tool_call_id);
    if (known?.from === from) {
      return known.call;
    }
    const call = socketCallOf(from, startedAt.get(from.tool_call_id) ?? now);
    made.set(from.tool_call_id, { from, call });
    return call;
  });
  const talking = turns.some((turn) => turn.text.trim() !== "");
  // A failure stays: it says what went wrong, and a call screen has no reply to show it on later.
  return talking ? calls.filter((call) => !isFinished(call.status) || call.status === "failed") : calls;
}

/** A call as the session's socket last reported it, titled by what it is doing. */
function socketCallOf(state: ToolCall, startedAt: number): AIToolCall {
  const status: AIToolCallStatus = SOCKET_STATUS[state.status] ?? state.status;
  const finished = isFinished(status);
  const base = nonBlank(state.display_title) ?? humanized(state.tool);
  // What whoever runs it last said, then the router's own progress; nothing once it ended.
  const progress = finished ? undefined : (nonBlank(state.summary) ?? nonBlank(state.progress));
  let detail: string | undefined;
  if ((status === "failed" || status === "cancelled") && nonBlank(state.error)) {
    detail = state.error;
  } else if (progress && progress !== base) {
    detail = base;
  }
  return Object.freeze({
    id: state.tool_call_id,
    name: state.tool,
    title: progress ?? base,
    status,
    detail,
    startedAt,
    durationMs: state.duration_ms > 0 || finished ? state.duration_ms : undefined,
    executor: "server",
    approval: undefined,
    authorization: undefined,
  });
}

/** A call's status on the session's socket, as a reply's step says it. */
const SOCKET_STATUS: Partial<Record<string, AIToolCallStatus>> = {
  in_progress: "running",
  waiting: "awaiting_approval",
  success: "completed",
  failed: "failed",
  cancelled: "cancelled",
};

/** One attachment of a message as a part: a step the router wrote, or undefined for anything else. */
function partOf(message: object & { readonly id: string }, attachment: object, position: number, reading: MessageReading): MessagePart | undefined {
  const type = messageField(attachment, "type");
  if (typeof type !== "string" || !type.startsWith("ai_")) {
    return undefined;
  }
  const id = stringOf(messageField(attachment, "id")) ?? `${type}-${position}`;
  const version = intOf(messageField(attachment, "v")) ?? 1;
  if (version <= SUPPORTED_VERSION && type === "ai_reasoning") {
    const preview = stringOf(messageField(attachment, "preview"));
    const summary = stringOf(messageField(attachment, "summary"));
    return Object.freeze({
      type: "reasoning",
      id,
      // The stored step keeps only an opening of its thinking; the whole came with the live updates.
      text: reading.reasoningText(message.id, id) || preview || summary || "",
      summary,
      isStreaming: messageField(attachment, "status") === "streaming",
      durationMs: intOf(messageField(attachment, "duration_ms")),
    });
  }
  if (version <= SUPPORTED_VERSION && type === "ai_tool_call") {
    return Object.freeze({ type: "tool", call: stepCallOf(message, attachment, id, reading) });
  }
  return Object.freeze({ type: "other", id, kind: type, payload: fieldsOf(attachment) });
}

/**
 * A call as its step on a reply shows it. Its question and its sign-in show only when the call is
 * the person's to answer here (`asksPerson`): a card for somebody else, or on a message the agent
 * did not write, offers nothing.
 */
function stepCallOf(message: object, step: object, id: string, reading: MessageReading): AIToolCall {
  const raw = stringOf(messageField(step, "status")) ?? "running";
  // A client tool waiting for its device to run it is, for the person, running.
  const status: AIToolCallStatus = raw === "awaiting_client" ? "running" : raw;
  const name = stringOf(messageField(step, "name")) ?? "";
  const displayTitle = nonBlank(stringOf(messageField(step, "display_title")));
  const title = displayTitle ?? humanized(name);
  const summary = nonBlank(stringOf(messageField(step, "summary")));
  const duration = intOf(messageField(step, "duration_ms"));
  const durationMs = duration !== undefined && duration >= 0 ? duration : undefined;
  let approval: AIToolApproval | undefined;
  let authorization: AIToolAuthorization | undefined;
  if (asksPerson(message, step, reading)) {
    approval = approvalOf(id, objectOf(messageField(step, "approval")), status, title, summary);
    authorization = authorizationOf(id, objectOf(messageField(step, "authorization")), status, displayTitle, summary);
  }
  return Object.freeze({
    id,
    name,
    title,
    status,
    detail: summary === title ? undefined : summary,
    startedAt: reading.began(id, status, durationMs),
    durationMs,
    executor: stringOf(messageField(step, "executor")) ?? "server",
    approval,
    authorization,
  });
}

function approvalOf(
  id: string,
  asked: Record<string, unknown> | undefined,
  status: AIToolCallStatus,
  title: string,
  summary: string | undefined,
): AIToolApproval | undefined {
  // A question with no title asks nothing.
  const askedTitle = asked && stringOf(asked["title"]);
  if (asked && askedTitle) {
    return Object.freeze({
      id,
      title: askedTitle,
      message: stringOf(asked["message"]) ?? "",
      reason: nonBlank(stringOf(asked["reason"])),
      allowTitle: stringOf(asked["allow_title"]),
      declineTitle: stringOf(asked["decline_title"]),
      decision: stringOf(asked["decision"]),
      isSending: false,
      failed: false,
    });
  }
  if (status !== "awaiting_approval") {
    return undefined;
  }
  return Object.freeze({
    id,
    title,
    message: summary ?? "",
    reason: undefined,
    allowTitle: undefined,
    declineTitle: undefined,
    decision: undefined,
    isSending: false,
    failed: false,
  });
}

/**
 * The step's sign-in. One still asked for has a title and an http(s) page; one the router settled
 * (`expired`, `failed`, `declined`, `connected`) may have lost its page. One that expired or failed
 * can be started again, as the status or, from a router that names none, the step's summary says.
 */
function authorizationOf(
  id: string,
  asked: Record<string, unknown> | undefined,
  status: AIToolCallStatus,
  displayTitle: string | undefined,
  summary: string | undefined,
): AIToolAuthorization | undefined {
  if (!asked) {
    return status === "awaiting_authorization"
      ? Object.freeze({
          id,
          title: displayTitle ?? "Connect account",
          providerName: undefined,
          message: summary ?? "",
          url: undefined,
          connectTitle: undefined,
          declineTitle: undefined,
          status: undefined,
          isSending: false,
          failed: false,
          canRetry: false,
        })
      : undefined;
  }
  const providerName = stringOf(asked["provider_name"]) ?? stringOf(asked["provider"]);
  const title = stringOf(asked["title"]) ?? (providerName ? `Connect ${providerName}` : undefined);
  const page = webPage(stringOf(asked["url"]) ?? stringOf(asked["launch_url"]));
  const settled = stringOf(asked["status"])?.toLowerCase();
  if (!title || (!page && !settled)) {
    return undefined;
  }
  const retryable =
    (status === "cancelled" || status === "failed") &&
    (settled === "failed" ||
      settled === "expired" ||
      (settled === undefined && (summary === "The sign-in did not go through" || summary === "The sign-in expired")));
  return Object.freeze({
    id,
    title,
    providerName,
    message: stringOf(asked["message"]) ?? "",
    url: page && launchUrlOf(page, stringOf(asked["handoff_token"])),
    connectTitle: stringOf(asked["connect_title"]),
    declineTitle: stringOf(asked["decline_title"]),
    status: settled,
    isSending: false,
    failed: retryable,
    canRetry: retryable,
  });
}

/** The UI a reply carries in its `ai_ui` field, or undefined for none this SDK reads or one with nothing in it yet. */
function uiOf(field: unknown): UIPart | undefined {
  const ui = objectOf(field);
  const format = ui && stringOf(ui["format"]);
  const value = ui?.["content"];
  if (!ui || !format || value === undefined || value === null) {
    return undefined;
  }
  // A field newer than this SDK can lay its UI out differently.
  const version = ui["v"];
  if (typeof version === "number" && version > SUPPORTED_VERSION) {
    return undefined;
  }
  const content = typeof value === "string" ? value : JSON.stringify(value);
  if (!nonBlank(content)) {
    return undefined;
  }
  return Object.freeze({
    type: "ui",
    format,
    content,
    isStreaming: ui["status"] === "streaming",
    version: nonBlank(stringOf(ui["version"])),
  });
}

/** The sources a reply cites, as the router keeps them in its `support_message`: each once, and only a web page. */
function sourcesOf(field: unknown): SourcePart[] {
  const entries = objectOf(field)?.["sources"];
  if (!Array.isArray(entries)) {
    return [];
  }
  const seen = new Set<string>();
  const sources: SourcePart[] = [];
  entries.forEach((entry: unknown, index) => {
    const fields = objectOf(entry);
    const link = stringOf(fields?.["url"])?.trim();
    if (!fields || !link || !webPage(link)) {
      return;
    }
    const id = nonBlank(stringOf(fields["id"])) ?? `source-${index}`;
    if (seen.has(id)) {
      return;
    }
    seen.add(id);
    sources.push(
      Object.freeze({
        type: "source",
        id,
        title: nonBlank(stringOf(fields["title"])) ?? link,
        url: link,
        citation: nonBlank(stringOf(fields["citation"])),
      }),
    );
  });
  return sources;
}

/** The keys an attachment's own fields are read from, which `extraData` leaves out. */
const READ_KEYS = new Set(["type", "image_url", "asset_url", "thumb_url", "title", "fallback", "file_size", "mime_type"]);

/** A photo, a voice note, a video or a file a message carries, as `MessageAttachment`, or nothing for a step, a link preview or a kind of another sort. */
function attachmentOf(attachment: unknown): MessageAttachment[] {
  if (typeof attachment !== "object" || attachment === null) {
    return [];
  }
  const type = messageField(attachment, "type");
  if (typeof type !== "string" || type.startsWith("ai_")) {
    return [];
  }
  // Stream Chat's preview of a link in the message's text, which it adds on its own as an
  // `image` or a `video` (a page's picture, a YouTube player). It is not something the person
  // sent, and the link is already in the text: read as a photo it showed as an empty tile.
  if (stringOf(messageField(attachment, "og_scrape_url")) !== undefined) {
    return [];
  }
  const mimeType = stringOf(messageField(attachment, "mime_type"));
  const asset = stringOf(messageField(attachment, "asset_url"));
  let kind: MessageAttachment["kind"];
  let url: string | undefined;
  if (type === "image") {
    kind = "image";
    url = stringOf(messageField(attachment, "image_url")) ?? asset ?? stringOf(messageField(attachment, "thumb_url"));
  } else if (type === "audio" || type === "voiceRecording") {
    kind = "audio";
    url = asset;
  } else if (type === "video") {
    kind = "video";
    url = asset;
  } else if (type === "file") {
    kind = mimeType?.startsWith("image/") ? "image" : mimeType?.startsWith("audio/") ? "audio" : mimeType?.startsWith("video/") ? "video" : "file";
    url = asset;
  } else {
    return [];
  }
  const size = Number(messageField(attachment, "file_size"));
  const extraData = Object.fromEntries(Object.entries(fieldsOf(attachment)).filter(([key]) => !READ_KEYS.has(key)));
  return [
    Object.freeze({
      kind,
      url,
      name: stringOf(messageField(attachment, "title")) ?? stringOf(messageField(attachment, "fallback")),
      size: Number.isFinite(size) && size > 0 ? size : undefined,
      mimeType,
      extraData: Object.freeze(extraData),
    }),
  ];
}

function branchOf(index: number, count: number, of: MessageBranch["of"]): MessageBranch {
  return Object.freeze({ index, count, of });
}

/** An attachment's fields, its `custom` ones (stream-chat 10) merged under its own. */
function fieldsOf(attachment: object): Readonly<Record<string, unknown>> {
  const { custom, ...own } = attachment as Record<string, unknown>;
  return Object.freeze({ ...objectOf(custom), ...own });
}

/** A web page's address, or undefined for anything that is not an `http` or `https` one with a host. */
function webPage(link: string | undefined): string | undefined {
  if (!link) {
    return undefined;
  }
  try {
    const url = new URL(link);
    return (url.protocol === "http:" || url.protocol === "https:") && url.host !== "" ? link : undefined;
  } catch {
    return undefined;
  }
}

function objectOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/** A string that is not empty, or undefined for anything else. */
function stringOf(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

/** The text, or undefined for none or only spaces. */
function nonBlank(value: string | undefined): string | undefined {
  return value !== undefined && value.trim() !== "" ? value : undefined;
}

function intOf(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? Math.trunc(value) : undefined;
}
