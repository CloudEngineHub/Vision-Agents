import { AccessibilityInfo, StyleSheet, Text } from "react-native";

import { render, screen, waitFor } from "@testing-library/react-native";
import type { ReactTestRendererJSON, ReactTestRendererNode } from "react-test-renderer";

import { Shimmer } from "../src/internal/Shimmer";
import { AgentThemeProvider } from "../src/theme";

const NATIVE_SHIMMER = "StreamAgentsShimmerView";

const nativeShimmers = () => {
  const found: ReactTestRendererJSON[] = [];
  const visit = (node: ReactTestRendererNode) => {
    if (typeof node === "string") return;
    if (node.type === NATIVE_SHIMMER) found.push(node);
    node.children?.forEach(visit);
  };
  const root = screen.toJSON();
  (Array.isArray(root) ? root : root ? [root] : []).forEach(visit);
  return found;
};

describe("Shimmer", () => {
  afterEach(() => jest.restoreAllMocks());

  it("lays the native shimmer over its content, in the theme's shimmer color", () => {
    render(
      <AgentThemeProvider style={{ colors: { shimmer: "#ABCDEF" } }}>
        <Shimmer>
          <Text>Thinking</Text>
        </Shimmer>
      </AgentThemeProvider>,
    );

    const [shimmer] = nativeShimmers();
    expect(shimmer).toBeDefined();
    expect(shimmer?.children).toBeNull();
    expect(shimmer?.props).toMatchObject({
      baseColor: "transparent",
      duration: 1200,
      gradientColor: "#ABCDEF",
      pointerEvents: "none",
    });
    expect(StyleSheet.flatten(shimmer?.props.style)).toMatchObject({ ...StyleSheet.flatten(StyleSheet.absoluteFill), opacity: 0.8 });
    expect(screen.getByText("Thinking")).toBeTruthy();
  });

  it("leaves its content still while inactive", () => {
    render(
      <Shimmer active={false}>
        <Text>Done</Text>
      </Shimmer>,
    );

    expect(nativeShimmers()).toHaveLength(0);
    expect(screen.getByText("Done")).toBeTruthy();
  });

  it("holds still under Reduce Motion", async () => {
    jest.spyOn(AccessibilityInfo, "isReduceMotionEnabled").mockResolvedValue(true);
    render(
      <Shimmer>
        <Text>Thinking</Text>
      </Shimmer>,
    );

    await waitFor(() => expect(nativeShimmers()).toHaveLength(0));
    expect(screen.getByText("Thinking")).toBeTruthy();
  });
});
