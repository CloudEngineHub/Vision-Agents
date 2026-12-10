import { mounted } from "./mounted.js";

/** A hook rendered in a component: what it answered last, rendered again with new props, and taken down. */
export interface Hooked<P, R> {
  readonly current: R;
  /** Every answer, in the order the component rendered them. */
  readonly results: readonly R[];
  rerender(props: P): void;
  settle(until: (current: R) => boolean): Promise<void>;
  unmount(): Promise<void>;
}

/** Renders `hook` with `props` in a browser's document, as `mounted` renders a component. */
export function hooked<P, R>(hook: (props: P) => R, props: P): Hooked<P, R> {
  const results: R[] = [];
  function Probe({ props }: { props: P }) {
    results.push(hook(props));
    return null;
  }
  const view = mounted(<Probe props={props} />);
  return {
    get current() {
      return results[results.length - 1] as R;
    },
    results,
    rerender: (next) => view.render(<Probe props={next} />),
    settle: (until) => view.settle(() => until(results[results.length - 1] as R)),
    unmount: () => view.unmount(),
  };
}
