// What the views of the basic catalog's components read from what the agent wrote, whichever
// platform draws them.
import type { ComponentContext } from "@a2ui/web_core";

import type { AIUIComponentContext } from "../generative-ui/component.js";
import type { AIUIHost } from "../generative-ui/host.js";
import { isRecord } from "../internal/values.js";

/** A value the agent wrote as the text it shows: nothing for none. */
export const textOf = (value: unknown) =>
  typeof value === "string" ? value : value === undefined || value === null ? "" : String(value);

/** What a part's checks found, when they failed: the messages of its `validationErrors`. */
export const errorsOf = ({
  isValid,
  validationErrors,
}: {
  isValid?: unknown;
  validationErrors?: unknown;
}) =>
  isValid === false && Array.isArray(validationErrors)
    ? validationErrors.filter((error): error is string => typeof error === "string")
    : [];

/** Whether the component `id` of a surface is a borderless Button. */
export const isBorderlessButton = (context: ComponentContext, id: unknown) => {
  if (typeof id !== "string") return false;
  const component = context.surfaceComponents.get(id);
  return component?.type === "Button" && component.properties.variant === "borderless";
};

/**
 * Where a borderless Button is among the follow-ups of a Column: `first`, or `after` another
 * borderless Button, which a hairline then parts it from. A borderless Button anywhere else, such
 * as in a Row, is not a follow-up, and reads as a link.
 */
export const followUpPlaceOf = (
  context: ComponentContext | undefined,
): "first" | "after" | undefined => {
  if (!context) return undefined;
  const { id } = context.componentModel;
  for (const parent of context.surfaceComponents.values) {
    const { children } = parent.properties;
    if (parent.type !== "Column" || !Array.isArray(children)) continue;
    const index = children.indexOf(id);
    if (index < 0) continue;
    return index > 0 && isBorderlessButton(context, children[index - 1]) ? "after" : "first";
  }
  return undefined;
};

/** What the agent tells assistive technology about a part, with its `accessibility`. */
export type A2UIAccessibility = {
  /** More to say about it. */
  description?: string | undefined;
  /** Whether to leave it out. */
  hidden?: boolean | undefined;
  /** What to call it. */
  label?: string | undefined;
  /** Whether to announce its changes, and how. */
  live?: "assertive" | "polite" | undefined;
};

const said = (value: unknown) =>
  value === undefined || value === null || value === "" ? undefined : String(value);

/** What the agent wrote in a part's `accessibility`, as each platform tells it. */
export const a2uiAccessibilityOf = (accessibility: unknown): A2UIAccessibility => {
  if (!isRecord(accessibility)) return {};
  const { description, hidden, label, live } = accessibility;
  const named = said(label);
  const described = said(description);
  return {
    ...(named ? { label: named } : {}),
    ...(described ? { description: described } : {}),
    ...(live === "polite" || live === "assertive" ? { live } : {}),
    ...(hidden === true ? { hidden: true } : {}),
  };
};

/** One of a ChoicePicker's options. */
export type A2UIChoiceOption = { label: string; value: string };

/**
 * A ChoicePicker's options as the agent wrote them: each with a string value, which one without
 * leaves out, and a label, its value when it has none.
 */
export const choiceOptionsOf = (options: unknown): A2UIChoiceOption[] =>
  Array.isArray(options)
    ? options.flatMap((option: unknown) => {
        if (!isRecord(option)) return [];
        const { label, value } = option;
        return typeof value === "string" ? [{ label: textOf(label) || value, value }] : [];
      })
    : [];

/**
 * How one of the app's components placed in a reply's UI tells the agent about its events: as
 * the person's next message, from the reply, naming the component.
 */
export const a2uiEmit =
  (host: AIUIHost, messageId: string, component: string): AIUIComponentContext["emit"] =>
  (event, label, payload = {}) =>
    void host.send({
      format: "a2ui",
      label,
      messageId,
      name: event,
      payload: { ...payload, component },
    });
