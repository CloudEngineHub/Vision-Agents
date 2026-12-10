import { type AIToolApproval, type AIToolCall, previewMessage } from "@stream-io/stream-agents/chat";

/** A tool call of a reply, running unless told otherwise. */
export const toolCall = (fields: Partial<AIToolCall> = {}): AIToolCall => ({
  id: "call-1",
  name: "search_flights",
  title: "Searching flights",
  status: "running",
  detail: undefined,
  startedAt: undefined,
  durationMs: undefined,
  executor: "server",
  approval: undefined,
  authorization: undefined,
  ...fields,
});

/** The question a tool call asks the person before it runs. */
export const approval = (fields: Partial<AIToolApproval> = {}): AIToolApproval => ({
  id: "approval-1",
  title: "Book the flight?",
  message: "Books SKP to AMS on 12 May for €240.",
  reason: undefined,
  allowTitle: undefined,
  declineTitle: undefined,
  decision: undefined,
  isSending: false,
  failed: false,
  ...fields,
});

export const question = (id: string, text: string) => previewMessage({ id, role: "user", text });
export const reply = (id: string, text: string) => previewMessage({ id, role: "assistant", text });

/** The components the assistant sample describes once for every platform, as portable JSON. */
export const uiComponents = [
  {
    description: "One place of a plan, with its photo and a short summary.",
    events: [{ description: "Tapping the card asks you about the place.", name: "ask_about" }],
    name: "place_card",
    parameters: {
      properties: {
        note: { description: "One short line about it for this plan", type: "string" },
        title: { description: "The place's exact English Wikipedia title", type: "string" },
      },
      required: ["title"],
      type: "object",
      "x-order": ["title", "note"],
    },
  },
  {
    description: "A map of a plan with a pin for each place.",
    events: [{ description: "Tapping a pin asks you about that place.", name: "select_place" }],
    name: "trip_map",
    parameters: {
      properties: {
        places: {
          description: "Every place of the plan, with its coordinates",
          items: {
            properties: { latitude: { type: "number" }, longitude: { type: "number" }, name: { type: "string" } },
            required: ["name", "latitude", "longitude"],
            type: "object",
            "x-order": ["name", "latitude", "longitude"],
          },
          type: "array",
        },
      },
      required: ["places"],
      type: "object",
      "x-order": ["places"],
    },
  },
  {
    description: "The person's own calendar for the days of a plan.",
    events: [],
    name: "calendar_check",
    parameters: {
      properties: {
        end: { description: "The last day, as YYYY-MM-DD", format: "date", type: "string" },
        start: { description: "The first day, as YYYY-MM-DD", format: "date", type: "string" },
      },
      required: ["start", "end"],
      type: "object",
      "x-order": ["start", "end"],
    },
  },
];
