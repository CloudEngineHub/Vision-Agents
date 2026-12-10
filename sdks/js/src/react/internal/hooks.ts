import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

/**
 * `useLayoutEffect` where there is a screen to lay out (a browser, React Native), `useEffect`
 * under server rendering, where it would warn.
 */
export const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

/**
 * A function whose identity never changes and that always calls the latest `callback`, safe as
 * an effect's dependency or a prop without stale closures.
 *
 * Do not wrap a function that returns elements, such as a list's render function: React cannot
 * tell when its output should change. A plain `useCallback` is enough where it suffices.
 */
export function useStableCallback<A extends unknown[], R>(callback: (...args: A) => R): (...args: A) => R {
  const ref = useRef(callback);
  ref.current = callback;
  return useCallback((...args: A) => ref.current(...args), []);
}

/** `Date.now()`, read again every `intervalMs` while `active`. */
export function useNow(active: boolean, intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) {
      return;
    }
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(timer);
  }, [active, intervalMs]);
  return now;
}
