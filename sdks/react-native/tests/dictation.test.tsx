import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react-native";
import type { SpeechToTextError } from "@stream-io/stream-agents/react";
import { DeviceEventEmitter } from "react-native";

import { SpeechToTextButton } from "../src/composer/SpeechToTextButton";
import { dictationStore, dictationStoreApi } from "../src/dictation/store";
import { useDictation } from "../src/dictation/useDictation";
import { useDictationAudioLevel } from "../src/dictation/useDictationAudioLevel";
import { isDictationAvailable, nativeDictation } from "../src/native/dictation";
import type { DictationStartOptions } from "../src/native-specs/NativeStreamAgentsDictation";

const emit = (event: "State" | "Result" | "Error" | "Level", payload: object) =>
  DeviceEventEmitter.emit(`StreamAgentsDictationOn${event}`, payload);

type Recognizer = {
  /** The words the person says, in each language they could be listened for. */
  words?: Record<string, string[]>;
  /** Whether the recognizer sends what it heard so far while it listens, as most do. */
  interim?: boolean;
  /** The error the recognizer fails with once it listens. */
  fails?: { code: string; message: string };
};

// The platform's speech recognizer, as far as the native module tells JS about it: what it hears,
// in the language it was started with, and when it starts, stops and fails.
const recognizer = ({ fails, interim = true, words = { default: ["hello", "there", "world"] } }: Recognizer = {}) => {
  let recording = false;
  let heard: string[] = [];
  return {
    addListener: () => undefined,
    removeListeners: () => undefined,
    isRecording: () => recording,
    start: (options?: DictationStartOptions) => {
      recording = true;
      heard = words[options?.language ?? "default"] ?? words.default ?? [];
      emit("State", { state: "starting" });
      emit("State", { state: "listening" });
      if (fails) {
        recording = false;
        emit("Error", fails);
        return;
      }
      if (interim && options?.interimResults) {
        for (let count = 1; count < heard.length; count++) {
          emit("Result", { isFinal: false, text: heard.slice(0, count).join(" ") });
        }
      }
    },
    stop: () => {
      emit("State", { state: "stopping" });
      recording = false;
      emit("Result", { isFinal: true, text: heard.join(" ") });
      emit("State", { state: "idle" });
    },
    cancel: () => {
      recording = false;
      emit("State", { state: "idle" });
    },
  };
};

// The package reads the native module through this getter, so each test decides whether the module
// is compiled in.
let mockNativeModule: ReturnType<typeof recognizer> | null = null;
jest.mock("../src/native-specs/NativeStreamAgentsDictation", () => ({
  __esModule: true,
  get default() {
    return mockNativeModule;
  },
}));

/** A composer's dictation button that writes down what it is told, in order. */
const renderButton = (props: { lang?: string; disabled?: boolean } = {}) => {
  const told: string[] = [];
  const errors: SpeechToTextError[] = [];
  const view = render(
    <SpeechToTextButton
      {...props}
      onError={(error) => errors.push(error)}
      onStart={() => told.push("start")}
      onTranscript={(text) => told.push(text)}
    />,
  );
  return { errors, told, view };
};

const press = (label: string) =>
  act(async () => {
    fireEvent.press(screen.getByLabelText(label));
  });

afterEach(() => {
  mockNativeModule = null;
  act(() => dictationStoreApi.reset());
});

describe("without the native dictation module", () => {
  it("shows no dictation button, and starting dictation elsewhere leaves it idle", async () => {
    // Without the module, an event emitter can't be made on iOS: a hook that made one would throw.
    expect(isDictationAvailable()).toBe(false);
    const warn = console.warn;
    console.warn = () => undefined; // The development warning that the button is hidden.
    try {
      renderButton();
    } finally {
      console.warn = warn;
    }
    expect(screen.queryByLabelText("Start dictation")).toBeNull();

    const { result } = renderHook(() => useDictation(undefined, { source: "voice-mode" }));
    await act(() => result.current.start());
    expect(nativeDictation.isRecording()).toBe(false);
    expect(dictationStore.getLatestValue()).toMatchObject({ isRecording: false, state: "idle" });
  });
});

