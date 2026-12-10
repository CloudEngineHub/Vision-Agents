import React from "react";

import { act, fireEvent, render, screen } from "@testing-library/react-native";

import { createA2UIRenderer } from "../src/a2ui/A2UIRenderer";
import { AIUIHost } from "../src/generative-ui/AIUIHost";
import { AIUIView } from "../src/generative-ui/AIUIView";
import { AgentThemeProvider } from "../src/theme";

type Status = { currentTime: number; didJustFinish: boolean; duration: number; playing: boolean };

const mockVideoPlayer = {
  currentTime: 0,
  listeners: new Map<string, () => void>(),
  pause: jest.fn(),
  play: jest.fn(),
  addListener(event: string, listener: () => void) {
    this.listeners.set(event, listener);
    return { remove: () => this.listeners.delete(event) };
  },
};
const mockAudioPlayer = { pause: jest.fn(), play: jest.fn(), seekTo: jest.fn(() => Promise.resolve()) };
const mockSources: string[] = [];
const mockSetAudioMode = jest.fn((_mode: object) => Promise.resolve());
const idle: Status = { currentTime: 0, didJustFinish: false, duration: 0, playing: false };
const mockAudio: { setStatus: (status: Status) => void; status: Status } = { setStatus: () => undefined, status: idle };

jest.mock(
  "expo-video",
  () => ({
    useVideoPlayer: (source: string) => {
      mockSources.push(source);
      return mockVideoPlayer;
    },
    VideoView: (props: object) => {
      const { View: MockView } = jest.requireActual<typeof import("react-native")>("react-native");
      return <MockView {...props} />;
    },
  }),
  { virtual: true },
);
jest.mock(
  "expo-audio",
  () => ({
    setAudioModeAsync: (mode: object) => mockSetAudioMode(mode),
    useAudioPlayer: (source: string) => {
      mockSources.push(source);
      return mockAudioPlayer;
    },
    useAudioPlayerStatus: () => {
      const { useEffect: mockUseEffect, useState: mockUseState } = jest.requireActual<typeof import("react")>("react");
      const [status, setStatus] = mockUseState(mockAudio.status);
      mockUseEffect(() => {
        mockAudio.setStatus = setStatus;
      }, []);
      return status;
    },
  }),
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
          {
            component: "Video",
            id: "clip",
            posterUrl: "https://example.com/poster.jpg",
            url: "https://example.com/clip.mp4",
          },
          {
            component: "AudioPlayer",
            description: "A song by the lake",
            id: "note",
            url: "https://example.com/song.mp3",
          },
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

const playButtons = () => screen.getAllByRole("button", { name: "Play" });

describe("video and audio in a reply's UI, with the app's players", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockSources.length = 0;
    mockAudio.status = idle;
  });

  it("plays the video in place on a tap, pauses it on another, and offers it again once it ends", async () => {
    await renderMedia();
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByTestId("a2ui-video")).toBeNull();
    expect(mockSources).toEqual([]);

    fireEvent.press(playButtons()[0]!);
    expect(screen.getByTestId("a2ui-video")).toBeTruthy();
    expect(mockSources).toEqual(["https://example.com/clip.mp4"]);
    expect(mockVideoPlayer.play).toHaveBeenCalledTimes(1);
    expect(mockSetAudioMode).toHaveBeenCalledWith({ playsInSilentMode: true });

    fireEvent.press(screen.getByRole("button", { name: "Pause" }));
    expect(mockVideoPlayer.pause).toHaveBeenCalledTimes(1);

    fireEvent.press(playButtons()[0]!);
    expect(mockVideoPlayer.play).toHaveBeenCalledTimes(2);
    mockVideoPlayer.currentTime = 42;
    act(() => mockVideoPlayer.listeners.get("playToEnd")?.());
    expect(mockVideoPlayer.currentTime).toBe(0);
    expect(playButtons()).toHaveLength(2);
  });

  it("loads the sound only once it is played, shows how far it is, and goes back to the start when it ends", async () => {
    const { toJSON } = await renderMedia();
    expect(screen.getByText("A song by the lake")).toBeTruthy();
    expect(mockSources).toEqual([]);

    mockAudio.status = { currentTime: 30, didJustFinish: false, duration: 120, playing: true };
    fireEvent.press(playButtons()[1]!);
    expect(mockSources).toEqual(["https://example.com/song.mp3"]);
    expect(mockSetAudioMode).toHaveBeenCalledWith({ playsInSilentMode: true });
    await act(async () => undefined);
    expect(mockAudioPlayer.play).toHaveBeenCalledTimes(1);
    expect(JSON.stringify(toJSON())).toContain('"width":"25%"');

    fireEvent.press(screen.getByRole("button", { name: "Pause" }));
    expect(mockAudioPlayer.pause).toHaveBeenCalledTimes(1);

    act(() => mockAudio.setStatus({ currentTime: 120, didJustFinish: true, duration: 120, playing: false }));
    expect(mockAudioPlayer.seekTo).toHaveBeenCalledWith(0);
    expect(JSON.stringify(toJSON())).toContain('"width":"0%"');
    expect(playButtons()).toHaveLength(2);
  });
});
