const fs = require("fs");
const path = require("path");
// Reanimated's rule for Jest, with Worklets' inside it: their plain JS, not the `.native` files
// that need their native halves.
const reanimatedResolver = require("react-native-reanimated/jest/resolver");

// The tests run against the core's source, as the typecheck does, rather than a build that may not
// be there or may be older.
const coreSource = path.join(__dirname, "../js/src");
const coreEntries = {
  "@stream-io/stream-agents": "index.ts",
  "@stream-io/stream-agents/chat": "chat.ts",
  "@stream-io/stream-agents/react": "react.ts",
  "@stream-io/stream-agents/react/a2ui": "react/a2ui.ts",
  "@stream-io/stream-agents/video": "video.ts",
};

// What the core's source and the hoisted packages it reads import (react, the state store) is
// resolved from this package, not from the repository root, whose React is another version.
const manifest = require("./package.json");
const ownPackages = new Set([...Object.keys(manifest.dependencies), ...Object.keys(manifest.devDependencies)]);
const packageNameOf = (request) => request.split("/").slice(0, request.startsWith("@") ? 2 : 1).join("/");
const isBare = (request) => !request.startsWith(".") && !path.isAbsolute(request);
const isOutside = (basedir) => basedir !== __dirname && !basedir.startsWith(__dirname + path.sep);

module.exports = (request, options) => {
  const core = coreEntries[request];
  if (core) {
    return path.join(coreSource, core);
  }
  // The core's source imports its own modules as `./x.js`, which is `./x.ts` or `./x.tsx` on disk.
  if (options.basedir.startsWith(coreSource) && request.startsWith(".") && request.endsWith(".js")) {
    for (const extension of [".ts", ".tsx"]) {
      const source = path.resolve(options.basedir, request.replace(/\.js$/, extension));
      if (fs.existsSync(source)) {
        return source;
      }
    }
  }
  if (isBare(request) && isOutside(options.basedir) && ownPackages.has(packageNameOf(request))) {
    return reanimatedResolver(request, { ...options, basedir: __dirname });
  }
  return reanimatedResolver(request, options);
};
