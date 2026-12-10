import React from "react";
import { Pressable, StyleSheet, Text, View } from "react-native";

import { act, fireEvent, render, screen } from "@testing-library/react-native";
import { getAnimatedStyle as reanimatedStyleOf } from "react-native-reanimated";

import {
  AIUIComponentView,
  AIUIHost,
  type AIUIRenderer,
  AIUIView,
  defineAIUIComponent,
  parseAIUIComponentDefinition,
} from "../src";

// Shows a document's text as a card, or nothing for the content `nothing`.
const cardRenderer: AIUIRenderer = {
  createEngine: () => ({
    view: (document) =>
      document.content === "nothing" ? null : <Text testID="card">{String(document.content)}</Text>,
  }),
  format: "a2ui",
  supports: (version) => version === undefined || version === "1.0",
};

const makeHost = (fields: Partial<ConstructorParameters<typeof AIUIHost>[0]> = {}) =>
  new AIUIHost({ renderers: [cardRenderer], send: () => undefined, ...fields });

// Reanimated types this as its web stub, which takes nothing; under Jest it reads the style a view's
// animation last set.
const animatedStyleOf = reanimatedStyleOf as unknown as (view: { props: Record<string, unknown> }) => {
  opacity?: number;
};

// How far a reply's UI has come in: the opacity of the stage it enters on.
const stageOpacityOf = (text: string) => {
  let node = screen.getByText(text).parent;
  while (node) {
    const style = StyleSheet.flatten(node.props.style);
    if (style && style.transformOrigin === "top") return animatedStyleOf(node).opacity ?? 1;
    node = node.parent;
  }
  return undefined;
};

// React's console.error, as a fixture that keeps what it was handed: a view that throws logs it.
const withLoggedErrors = async (run: (logged: unknown[][]) => Promise<void>) => {
  const logged: unknown[][] = [];
  const { error } = console;
  console.error = (...args: unknown[]) => logged.push(args);
  try {
    await run(logged);
  } finally {
    console.error = error;
  }
};

describe("AIUIView", () => {
  it("shows one reply’s UI outside a conversation, or nothing when no renderer shows it", () => {
    const ui = makeHost();
    const { rerender } = render(
      <AIUIView
        document={{ content: "Alone", format: "a2ui", isStreaming: false, version: undefined }}
        host={ui}
        messageId="a1"
      />,
    );
    expect(screen.getByTestId("card")).toHaveTextContent("Alone");
    rerender(
      <AIUIView
        document={{ content: "x", format: "openui", isStreaming: false, version: undefined }}
        host={ui}
        messageId="a1"
      />,
    );
    expect(screen.queryByTestId("card")).toBeNull();
  });

  it("shows another reply’s UI in the same views, as it would in its own", () => {
    const ui = makeHost();
    const view = (messageId: string, content: string, isStreaming: boolean) => (
      <AIUIView
        document={{ content, format: "a2ui", isStreaming, version: undefined }}
        host={ui}
        messageId={messageId}
      />
    );
    // One frame after each render: a reply from history shows whole by then, one coming in has
    // barely started.
    const frame = () => act(() => jest.advanceTimersByTime(16));
    jest.useFakeTimers();
    try {
      const { rerender } = render(view("a1", "Being written", true));
      frame();
      const card = screen.getByTestId("card");
      expect(stageOpacityOf("Being written")).toBeLessThan(0.5);

      rerender(view("a2", "From history", false));
      frame();
      expect(screen.getByTestId("card")).toBe(card);
      expect(stageOpacityOf("From history")).toBe(1);

      rerender(view("a3", "Also being written", true));
      frame();
      expect(screen.getByTestId("card")).toBe(card);
      expect(stageOpacityOf("Also being written")).toBeLessThan(0.5);
    } finally {
      jest.useRealTimers();
    }
  });

  it("shows nothing of a reply whose UI throws, and has the host show its text", async () => {
    const Broken = (): React.ReactElement => {
      throw new Error("Broken UI");
    };
    const throwing: AIUIRenderer = {
      createEngine: () => ({ view: () => <Broken /> }),
      format: "a2ui",
    };
    const failures: string[] = [];
    const ui = new AIUIHost({
      onRenderError: (_, messageId) => failures.push(messageId),
      renderers: [throwing],
      send: () => undefined,
    });
    await withLoggedErrors(async () => {
      render(
        <AIUIView
          document={{ content: "card", format: "a2ui", isStreaming: false, version: undefined }}
          host={ui}
          messageId="a1"
        />,
      );
      await act(() => Promise.resolve());
    });
    expect(screen.toJSON()).toBeNull();
    expect(ui.hasFailed("a1")).toBe(true);
    expect(failures).toEqual(["a1"]);
  });
});

