import react from "@vitejs/plugin-react";
import { defineConfig, searchForWorkspaceRoot } from "vite";

export default defineConfig({
  plugins: [react()],
  // @stream-io/stream-agents is the workspace's sdks/js, whose build imports these from
  // sdks/js. One copy each, this app's: a second React breaks hooks, and a second state store
  // or chat or video client is a different class from the one the app holds.
  resolve: { dedupe: ["react", "stream-chat", "@stream-io/state-store", "@stream-io/video-client"] },
  server: {
    // The router takes a sign-in's return page only on the origin the session named, and an
    // http one only on localhost, so the page is always served here.
    host: "localhost",
    port: 5173,
    strictPort: true,
    // The trip components are described beside the agent in `assistant`, for every platform.
    fs: { allow: [searchForWorkspaceRoot(process.cwd()), "../assistant/UIComponents.json"] },
    // `assistant`'s backend answers no browser of another origin, so it is reached
    // through this server instead.
    proxy: {
      "/backend": {
        target: process.env.BACKEND_URL ?? "http://localhost:8098",
        rewrite: (path) => path.replace(/^\/backend/, ""),
      },
    },
  },
  build: { rolldownOptions: { input: { main: "index.html", connected: "connected.html" } } },
});
