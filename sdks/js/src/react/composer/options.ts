import type { ReactNode } from "react";

import type { CoreAgentStrings } from "../strings.js";
import type { ChatOption } from "./state.js";

/**
 * "Think harder" with `icon`, each view's own: a way to ask with a higher `reasoningEffort`,
 * `high` unless told otherwise. A view hands on what this returns as its `thinkHarderChatOption`.
 */
export const thinkHarderChatOptionWith =
  (icon: ReactNode) =>
  (strings: Pick<CoreAgentStrings, "thinkHarder" | "thinkHarderDescription">, reasoningEffort = "high"): ChatOption => ({
    id: "think-harder",
    title: strings.thinkHarder,
    description: strings.thinkHarderDescription,
    icon,
    reasoningEffort,
  });

export type ChatOptionsListProps = {
  readonly options: readonly ChatOption[];
  readonly selectedId: string | undefined;
  /** Called with the option the person picked. */
  readonly onSelect: (option: ChatOption) => void;
};