describe("SpeechToTextButton", () => {
  it("listens when pressed, passes on all heard so far, and stops when pressed again", async () => {
    mockNativeModule = recognizer();
    const { told } = renderButton();

    await press("Start dictation");
    await waitFor(() => expect(screen.getByLabelText("Stop dictation")).toBeTruthy());
    expect(told).toEqual(["start", "hello", "hello there"]);

    await press("Stop dictation");
    expect(told).toEqual(["start", "hello", "hello there", "hello there world"]);
    expect(screen.getByLabelText("Start dictation")).toBeTruthy();
    expect(dictationStore.getLatestValue()).toMatchObject({
      isRecording: false,
      state: "idle",
      transcript: "hello there world",
    });
  });

  it("passes on a final result that comes only after the recognizer stopped listening", async () => {
    // Some recognizers, such as the Android emulator's, send no interim results.
    mockNativeModule = recognizer({ interim: false, words: { default: ["test", "test"] } });
    const { told } = renderButton();

    await press("Start dictation");
    await waitFor(() => expect(screen.getByLabelText("Stop dictation")).toBeTruthy());
    await press("Stop dictation");

    expect(told).toEqual(["start", "test test"]);
  });

  it("listens in the language it is given", async () => {
    mockNativeModule = recognizer({ words: { default: ["hello", "world"], "es-ES": ["hola", "mundo"] } });
    const { told } = renderButton({ lang: "es-ES" });

    await press("Start dictation");
    await waitFor(() => expect(screen.getByLabelText("Stop dictation")).toBeTruthy());
    await press("Stop dictation");

    expect(told).toEqual(["start", "hola", "hola mundo"]);
  });

  it("says why dictation failed, and stops listening", async () => {
    mockNativeModule = recognizer({ fails: { code: "NO_PERMISSION", message: "Speech recognition denied" } });
    const { errors, told } = renderButton();

    await press("Start dictation");

    await waitFor(() => expect(errors).toEqual(["NO_PERMISSION"]));
    expect(told).toEqual(["start"]);
    expect(screen.getByLabelText("Start dictation")).toBeTruthy();
    expect(dictationStore.getLatestValue()).toMatchObject({ isRecording: false, state: "idle" });
  });

  it("does nothing while disabled", async () => {
    mockNativeModule = recognizer();
    const { told } = renderButton({ disabled: true });

    await press("Start dictation");

    expect(told).toEqual([]);
    expect(dictationStore.getLatestValue().isRecording).toBe(false);
  });

  it("leaves out dictation started elsewhere, such as a voice mode's", async () => {
    mockNativeModule = recognizer({ words: { default: ["spoken", "question"] } });
    const { told, view } = renderButton();
    const { result } = renderHook(() => useDictation(undefined, { source: "voice-mode" }));

    await act(() => result.current.start());
    expect(view.getByLabelText("Start dictation")).toBeTruthy();
    act(() => result.current.stop());

    expect(dictationStore.getLatestValue()).toMatchObject({ source: "voice-mode", transcript: "spoken question" });
    expect(told).toEqual([]);
  });

  it("does not pass on what an earlier dictation heard when it mounts", () => {
    mockNativeModule = recognizer();
    act(() => dictationStore.partialNext({ source: "speech-to-text-earlier", transcript: "an earlier dictation" }));

    const { told } = renderButton();

    expect(told).toEqual([]);
  });

  it("stops its own dictation when it unmounts, and leaves another's running", async () => {
    mockNativeModule = recognizer();
    const own = renderButton();
    await press("Start dictation");
    await waitFor(() => expect(dictationStore.getLatestValue().isRecording).toBe(true));
    own.view.unmount();
    expect(dictationStore.getLatestValue()).toMatchObject({ isRecording: false, state: "idle" });

    const { result } = renderHook(() => useDictation(undefined, { source: "voice-mode" }));
    await act(() => result.current.start());
    const other = renderButton();
    other.view.unmount();
    expect(dictationStore.getLatestValue()).toMatchObject({ isRecording: true, source: "voice-mode" });
  });
});

describe("useDictationAudioLevel", () => {
  it("is the microphone's level while dictation listens, and nothing once it stops or fails", () => {
    mockNativeModule = recognizer();
    const { result, unmount } = renderHook(() => useDictationAudioLevel());
    expect(result.current.value).toBeNull();

    act(() => {
      emit("State", { state: "listening" });
      emit("Level", { level: 0.4 });
    });
    expect(result.current.value).toBe(0.4);

    act(() => emit("State", { state: "idle" }));
    expect(result.current.value).toBeNull();

    act(() => {
      emit("State", { state: "listening" });
      emit("Level", { level: 0.7 });
      emit("Error", { code: "X", message: "boom" });
    });
    expect(result.current.value).toBeNull();

    const level = result.current;
    unmount();
    act(() => emit("Level", { level: 0.9 }));
    expect(level.value).toBeNull();
  });
});
