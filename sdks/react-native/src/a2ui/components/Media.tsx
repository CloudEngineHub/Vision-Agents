// A2UI's Video and AudioPlayer, played in place with the player the app has: expo-video or
// react-native-video for video, expo-audio or react-native-video for audio. An app with none of
// them gets a link that opens where the device plays it.
import React, { type ComponentType, useContext, useEffect, useRef } from "react";
import { Image, Pressable, type StyleProp, StyleSheet, Text, View, type ViewStyle } from "react-native";

import Svg, { Path } from "react-native-svg";

import { A2UIEngineContext, A2UIReplyContext, useReplyState } from "@stream-io/stream-agents/react/a2ui";

import { A2UI_ICON_PATHS } from "./iconPaths";

import { primitives } from "../../internal/tokens";
import { useAgentStrings } from "../../strings";

type ExpoVideoPlayer = {
  addListener: (event: "playToEnd", listener: () => void) => { remove: () => void };
  currentTime: number;
  pause: () => void;
  play: () => void;
};
type ExpoVideo = {
  useVideoPlayer: (source: string) => ExpoVideoPlayer;
  VideoView: ComponentType<{
    contentFit?: "contain";
    nativeControls?: boolean;
    player: ExpoVideoPlayer;
    style?: StyleProp<ViewStyle>;
    testID?: string;
  }>;
};
type ExpoAudioPlayer = { pause: () => void; play: () => void; seekTo: (seconds: number) => Promise<void> };
type ExpoAudio = {
  setAudioModeAsync?: (mode: { playsInSilentMode: boolean }) => Promise<void>;
  useAudioPlayer: (source: string, options?: { updateInterval?: number }) => ExpoAudioPlayer;
  useAudioPlayerStatus: (player: ExpoAudioPlayer) => {
    currentTime: number;
    didJustFinish: boolean;
    duration: number;
    playing: boolean;
  };
};
type RNVideoRef = { seek: (seconds: number) => void };
type RNVideo = ComponentType<{
  audioOnly?: boolean;
  ignoreSilentSwitch?: "ignore" | "obey";
  onEnd?: () => void;
  onProgress?: (progress: { currentTime: number; seekableDuration: number }) => void;
  paused: boolean;
  ref?: React.Ref<RNVideoRef>;
  resizeMode?: "contain";
  source: { uri: string };
  style?: StyleProp<ViewStyle>;
  testID?: string;
}>;

let expoVideo: ExpoVideo | undefined;
let expoAudio: ExpoAudio | undefined;
let rnVideo: RNVideo | undefined;

try {
  expoVideo = require("expo-video");
} catch {
  // `expo-video` is not installed.
}
try {
  expoAudio = require("expo-audio");
} catch {
  // `expo-audio` is not installed.
}
try {
  rnVideo = require("react-native-video").default;
} catch {
  // `react-native-video` is not installed.
}

export type MediaPalette = {
  accent: string;
  onAccent: string;
  secondaryText: string;
  subtleSurface: string;
  text: string;
};

const PlayIcon = ({ color, playing }: { color: string; playing: boolean }) => (
  <Svg
    accessibilityElementsHidden
    height={24}
    importantForAccessibility="no-hide-descendants"
    viewBox="0 0 24 24"
    width={24}
  >
    <Path d={(playing ? A2UI_ICON_PATHS.pause : A2UI_ICON_PATHS.play)!} fill={color} />
  </Svg>
);

/** A link to media the device plays where it opens, for an app with no player. */
export const MediaLink = ({
  label,
  palette,
  url,
}: {
  label: string;
  palette: MediaPalette;
  url: string;
}) => {
  const engine = useContext(A2UIEngineContext);
  return (
    <Pressable
      accessibilityRole="link"
      onPress={() => engine?.host.open(url)}
      style={({ pressed }) => [
        styles.link,
        { backgroundColor: palette.subtleSurface, opacity: pressed ? 0.7 : 1 },
      ]}
    >
      <PlayIcon color={palette.accent} playing={false} />
      <Text numberOfLines={2} style={[styles.label, { color: palette.accent }]}>
        {label}
      </Text>
    </Pressable>
  );
};

type PlaybackProps = { onEnd: () => void; paused: boolean; url: string };

