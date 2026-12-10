import { createContext } from "react";

/**
 * Spaces out the parts of a reply's UI that come in together, so they come in one after another
 * rather than at once. The counterpart of `AIUICascade` in StreamChatAI.
 */
export class AIUICascade {
  /** How long after the part before it a part comes in, in seconds. */
  static readonly step = 0.1;
  /** The longest a part waits for the parts before it, in seconds. */
  static readonly longestWait = 0.4;

  private next = 0;

  /** How long a part that comes in at `now`, in seconds, waits for the parts before it. */
  delay(now = (typeof performance === "undefined" ? Date.now() : performance.now()) / 1000) {
    const start = Math.min(Math.max(now, this.next), now + AIUICascade.longestWait);
    this.next = start + AIUICascade.step;
    return start - now;
  }
}

/** How the parts of a reply's UI come in, as each platform's entrance reads it. */
export type AIUIStage = {
  cascade: AIUICascade;
  /** Whether what shows now comes in with the part around it, rather than on its own. */
  isCarried: boolean;
};

/**
 * The stage of the reply's UI a part is in, which each platform's entrance provides around the
 * reply's UI and each part inside it, so a part knows whether it comes in on its own.
 */
export const AIUIStageContext = createContext<AIUIStage | undefined>(undefined);
