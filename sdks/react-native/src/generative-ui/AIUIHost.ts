import { Linking } from "react-native";

import { AIUIHost as SharedAIUIHost, type AIUIHostOptions } from "@stream-io/stream-agents/react";

// Opens a web or email link the host allows, in the app that handles it.
const openWithLinking = (url: string) => {
  Linking.openURL(url).catch(() => undefined);
};

/**
 * The generated UI of one conversation: the renderers of the formats the agent writes, the
 * app's components and tools, what each reply's UI was left in, and where what the person does
 * goes. Give it to `MessageList` as `ui`; keep one per conversation, for as long as it shows.
 * Web and email links open with `Linking` unless `open` says otherwise. The counterpart of
 * `AIUIHost` in StreamChatAI.
 */
export class AIUIHost extends SharedAIUIHost {
  constructor(options: AIUIHostOptions) {
    super(options, openWithLinking);
  }
}
