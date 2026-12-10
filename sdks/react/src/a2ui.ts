// The renderer of A2UI 1.0 for `AIUIHost`, on the A2UI packages the app installs
// (`@a2ui/web_core` and `@a2ui/react`, which loads when a reply first shows A2UI).
export {
  type A2UIBasicComponent,
  type A2UIBasicComponentName,
  type A2UIRendererOptions,
  createA2UIRenderer,
} from "./a2ui/A2UIRenderer.js";

// What this package hands on from the views' shared core.
export * from "./shared/a2ui.js";
