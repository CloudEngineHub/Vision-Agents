import React from "react";

import { act, fireEvent, render, screen } from "@testing-library/react-native";

import { createA2UIRenderer } from "../src/a2ui/A2UIRenderer";
import { AIUIHost } from "../src/generative-ui/AIUIHost";
import { AIUIView } from "../src/generative-ui/AIUIView";
import { AgentThemeProvider } from "../src/theme";

type VideoProps = {
  audioOnly?: boolean;
  onEnd?: () => void;
  onProgress?: (progress: { currentTime: number; seekableDuration: number }) => void;
  paused: boolean;
  source: { uri: string };
};

const mockShown: VideoProps[] = [];
const mockSeek = jest.fn();

jest.mock(
  "react-native-video",
  () => {
    const { forwardRef, useImperativeHandle } = jest.requireActual<typeof import("react")>("react");
    const { View } = jest.requireActual<typeof import("react-native")>("react-native");
    return {
      __esModule: true,
      default: forwardRef((props: VideoProps, ref) => {
        useImperativeHandle(ref, () => ({ seek: mockSeek }));
        mockShown.push(props);
        return <View testID={props.audioOnly ? "rn-audio" : "rn-video"} />;
      }),
    };
  },
  { virtual: true },
);

const line = (message: Record<string, unknown>) => JSON.stringify({ version: "1.0", ...message });

const renderMedia = async () => {
  const ui = new AIUIHost({ renderers: [createA2UIRenderer()], send: () => undefined });
  const lines = [
    line({ createSurface: { surfaceId: "s" } }),
    line({
      updateComponents: {
        components: [
          { children: ["clip", "note"], component: "Column", id: "root" },
          { component: "Video", id: "clip", url: "https://example.com/clip.mp4" },
          { component: "AudioPlayer", id: "note", url: "https://example.com/song.mp3" },
        ],
        surfaceId: "s",
      },
    }),
  ];
  const result = render(
    <AgentThemeProvider>
      <AIUIView
        document={{ content: lines.join("\n"), format: "a2ui", isStreaming: false, version: "1.0" }}
        host={ui}
        messageId="a1"
      />
    </AgentThemeProvider>,
  );
  await act(() => Promise.resolve());
  return result;
};

const last = (testID: string) => mockShown.filter((props) => (props.audioOnly ? "rn-audio" : "rn-video") === testID).at(-1)!;

describe("video and audio in a reply's UI, with react-native-video", () => {
  it("plays both with it, the sound without a picture, and back to the start when each ends", async () => {
    const { toJSON } = await renderMedia();
    expect(screen.queryByRole("link")).toBeNull();
    expect(mockShown).toEqual([]);

    fireEvent.press(screen.getAllByRole("button", { name: "Play" })[0]!);
    expect(last("rn-video")).toMatchObject({
      ignoreSilentSwitch: "ignore",
      paused: false,
      source: { uri: "https://example.com/clip.mp4" },
    });
    act(() => last("rn-video").onEnd?.());
    expect(mockSeek).toHaveBeenCalledWith(0);
    expect(last("rn-video").paused).toBe(true);

    fireEvent.press(screen.getAllByRole("button", { name: "Play" })[1]!);
    expect(last("rn-audio")).toMatchObject({
      ignoreSilentSwitch: "ignore",
      paused: false,
      source: { uri: "https://example.com/song.mp3" },
    });
    act(() => last("rn-audio").onProgress?.({ currentTime: 15, seekableDuration: 60 }));
    expect(JSON.stringify(toJSON())).toContain('"width":"25%"');
    fireEvent.press(screen.getByRole("button", { name: "Pause" }));
    expect(last("rn-audio").paused).toBe(true);
  });
});
