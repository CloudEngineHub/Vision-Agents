import { useLoadOlderScheduler } from "@stream-io/stream-agents/react";
import { type RefObject, useCallback, useRef } from "react";

import type { LegendListRef } from "@legendapp/list/react-native";

// How close to the start, as a share of the list's height, the spinner counts as in view.
const START_THRESHOLD = 0.1;

export type UseLoadOlderOptions = {
  listRef: RefObject<LegendListRef | null>;
  /** Loads the rows before the first one. `undefined` once there are none left. */
  loadOlderMessages?: (() => Promise<boolean | void> | void) | undefined;
};

/**
 * Loads older messages once the spinner above the turns has been in view a moment, and again
 * while it stays in view after a load that failed, or brought nothing while there is more. Only
 * while the list is at rest: on iOS, what arrives above while a finger holds the list, or while
 * it glides or bounces, pushes what is in view down rather than staying out of sight.
 *
 * Returns the list's handlers for it, or none while there is nothing to load.
 */
export const useLoadOlder = ({ listRef, loadOlderMessages }: UseLoadOlderOptions) => {
  const dragging = useRef(false);
  const gliding = useRef(false);
  const { schedule } = useLoadOlderScheduler({
    canLoadNow: () => !dragging.current && !gliding.current && !!listRef.current?.getState().isNearStart,
    load: loadOlderMessages,
  });
  // When the list comes to rest, a load the spinner asked for while it moved goes ahead. A glide
  // that follows the drag starts before the delay is up, and asks again when it ends.
  // A drag that stops a glide ends it, which may not say so itself.
  const onScrollBeginDrag = useCallback(() => {
    dragging.current = true;
    gliding.current = false;
  }, []);
  const onScrollEndDrag = useCallback(() => {
    dragging.current = false;
    schedule();
  }, [schedule]);
  const onMomentumScrollBegin = useCallback(() => {
    gliding.current = true;
  }, []);
  const onMomentumScrollEnd = useCallback(() => {
    gliding.current = false;
    schedule();
  }, [schedule]);

  if (!loadOlderMessages) return undefined;
  return {
    onMomentumScrollBegin,
    onMomentumScrollEnd,
    onScrollBeginDrag,
    onScrollEndDrag,
    onStartReached: schedule,
    onStartReachedThreshold: START_THRESHOLD,
  };
};
