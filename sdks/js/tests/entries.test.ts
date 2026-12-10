import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const source = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "src");
const read = (file: string): string => readFileSync(join(source, file), "utf8");

/** The source files `entry` reaches through its imports, type-only ones included. */
function reached(entry: string): Set<string> {
  const seen = new Set<string>();
  const queue = [entry];
  while (queue.length > 0) {
    const file = queue.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    for (const [, path] of read(file).matchAll(/from "(\.{1,2}\/[^"]+)\.js"/g)) {
      const base = join(dirname(file), path!);
      queue.push(existsSync(join(source, `${base}.ts`)) ? `${base}.ts` : `${base}.tsx`);
    }
  }
  return seen;
}

/** The files `entry` reaches that import `name`, or one of its subpaths. */
function importing(entry: string, name: string): string[] {
  const pattern = new RegExp(`from "${name.replace(/[/.]/g, "\\$&")}(/[^"]*)?"`);
  return [...reached(entry)].filter((file) => pattern.test(read(file)));
}

/** A static import of `name` that loads it: any but `import type`. */
const VALUE_IMPORT = (name: string) =>
  new RegExp(`(?:^|\\n)(?:import|export)\\s+(?!type\\s)[^;]*?from "${name.replace(/[/.]/g, "\\$&")}(/[^"]*)?"`);

/** The source files loading `entry` loads: its static imports and exports but types, followed. */
function loaded(entry: string): Set<string> {
  const seen = new Set<string>();
  const queue = [entry];
  while (queue.length > 0) {
    const file = queue.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    for (const [, path] of read(file).matchAll(/(?:^|\n)(?:import|export)\s+(?!type\s)[^;]*?from "(\.{1,2}\/[^"]+)\.js"/g)) {
      const base = join(dirname(file), path!);
      queue.push(existsSync(join(source, `${base}.ts`)) ? `${base}.ts` : `${base}.tsx`);
    }
  }
  return seen;
}

const REACT_ENTRIES = ["react.ts", "react/a2ui.ts", "react/a2ui-engine.ts"];

describe("the modules each entry reaches", () => {
  it("never reach the optional @stream-io/video-client, which only the /video entry needs", () => {
    for (const entry of ["index.ts", "chat.ts", ...REACT_ENTRIES]) {
      const offending = importing(entry, "@stream-io/video-client");
      assert.deepEqual(offending, [], `${entry} reaches it through ${offending.join(", ")}`);
    }
  });

  it("keep React behind the React entries", () => {
    for (const entry of ["index.ts", "chat.ts", "node.ts", "video.ts"]) {
      const offending = [...reached(entry)].filter(
        (file) => file.endsWith(".tsx") || /from "react(\/[^"]*)?"/.test(read(file)),
      );
      assert.deepEqual(offending, [], `${entry} reaches React through ${offending.join(", ")}`);
    }
  });

  it("keep the React entries free of Stream Chat, React Native and the side-effect entries", () => {
    for (const entry of REACT_ENTRIES) {
      for (const name of ["stream-chat", "react-native"]) {
        const offending = importing(entry, name);
        assert.deepEqual(offending, [], `${entry} reaches ${name} through ${offending.join(", ")}`);
      }
      const sideEffects = [...reached(entry)].filter((file) => file === "chat.ts" || file === "video.ts");
      assert.deepEqual(sideEffects, [], `${entry} reaches ${sideEffects.join(", ")}`);
    }
  });

  it("let a view load the A2UI core late: the /react/a2ui-engine entry never reaches it", () => {
    // What a web renderer imports before a reply shows A2UI. The core comes with `/react/a2ui`,
    // which the view loads later.
    for (const entry of ["react/a2ui-engine.ts"]) {
      const offending = [...loaded(entry)].filter((file) => VALUE_IMPORT("@a2ui/web_core").test(read(file)));
      assert.deepEqual(offending, [], `${entry} loads it through ${offending.join(", ")}`);
    }
  });

  it("leave the optional @a2ui/web_core to the /react/a2ui entry", () => {
    const offending = importing("react.ts", "@a2ui/web_core");
    assert.deepEqual(offending, [], `react.ts reaches it through ${offending.join(", ")}`);
  });

  it("touch no browser global when a React module loads, so React Native and servers can import them", () => {
    const files = (dir: string): string[] =>
      readdirSync(join(source, dir), { withFileTypes: true }).flatMap((item) =>
        item.isDirectory() ? files(join(dir, item.name)) : /\.tsx?$/.test(item.name) ? [join(dir, item.name)] : [],
      );
    const offending = ["react.ts", ...files("react")].flatMap((file) =>
      read(file)
        .split("\n")
        .filter((line) => /^[^\s/*].*(?<![\w$./"'`])(window|document|navigator)\./.test(line))
        .map((line) => `${file}: ${line}`),
    );
    assert.deepEqual(offending, []);
  });
});
