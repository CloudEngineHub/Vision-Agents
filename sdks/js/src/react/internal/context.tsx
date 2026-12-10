import { type Context, createContext, type ReactNode, useContext, useMemo } from "react";

/** A context whose providers each change some of its fields, over those of the provider above. */
export interface MergedContext<T extends object> {
  readonly Context: Context<T>;
  /** Hands the views inside it `value`'s fields over those of the nearest provider, else the defaults. */
  readonly Provider: (props: { value: Partial<T> | undefined; children?: ReactNode }) => ReactNode;
  /** The value of the nearest provider, else the defaults. */
  readonly useValue: () => T;
}

/** A context of `defaults` whose providers merge their fields over those of the provider above. */
export function createMergedContext<T extends object>(defaults: T): MergedContext<T> {
  const Context = createContext<T>(defaults);
  const useValue = (): T => useContext(Context);
  function Provider({ value, children }: { value: Partial<T> | undefined; children?: ReactNode }) {
    const outer = useValue();
    const merged = useMemo(() => (value ? { ...outer, ...value } : outer), [outer, value]);
    return <Context.Provider value={merged}>{children}</Context.Provider>;
  }
  return { Context, Provider, useValue };
}
