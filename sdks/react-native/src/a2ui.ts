// Reads the device's network from `@react-native-community/netinfo` when the app has it, as the
// main entry does, for an app that imports only this one.
import "./internal/network";

// The A2UI renderer for `AIUIHost`, on the A2UI core the app installs (`@a2ui/web_core`): its own
// entry point, so an app whose agent never writes A2UI doesn't bundle the A2UI core.
export { type A2UIRendererOptions, createA2UIRenderer } from "./a2ui/A2UIRenderer";
export { A2UIChild, A2UIChildren } from "./a2ui/A2UISurface";
export { A2UI_BASIC_COMPONENTS } from "./a2ui/components/basicComponents";
export type { A2UIComponentProps, A2UIComponents, A2UIIcon, A2UIIcons } from "./a2ui/components/types";

// What this package hands on from the views' shared core.
export * from "./shared/a2ui";
