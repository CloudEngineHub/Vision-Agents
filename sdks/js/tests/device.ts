import type { NetworkSource } from "../src/index.js";

/**
 * Runs `body` as a page whose browser says it is in `zone`, then puts the globals back.
 *
 * A page is told apart by its `document`, so an empty one stands in for it. The zone is what
 * `Intl.DateTimeFormat().resolvedOptions().timeZone` answers, stubbed so a test does not
 * depend on the zone of the machine running it; an Error is thrown from there instead.
 */
export function inPage<T>(zone: unknown, body: () => Promise<T>): Promise<T> {
  return reporting(zone, true, body);
}

/** Runs `body` off a page, on a machine whose `Intl` says it is in `zone`. */
export function offPage<T>(zone: unknown, body: () => Promise<T>): Promise<T> {
  return reporting(zone, false, body);
}

async function reporting<T>(zone: unknown, page: boolean, body: () => Promise<T>): Promise<T> {
  const global = globalThis as { document?: unknown };
  const hadDocument = "document" in global;
  const document = global.document;
  const format = Intl.DateTimeFormat;
  Intl.DateTimeFormat = function () {
    return {
      resolvedOptions: () => {
        if (zone instanceof Error) {
          throw zone;
        }
        return { timeZone: zone };
      },
    };
  } as unknown as typeof Intl.DateTimeFormat;
  if (page) {
    global.document = {};
  } else {
    delete global.document;
  }
  try {
    return await body();
  } finally {
    Intl.DateTimeFormat = format;
    if (hadDocument) {
      global.document = document;
    } else {
      delete global.document;
    }
  }
}

/**
 * A device's network as an app reports it through `setNetworkSource`, the way React Native's
 * NetInfo does where there is no browser: the test says when it goes and when it comes back.
 */
export class TestNetworkSource implements NetworkSource {
  private down = false;
  private readonly listeners = new Set<() => void>();

  offline(): boolean {
    return this.down;
  }

  subscribe(changed: () => void): () => void {
    this.listeners.add(changed);
    return () => this.listeners.delete(changed);
  }

  /** The device lost its network (`true`) or has it again (`false`). */
  set(down: boolean): void {
    this.down = down;
    for (const changed of [...this.listeners]) changed();
  }

  /** Calls its listeners with nothing changed, as NetInfo does when only the Wi-Fi's strength moved. */
  poke(): void {
    for (const changed of [...this.listeners]) changed();
  }

  /** How many are listening, so a test can tell one let go. */
  get listening(): number {
    return this.listeners.size;
  }
}
