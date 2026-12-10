import { AgentSessionState } from "@stream-io/stream-agents/chat";
import { act, screen } from "@testing-library/react-native";
import { GestureHandlerRootView } from "react-native-gesture-handler";

import { AgentSessionView, setNetworkSource } from "../src";
import { renderList } from "./list";

type MockNetInfoState = { isConnected: boolean | null };
type MockListener = (state: MockNetInfoState) => void;

// `@react-native-community/netinfo` as the app would have it: it answers a new listener with
// where the network is soon after, and then each time it changes.
jest.mock(
  "@react-native-community/netinfo",
  () => {
    const listeners = new Set<MockListener>();
    const netInfo = {
      state: { isConnected: true } as MockNetInfoState,
      addEventListener(listener: MockListener) {
        listeners.add(listener);
        void Promise.resolve().then(() => listener(netInfo.state));
        return () => listeners.delete(listener);
      },
      report(reading: MockNetInfoState) {
        netInfo.state = reading;
        for (const listener of [...listeners]) listener(reading);
      },
      get listening() {
        return listeners.size;
      },
    };
    return { __esModule: true, default: netInfo };
  },
  { virtual: true },
);

const fakeNetInfo = (): { report(state: MockNetInfoState): void; readonly listening: number } =>
  require("@react-native-community/netinfo").default;

const BANNER = "You're offline. Messages will send when you're back.";

// A conversation that opens nothing until asked, so it shows at once and needs no router.
const idle = () => AgentSessionState.create(() => new Promise(() => undefined), { startsImmediately: false });

// Under the root an app has, as the views' other tests show them.
const show = (state: AgentSessionState) =>
  renderList(
    <GestureHandlerRootView>
      <AgentSessionView state={state} />
    </GestureHandlerRootView>,
  );

const flush = () => act(() => Promise.resolve());

describe("the device's network", () => {
  // First, while NetInfo has not been listened to: its very first reading counts.
  it("shows the offline banner for a device already offline when the conversation shows", async () => {
    fakeNetInfo().report({ isConnected: false });
    const state = idle();
    await show(state);
    await flush();
    expect(screen.getByText(BANNER)).toBeTruthy();

    act(() => fakeNetInfo().report({ isConnected: true }));
    expect(screen.queryByText(BANNER)).toBeNull();
    await act(() => state.close());
  });

  it("shows the offline banner while NetInfo says the device has no network, and hides it once it is back", async () => {
    const state = idle();
    await show(state);
    await flush();
    expect(screen.queryByText(BANNER)).toBeNull();

    act(() => fakeNetInfo().report({ isConnected: false }));
    expect(screen.getByText(BANNER)).toBeTruthy();

    act(() => fakeNetInfo().report({ isConnected: true }));
    expect(screen.queryByText(BANNER)).toBeNull();

    await act(() => state.close());
    expect(fakeNetInfo().listening).toBe(0);
  });

  it("does not take a network NetInfo cannot tell about for none", async () => {
    const state = idle();
    await show(state);
    await flush();
    act(() => fakeNetInfo().report({ isConnected: false }));
    expect(screen.getByText(BANNER)).toBeTruthy();

    act(() => fakeNetInfo().report({ isConnected: null }));
    expect(screen.queryByText(BANNER)).toBeNull();
    await act(() => state.close());
  });

  it("shows the banner from a network source the app sets in place of NetInfo", async () => {
    let connected = true;
    const listeners = new Set<() => void>();
    setNetworkSource({
      offline: () => !connected,
      subscribe: (changed) => {
        listeners.add(changed);
        return () => listeners.delete(changed);
      },
    });
    try {
      const state = idle();
      await show(state);
      expect(screen.queryByText(BANNER)).toBeNull();

      connected = false;
      act(() => {
        for (const changed of [...listeners]) changed();
      });
      expect(screen.getByText(BANNER)).toBeTruthy();
      act(() => fakeNetInfo().report({ isConnected: true }));
      expect(screen.getByText(BANNER)).toBeTruthy();
      await act(() => state.close());
    } finally {
      setNetworkSource(undefined);
    }
  });
});
