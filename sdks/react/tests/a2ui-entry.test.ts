// What importing `@stream-io/stream-agents-react/a2ui` loads at once, as an app's bundler or
// browser follows it: its static imports, into the core's entries too, but not the dynamic ones.
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

import { describe, expect, it } from "vitest";

const sdks = resolve(__dirname, "../..");
const manifest = JSON.parse(readFileSync(join(sdks, "js/package.json"), "utf8")) as {
  exports: Record<string, { default: string }>;
};

// The core's source behind each of its entries, as its build makes them.
const coreEntry = (subpath: string) => {
  const entry = manifest.exports[subpath === "" ? "." : `./${subpath}`];
  if (!entry) throw new Error(`The core has no entry @stream-io/stream-agents/${subpath}`);
  return join(sdks, "js/src", entry.default.replace(/^\.\/dist\//, "").replace(/\.js$/, ".ts"));
};

const IMPORT = /(?:^|\n)(?:import|export)\s+(?!type\s)(?:[^;"]*?from\s+)?"([^"]+)"/g;

// The files and packages a file loads, followed through this package's and the core's own.
const loaded = (entry: string) => {
  const files = new Set<string>();
  const packages = new Set<string>();
  const queue = [entry];
  while (queue.length > 0) {
    const file = queue.pop()!;
    if (files.has(file)) continue;
    files.add(file);
    for (const [, specifier] of readFileSync(file, "utf8").matchAll(IMPORT)) {
      if (specifier!.startsWith(".")) {
        const base = join(dirname(file), specifier!.replace(/\.js$/, ""));
        const found = [".ts", ".tsx"].map((extension) => base + extension).find((path) => existsSync(path));
        if (found) queue.push(found);
      } else if (/^@stream-io\/stream-agents(?:\/|$)/.test(specifier!)) {
        queue.push(coreEntry(specifier!.replace(/^@stream-io\/stream-agents\/?/, "")));
      } else {
        packages.add(specifier!);
      }
    }
  }
  return { files: [...files].map((file) => relative(sdks, file)), packages };
};

describe("importing @stream-io/stream-agents-react/a2ui", () => {
  it("loads neither the A2UI core nor @a2ui/react until a reply shows A2UI", () => {
    const { files, packages } = loaded(join(sdks, "react/src/a2ui.ts"));
    expect(files).toContain("react/src/a2ui/A2UIRenderer.tsx");
    expect(files).toContain("js/src/react/a2ui-engine.ts");
    expect([...packages].filter((name) => name.startsWith("@a2ui/"))).toEqual([]);
  });
});
