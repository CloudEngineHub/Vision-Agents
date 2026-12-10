import { readFileSync } from "node:fs";
import { defineConfig } from "vite";

// semantic-release writes the version it releases into package.json just before `npm publish`
// runs prepublishOnly, which runs this build: the version read here is the one published.
const manifest = JSON.parse(readFileSync(new URL("./package.json", import.meta.url), "utf8")) as {
  version: string;
  exports: Record<string, { default: string }>;
  peerDependencies: Record<string, string>;
  dependencies: Record<string, string>;
};

// One entry per subpath in `exports`: "./dist/chat.js" is built from "src/chat.ts".
const entries = Object.fromEntries(
  Object.values(manifest.exports).map(({ default: file }) => {
    const name = file.replace(/^\.\/dist\//, "").replace(/\.js$/, "");
    return [name, `src/${name}.ts`];
  }),
);

const reactEntries = new Set(Object.keys(entries).filter((name) => name === "react" || name.startsWith("react/")));

// The peers stay the app's own copies, and Node's modules stay Node's. So does the one
// dependency: `StateStore` is a class with protected members, which TypeScript tells apart by
// where it was declared, so a copy built in here would not be the one Stream's other packages
// hand to `useStateStore`.
const peers = [...Object.keys(manifest.peerDependencies), ...Object.keys(manifest.dependencies)];

export default defineConfig({
  define: { __SDK_VERSION__: JSON.stringify(manifest.version) },
  build: {
    outDir: "dist",
    target: "es2023",
    minify: false,
    lib: { entry: entries, formats: ["es"], fileName: (_format, name) => `${name}.js` },
    rolldownOptions: {
      external: (id) => id.startsWith("node:") || peers.some((peer) => id === peer || id.startsWith(`${peer}/`)),
      // A module per source file, laid out as tsc lays them out, so the subpaths share one copy
      // of each and `sideEffects` still names chat.js and video.js.
      output: {
        preserveModules: true,
        preserveModulesRoot: "src",
        // The React entries hold contexts and hooks: a React Server Component that imports one
        // treats it as client code. The modules behind them are reached only through them.
        banner: (chunk) => (chunk.isEntry && reactEntries.has(chunk.name) ? '"use client";' : ""),
      },
    },
  },
});
