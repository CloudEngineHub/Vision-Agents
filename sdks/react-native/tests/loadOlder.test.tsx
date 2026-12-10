import { act, fireEvent, screen } from "@testing-library/react-native";
import { Text } from "react-native";

import { AIChatList } from "../src/session/list/AIChatList";
import { renderList } from "./list";

// A scroll event at the start of the list.
const atStart = {
  nativeEvent: {
    contentInset: { bottom: 0, left: 0, right: 0, top: 0 },
    contentOffset: { x: 0, y: 0 },
    contentSize: { height: 800, width: 400 },
    layoutMeasurement: { height: 800, width: 400 },
  },
};

const list = () => screen.getByTestId("ai-message-list-list");

// The person scrolling to the start of the list.
const scrollToStart = () => {
  act(() => {
    fireEvent.scroll(list(), atStart);
  });
};

const advance = (ms: number) => act(() => jest.advanceTimersByTimeAsync(ms));

const Chat = ({ loadOlderMessages }: { loadOlderMessages?: (() => Promise<boolean | void>) | undefined }) => (
  <AIChatList
    anchorKey={undefined}
    data={["Hi", "Hello"]}
    getItemType={() => "row"}
    keyExtractor={(row) => row}
    loadOlderMessages={loadOlderMessages}
    renderItem={({ item }) => <Text>{item}</Text>}
    testID="ai-message-list"
  />
);

describe("AIChatList loading older messages", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });

  afterEach(() => {
    jest.useRealTimers();
  });

  it("loads once the spinner has been in view a moment, and shows none once there are no more", async () => {
    const loads: number[] = [];
    const load = () => {
      loads.push(Date.now());
      return Promise.resolve();
    };
    const { rerender } = await renderList(<Chat loadOlderMessages={load} />);
    expect(screen.getByRole("progressbar", { name: "Loading older messages" })).toBeTruthy();
    // What opening the list at its start loaded is not this test's.
    loads.length = 0;

    scrollToStart();
    await advance(299);
    // A list that opens at its end would load for the frame its start shows.
    expect(loads).toHaveLength(0);
    await advance(1);
    expect(loads).toHaveLength(1);

    await rerender(<Chat />);
    expect(screen.queryByRole("progressbar")).toBeNull();
  });

  it("asks again after a load that failed, while the spinner stays in view", async () => {
    const loads: string[] = [];
    const load = () => {
      loads.push(loads.length === 0 ? "failed" : "loaded");
      return loads.length === 1 ? Promise.reject(new Error("offline")) : Promise.resolve();
    };
    await renderList(<Chat />);
    await act(async () => {
      screen.rerender(<Chat loadOlderMessages={load} />);
    });
    scrollToStart();
    await advance(300);
    expect(loads).toEqual(["failed"]);
    await advance(2999);
    // Asking at once again would hammer a backend that's down.
    expect(loads).toEqual(["failed"]);
    await advance(1);
    expect(loads).toEqual(["failed", "loaded"]);
  });

  it("waits 3 s after a load that settled as failed, as AgentSessionState settles one", async () => {
    const loads: string[] = [];
    // `AgentSessionState.loadOlderMessages()` never rejects: a failed load resolves to `false`.
    const load = () => {
      loads.push(loads.length === 0 ? "failed" : "loaded");
      return Promise.resolve(loads.length > 1);
    };
    await renderList(<Chat />);
    await act(async () => {
      screen.rerender(<Chat loadOlderMessages={load} />);
    });
    scrollToStart();
    await advance(300);
    expect(loads).toEqual(["failed"]);
    await advance(2999);
    expect(loads).toEqual(["failed"]);
    await advance(1);
    expect(loads).toEqual(["failed", "loaded"]);
  });

  it("waits for the list to come to rest", async () => {
    const loads: number[] = [];
    const load = () => {
      loads.push(Date.now());
      return Promise.resolve();
    };
    await renderList(<Chat />);
    await act(async () => {
      screen.rerender(<Chat loadOlderMessages={load} />);
    });

    // A finger holds the list at its start: what arrives above would push what's in view down.
    act(() => {
      fireEvent(list(), "scrollBeginDrag", atStart);
    });
    scrollToStart();
    await advance(1000);
    expect(loads).toHaveLength(0);

    // It lets go, and the list glides on.
    act(() => {
      fireEvent(list(), "scrollEndDrag", atStart);
      fireEvent(list(), "momentumScrollBegin", atStart);
    });
    await advance(1000);
    expect(loads).toHaveLength(0);

    act(() => {
      fireEvent(list(), "momentumScrollEnd", atStart);
    });
    await advance(300);
    expect(loads).toHaveLength(1);
  });
});
