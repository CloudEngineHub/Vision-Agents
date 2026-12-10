import { Linking } from "react-native";

import { AIUIHost as SharedAIUIHost, type AIUIHostOptions } from "@stream-io/stream-agents/react";

const byName = (a: { readonly name: string }, b: { readonly name: string }) =>
  a.name < b.name ? -1 : a.name > b.name ? 1 : 0;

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
    super(options.tools ? { ...options, tools: [...options.tools].sort(byName) } : options, openWithLinking);
  }

  override async runTool(
    name: string,
    args: Record<string, unknown> = {},
    { userInitiated = false }: { userInitiated?: boolean } = {},
  ): Promise<unknown> {
    const output = await super.runTool(name, args, { userInitiated });
    return output === undefined ? undefined : (JSON.parse(JSON.stringify(output)) as unknown);
  }
}
