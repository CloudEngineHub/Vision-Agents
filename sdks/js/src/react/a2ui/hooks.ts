// The hooks the views of a reply's surfaces share.
import { effect, getValue, peekValue, type Signal } from "@a2ui/web_core";
import {
  type Dispatch,
  type SetStateAction,
  useCallback,
  useContext,
  useState,
  useSyncExternalStore,
} from "react";

import { A2UIReplyContext } from "./contexts.js";

const resolve = <T>(initial: T | (() => T)) =>
  typeof initial === "function" ? (initial as () => T)() : initial;

/** `useState` for a part's own state, which starts again from `initial` for another reply. */
export const useReplyState = <T>(initial: T | (() => T)): [T, Dispatch<SetStateAction<T>>] => {
  const messageId = useContext(A2UIReplyContext)?.messageId;
  const [held, setHeld] = useState(() => ({ messageId, value: resolve(initial) }));
  let { value } = held;
  if (held.messageId !== messageId) {
    value = resolve(initial);
    setHeld({ messageId, value });
  }
  const setValue = useCallback<Dispatch<SetStateAction<T>>>(
    (next) =>
      setHeld((current) => ({
        ...current,
        value: typeof next === "function" ? (next as (value: T) => T)(current.value) : next,
      })),
    [],
  );
  return [value, setValue];
};

/** The value of an A2UI signal, following it. */
export const useSignalValue = <T>(signal: Signal<T>) => {
  const subscribe = useCallback(
    (onChange: () => void) =>
      effect(() => {
        getValue(signal);
        onChange();
      }),
    [signal],
  );
  const getSnapshot = useCallback(() => peekValue(signal), [signal]);
  return useSyncExternalStore(subscribe, getSnapshot);
};
