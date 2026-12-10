import { randomUUID } from "@stream-io/stream-agents/react";
import { Platform } from "react-native";

import NativeStreamAgentsAgent from "../native-specs/NativeStreamAgentsAgent";

// Used when the app is built without the package's native code, so the id still holds for as long
// as the app runs.
let inMemoryId: string | undefined;

/** A stable identifier for this install, for addressing client tool calls to it. */
export const AIClientIdentity = {
  /**
   * This install's identifier, created on first use and kept until the app's data is cleared:
   * `ios-…` in a file left out of backups, `android-…` in a file that isn't backed up. Without the
   * package's native code it lives in memory, for as long as the app runs.
   */
  installId(): string {
    try {
      const saved = NativeStreamAgentsAgent?.installId();
      if (saved) return saved;
    } catch {
      // Falls back to an id kept in memory.
    }
    inMemoryId ??= `${Platform.OS}-${randomUUID().replace(/-/g, "")}`;
    return inMemoryId;
  },
};