const playInSilentMode = () =>
  expoAudio?.setAudioModeAsync?.({ playsInSilentMode: true }).catch(() => undefined) ?? Promise.resolve();

const ExpoVideoPlayback = ({ onEnd, paused, url }: PlaybackProps) => {
  const player = expoVideo!.useVideoPlayer(url);
  const ended = useRef(onEnd);
  ended.current = onEnd;
  useEffect(() => {
    void playInSilentMode();
  }, []);
  useEffect(() => {
    if (paused) player.pause();
    else player.play();
  }, [paused, player]);
  useEffect(() => {
    const subscription = player.addListener("playToEnd", () => {
      player.currentTime = 0;
      ended.current();
    });
    return () => subscription.remove();
  }, [player]);
  const { VideoView: ExpoVideoView } = expoVideo!;
  return (
    <ExpoVideoView contentFit="contain" nativeControls={false} player={player} style={styles.fill} testID="a2ui-video" />
  );
};

const RNVideoPlayback = ({ onEnd, paused, url }: PlaybackProps) => {
  const ref = useRef<RNVideoRef>(null);
  const NativeVideo = rnVideo!;
  return (
    <NativeVideo
      ignoreSilentSwitch="ignore"
      onEnd={() => {
        ref.current?.seek(0);
        onEnd();
      }}
      paused={paused}
      ref={ref}
      resizeMode="contain"
      source={{ uri: url }}
      style={styles.fill}
      testID="a2ui-video"
    />
  );
};

const VideoPlayback = expoVideo ? ExpoVideoPlayback : rnVideo ? RNVideoPlayback : undefined;

/** A2UI's Video: the video in place, its poster until it plays, playing and pausing on a tap. */
export const VideoView = ({
  palette,
  posterUrl,
  url,
}: {
  palette: MediaPalette;
  url: string;
  posterUrl?: string | undefined;
}) => {
  const strings = useAgentStrings();
  const messageId = useContext(A2UIReplyContext)?.messageId;
  const [paused, setPaused] = useReplyState(true);
  const [started, setStarted] = useReplyState(false);
  if (!VideoPlayback) return <MediaLink label={url} palette={palette} url={url} />;
  return (
    <View style={[styles.video, { backgroundColor: palette.subtleSurface }]}>
      {started ? (
        <VideoPlayback key={`${messageId}:${url}`} onEnd={() => setPaused(true)} paused={paused} url={url} />
      ) : posterUrl ? (
        <Image resizeMode="cover" source={{ uri: posterUrl }} style={styles.fill} />
      ) : null}
      <Pressable
        accessibilityLabel={paused ? strings.play : strings.pause}
        accessibilityRole="button"
        onPress={() => {
          setStarted(true);
          setPaused((was) => !was);
        }}
        style={styles.videoControl}
      >
        {paused ? (
          <View style={[styles.playBadge, { backgroundColor: palette.accent }]}>
            <PlayIcon color={palette.onAccent} playing={false} />
          </View>
        ) : null}
      </Pressable>
    </View>
  );
};

type AudioRowProps = {
  description: string | undefined;
  onToggle: () => void;
  palette: MediaPalette;
  playing: boolean;
  progress: number;
};

const AudioRow = ({ description, onToggle, palette, playing, progress }: AudioRowProps) => {
  const strings = useAgentStrings();
  return (
    <View style={[styles.audio, { backgroundColor: palette.subtleSurface }]}>
      <Pressable
        accessibilityLabel={playing ? strings.pause : strings.play}
        accessibilityRole="button"
        hitSlop={8}
        onPress={onToggle}
        style={[styles.audioButton, { backgroundColor: palette.accent }]}
      >
        <PlayIcon color={palette.onAccent} playing={playing} />
      </Pressable>
      <View style={styles.audioBody}>
        {description ? (
          <Text numberOfLines={2} style={[styles.label, { color: palette.text }]}>
            {description}
          </Text>
        ) : null}
        <View style={[styles.track, { backgroundColor: palette.secondaryText + "33" }]}>
          <View style={[styles.trackFill, { backgroundColor: palette.accent, width: `${progress * 100}%` }]} />
        </View>
      </View>
    </View>
  );
};

type AudioPlaybackProps = { description: string | undefined; palette: MediaPalette; url: string };