describe("AIUIComponentView", () => {
  const definition = parseAIUIComponentDefinition({
    description: "One place of a plan.",
    events: [{ description: "Asks about the place.", name: "ask_about" }],
    name: "place_card",
    parameters: {
      properties: { place_note: { type: "string" }, title: { type: "string" } },
      required: ["title"],
      "x-order": ["title", "place_note"],
    },
  });
  if (!definition) throw new Error("no definition");
  const placeCard = defineAIUIComponent<{ placeNote?: string; title: string }>(
    definition,
    ({ args, context }) => (
      <Pressable
        accessibilityRole="button"
        onPress={() =>
          context.emit("ask_about", `Tell me more about ${args.title}`, { title: args.title })
        }
      >
        <Text>
          {args.title}
          {args.placeNote ? ` · ${args.placeNote}` : null}
        </Text>
      </Pressable>
    ),
  );

  it("shows an app’s component once its arguments fit, and tells the agent what was done", () => {
    // What the component told the agent, as the renderer's `emit` would send it.
    const emitted: unknown[][] = [];
    const context = {
      emit: (...event: unknown[]) => emitted.push(event),
      host: makeHost(),
      isStreaming: true,
      messageId: "a1",
    };
    const { rerender } = render(
      <AIUIComponentView args={{ place_note: "Best at" }} component={placeCard} context={context} />,
    );
    expect(screen.queryByRole("button")).toBeNull();

    rerender(
      <AIUIComponentView
        args={{ place_note: "Best at sunset", title: "Kaneo" }}
        component={placeCard}
        context={context}
      />,
    );
    fireEvent.press(screen.getByRole("button", { name: "Kaneo · Best at sunset" }));
    expect(emitted).toEqual([["ask_about", "Tell me more about Kaneo", { title: "Kaneo" }]]);
  });

  it("leaves out only an app’s component that throws, and says so once the reply is written", async () => {
    const mapDefinition = parseAIUIComponentDefinition({
      description: "A map.",
      name: "trip_map",
      parameters: { properties: { title: { type: "string" } }, required: ["title"] },
    });
    if (!mapDefinition) throw new Error("no definition");
    const tripMap = defineAIUIComponent<{ title: string }>(mapDefinition, ({ args }) => {
      if (args.title === "nowhere") throw new Error("No places");
      return <Text testID="map">{args.title}</Text>;
    });
    const withMap: AIUIRenderer = {
      createEngine: (host) => ({
        view: (document, messageId) => (
          <View>
            <Text testID="card">Plan</Text>
            <AIUIComponentView
              args={{ title: String(document.content) }}
              component={tripMap}
              context={{
                emit: () => undefined,
                host,
                isStreaming: document.isStreaming,
                messageId,
              }}
            />
          </View>
        ),
      }),
      format: "a2ui",
    };
    const failures: string[] = [];
    const ui = new AIUIHost({
      onRenderError: (_, messageId) => failures.push(messageId),
      renderers: [withMap],
      send: () => undefined,
    });
    const view = (content: string, isStreaming: boolean) => (
      <AIUIView
        document={{ content, format: "a2ui", isStreaming, version: undefined }}
        host={ui}
        messageId="a1"
      />
    );
    await withLoggedErrors(async () => {
      const { rerender } = render(view("nowhere", true));
      await act(() => Promise.resolve());
      expect(screen.getByTestId("card")).toBeTruthy();
      expect(screen.queryByTestId("map")).toBeNull();
      expect(failures).toEqual([]);

      rerender(view("Ohrid", true));
      await act(() => Promise.resolve());
      expect(screen.getByTestId("map")).toHaveTextContent("Ohrid");

      rerender(view("nowhere", false));
      await act(() => Promise.resolve());
      expect(screen.getByTestId("card")).toBeTruthy();
      expect(screen.queryByTestId("map")).toBeNull();
      expect(failures).toEqual(["a1"]);
    });
  });
});
