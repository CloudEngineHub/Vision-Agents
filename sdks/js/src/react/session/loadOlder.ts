import { useCallback, useEffect, useMemo, useRef } from "react";

// How long the spinner above the turns stays in view before older messages load, so a list that
// opens at its end does not load for the frame its start shows.
const LOAD_OLDER_DELAY_MS = 300;
// How long to wait before asking again after loading older messages failed.
const LOAD_OLDER_RETRY_MS = 3000;

export type LoadOlderSchedulerOptions = {
  /**
   * Loads the messages before the first one, settling once the load is over, as
   * `AgentSessionState.loadOlderMessages()` does: it failed when it resolves to `false` or rejects.
   * `undefined` once there are none left.
   */
  readonly load: (() => Promise<boolean | void> | void) | undefined;
  /**
   * Whether a load may start now: the spinner above the turns is in view, and the list is at rest.
   * Read when a load is due, not when it is asked for.
   */
  readonly canLoadNow: () => boolean;
};

/** What `useLoadOlderScheduler` answers. The same object on every render. */
export type LoadOlderScheduler = {
  /**
   * Asks for older messages once the spinner has been in view a moment: a load asked for again
   * before then waits from the start. Call it when the spinner comes into view, and when the list
   * comes to rest with it in view.
   */
  schedule(): void;
  /** Drops a load asked for and not yet started, as when the spinner leaves the view. */
  cancel(): void;
};

/**
 * When a list loads older messages: once the spinner above its turns has been in view a moment
 * (300 ms), and again while it stays in view after each load, a moment later, or 3 s later when
 * the load failed. Never two at once, never while `canLoadNow()` is false, and nothing once the
 * component is gone. The list's own handlers, such as an `IntersectionObserver` or a list's
 * start-reached event, call `schedule()`.
 */
export const useLoadOlderScheduler = ({ canLoadNow, load }: LoadOlderSchedulerOptions): LoadOlderScheduler => {
  const latest = useRef({ canLoadNow, load });
  latest.current = { canLoadNow, load };
  const loading = useRef(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const mounted = useRef(true);

  const scheduleIn = useCallback((delay: number) => {
    clearTimeout(timer.current);
    timer.current = setTimeout(async () => {
      const { canLoadNow, load } = latest.current;
      if (loading.current || !load || !canLoadNow()) {
        return;
      }
      loading.current = true;
      let failed = false;
      try {
        failed = (await load()) === false;
      } catch {
        failed = true;
      }
      loading.current = false;
      if (mounted.current) {
        scheduleIn(failed ? LOAD_OLDER_RETRY_MS : LOAD_OLDER_DELAY_MS);
      }
    }, delay);
  }, []);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      clearTimeout(timer.current);
    };
  }, []);

  return useMemo(
    () => ({
      cancel: () => clearTimeout(timer.current),
      schedule: () => scheduleIn(LOAD_OLDER_DELAY_MS),
    }),
    [scheduleIn],
  );
};