const ExpoAudioPlayback = ({ description, palette, url }: AudioPlaybackProps) => {
  const player = expoAudio!.useAudioPlayer(url, { updateInterval: 250 });
  const status = expoAudio!.useAudioPlayerStatus(player);
  useEffect(() => {
    let current = true;
    void playInSilentMode().then(() => {
      if (current) player.play();
    });
    return () => {
      current = false;
    };
  }, [player]);
  useEffect(() => {
    if (!status.didJustFinish) return;
    player.pause();
    void player.seekTo(0);
  }, [player, status.didJustFinish]);
  const progress = status.duration > 0 ? Math.min(status.currentTime / status.duration, 1) : 0;
  return (
    <AudioRow
      description={description}
      onToggle={() => (status.playing ? player.pause() : player.play())}
      palette={palette}
      playing={status.playing}
      progress={status.didJustFinish ? 0 : progress}
    />
  );
};

const RNAudioPlayback = ({ description, palette, url }: AudioPlaybackProps) => {
  const [paused, setPaused] = useReplyState(false);
  const [progress, setProgress] = useReplyState(0);
  const ref = useRef<RNVideoRef>(null);
  const NativeVideo = rnVideo!;
  return (
    <>
      <AudioRow
        description={description}
        onToggle={() => setPaused((was) => !was)}
        palette={palette}
        playing={!paused}
        progress={progress}
      />
      <NativeVideo
        audioOnly
        ignoreSilentSwitch="ignore"
        onEnd={() => {
          ref.current?.seek(0);
          setPaused(true);
          setProgress(0);
        }}
        onProgress={({ currentTime, seekableDuration }) => {
          if (seekableDuration > 0) setProgress(Math.min(currentTime / seekableDuration, 1));
        }}
        paused={paused}
        ref={ref}
        source={{ uri: url }}
        style={styles.hidden}
      />
    </>
  );
};

const AudioPlayback = expoAudio ? ExpoAudioPlayback : rnVideo ? RNAudioPlayback : undefined;

/** A2UI's AudioPlayer: what it plays, a button that plays and pauses it, and how far it is. */
export const AudioView = ({
  description,
  palette,
  url,
}: {
  palette: MediaPalette;
  url: string;
  description?: string | undefined;
}) => {
  const messageId = useContext(A2UIReplyContext)?.messageId;
  const [started, setStarted] = useReplyState(false);
  if (!AudioPlayback) return <MediaLink label={description || url} palette={palette} url={url} />;
  return started ? (
    <AudioPlayback description={description} key={`${messageId}:${url}`} palette={palette} url={url} />
  ) : (
    <AudioRow
      description={description}
      onToggle={() => setStarted(true)}
      palette={palette}
      playing={false}
      progress={0}
    />
  );
};

const styles = StyleSheet.create({
  audio: {
    alignItems: "center",
    borderRadius: primitives.radiusLg,
    flexDirection: "row",
    gap: primitives.spacingSm,
    padding: primitives.spacingSm,
  },
  audioBody: { flex: 1, gap: primitives.spacingXs },
  audioButton: {
    alignItems: "center",
    borderRadius: 20,
    height: 40,
    justifyContent: "center",
    width: 40,
  },
  fill: { bottom: 0, left: 0, position: "absolute", right: 0, top: 0 },
  hidden: { height: 0, width: 0 },
  label: { flexShrink: 1, fontSize: primitives.typographyFontSizeMd, fontWeight: "600" },
  link: {
    alignItems: "center",
    borderRadius: primitives.radiusMd,
    flexDirection: "row",
    gap: primitives.spacingXs,
    padding: primitives.spacingSm,
  },
  playBadge: {
    alignItems: "center",
    borderRadius: 24,
    height: 48,
    justifyContent: "center",
    width: 48,
  },
  track: { borderRadius: 2, height: 4, overflow: "hidden" },
  trackFill: { height: 4 },
  video: {
    alignSelf: "stretch",
    aspectRatio: 16 / 9,
    borderRadius: primitives.radiusLg,
    overflow: "hidden",
  },
  videoControl: {
    alignItems: "center",
    bottom: 0,
    justifyContent: "center",
    left: 0,
    position: "absolute",
    right: 0,
    top: 0,
  },
});
