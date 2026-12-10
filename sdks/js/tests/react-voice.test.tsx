import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { StrictMode } from "react";

import type { AIToolCall } from "../src/agent-session-state.js";
import {
  coreAgentStrings,
  DEFAULT_LISTENING_COLORS,
  FALLBACK_COLOR,
  MAXIMUM_COLORS,
  phaseLabel,
  shownOf,
  troubleOf,
  troubleText,
  useAutoStartOnce,
  useVoiceViewFactory,
  visualizationState,
  voiceIndicatorColors,
  voiceStateLabel,
  voiceToolApprovalOf,
} from "../src/react.js";
import type { VoicePhase } from "../src/voice-presence.js";
import { hooked } from "./hooked.js";
import { mounted } from "./mounted.js";

/** The voice words in another language, to tell they come from the strings and not the code. */
const strings = {
  ...coreAgentStrings,
  voiceConnecting: "Verbinden",
  voiceReady: "Bereit",
  voiceListening: "Zuhören",
  voiceThinking: "Denken",
  voiceSpeaking: "Sprechen",
  voiceWorkingOn: (skills: readonly string[]) => `Arbeitet an ${skills.join(" und ")}`,
  agentFailed: "Etwas ist schiefgegangen.",
};

describe("the phase in words", () => {
  it("says what skills are working on, in words, and moves the visual as thinking", () => {
    const working = { kind: "working", skills: ["trip_planning", "recall"] } as const;

    assert.equal(phaseLabel(working, coreAgentStrings), "Working on trip planning and recall");
    assert.equal(phaseLabel(working, strings), "Arbeitet an trip planning und recall");
    assert.equal(phaseLabel({ kind: "ready" }, coreAgentStrings), "Ready");
    assert.equal(visualizationState(working), "thinking");
    assert.equal(visualizationState({ kind: "ready" }), "idle");
  });

  it("names no phase while there is no call, and connects while one is joined", () => {
    assert.equal(phaseLabel({ kind: "idle" }, coreAgentStrings), "");
    assert.equal(phaseLabel({ kind: "failed" }, coreAgentStrings), "");
    assert.equal(phaseLabel({ kind: "connecting" }, coreAgentStrings), "Connecting");
    assert.equal(visualizationState({ kind: "connecting" }), "connecting");
    assert.equal(visualizationState({ kind: "failed" }), "idle");
  });

  it("reads every phase's words from the strings it is given", () => {
    const phases: VoicePhase[] = [
      { kind: "connecting" },
      { kind: "ready" },
      { kind: "listening" },
      { kind: "thinking" },
      { kind: "speaking" },
    ];
    assert.deepEqual(
      phases.map((phase) => phaseLabel(phase, strings)),
      ["Verbinden", "Bereit", "Zuhören", "Denken", "Sprechen"],
    );
    assert.deepEqual(
      phases.map((phase) => visualizationState(phase)),
      ["connecting", "idle", "listening", "thinking", "speaking"],
    );
  });

  it("names each state of a visualization, idle as ready", () => {
    assert.equal(voiceStateLabel("idle", coreAgentStrings), "Ready");
    assert.equal(voiceStateLabel("thinking", coreAgentStrings), "Thinking");
    assert.deepEqual(
      (["idle", "connecting", "listening", "thinking", "speaking"] as const).map((state) => voiceStateLabel(state, strings)),
      ["Bereit", "Verbinden", "Zuhören", "Denken", "Sprechen"],
    );
  });
});

describe("the trouble in words", () => {
  it("names the part of the agent that failed, in words the person needs", () => {
    assert.match(troubleText("stt", coreAgentStrings), /can't hear you/);
    assert.match(troubleText("tts", coreAgentStrings), /can't speak/);
    assert.equal(troubleText("sts", coreAgentStrings), troubleText("llm", coreAgentStrings));
    assert.equal(troubleText("", coreAgentStrings), "Something went wrong on the agent's side.");
    assert.equal(troubleText("vision", strings), "Etwas ist schiefgegangen.");
  });

  it("says a call's own error as it is, and an agent's failure by its part", () => {
    assert.equal(troubleOf(undefined, coreAgentStrings), undefined);
    assert.equal(troubleOf({ kind: "call", failure: { message: "Couldn't join the call." } }, coreAgentStrings), "Couldn't join the call.");
    assert.equal(
      troubleOf({ kind: "agent", failure: { context: "tts" } }, coreAgentStrings),
      troubleText("tts", coreAgentStrings),
    );
  });
});

describe("the indicator's colors", () => {
  it("takes the listening colors while the person talks, and the agent's otherwise", () => {
    const own = ["#000000"];
    assert.equal(voiceIndicatorColors("listening", own, undefined), DEFAULT_LISTENING_COLORS);
    assert.deepEqual(voiceIndicatorColors("listening", own, ["#ffffff"]), ["#ffffff"]);
    assert.equal(voiceIndicatorColors("speaking", own, ["#ffffff"]), own);
    assert.equal(voiceIndicatorColors("idle", undefined, undefined), undefined);
  });

  it("keeps the defaults both views draw with", () => {
    assert.deepEqual(DEFAULT_LISTENING_COLORS, ["#ff5c3d", "#ff8a47", "#f5425c"]);
    assert.ok(Object.isFrozen(DEFAULT_LISTENING_COLORS));
    assert.equal(MAXIMUM_COLORS, 5);
    assert.equal(FALLBACK_COLOR, "#005fff");
  });
});

describe("a tool's question over a call", () => {
  it("reads as the chat's approval card, unanswered", () => {
    const request = {
      id: "call-1",
      name: "share_location",
      arguments: "{}",
      approval: { title: "Share your location?" },
      reason: "",
    };
    assert.deepEqual(voiceToolApprovalOf({ request, isSending: true, failed: false }), {
      id: "call-1",
      title: "Share your location?",
      message: "",
      reason: undefined,
      allowTitle: undefined,
      declineTitle: undefined,
      decision: undefined,
      isSending: true,
      failed: false,
    });

    const asked = {
      ...request,
      approval: { title: "Book it?", message: "It costs $20.", allowTitle: "Book", declineTitle: "Not now" },
      reason: "You asked for a table at eight.",
    };
    assert.deepEqual(voiceToolApprovalOf({ request: asked, isSending: false, failed: true }), {
      id: "call-1",
      title: "Book it?",
      message: "It costs $20.",
      reason: "You asked for a table at eight.",
      allowTitle: "Book",
      declineTitle: "Not now",
      decision: undefined,
      isSending: false,
      failed: true,
    });
  });
});

describe("what a VoiceView shows", () => {
  const value = {
    phase: { kind: "listening" } as VoicePhase,
    canStart: true,
    caption: { text: "Hello", isPerson: true, isVisible: true },
    error: undefined,
    isActive: true,
    isCallJoined: true,
    isMuted: false,
    pendingApproval: undefined,
    toolCalls: [] as AIToolCall[],
    isCameraEnabled: true,
  };

  it("selects what the view draws, and leaves the rest of the state", () => {
    const call = { id: "call" };
    const shown = shownOf({ ...value, call });
    assert.deepEqual(Object.keys(shown).sort(), [
      "call",
      "canStart",
      "caption",
      "error",
      "isActive",
      "isCallJoined",
      "isMuted",
      "pendingApproval",
      "phase",
      "toolCalls",
    ]);
    assert.equal(shown.call, call);
    assert.equal(shown.caption, value.caption);
    assert.equal(shown.phase, value.phase);
    assert.equal(shown.toolCalls, value.toolCalls);
    assert.equal("isCameraEnabled" in shown, false);
  });

  it("selects no call from a state that has none", () => {
    assert.equal(shownOf(value).call, undefined);
  });
});

describe("useAutoStartOnce", () => {
  /** A voice that counts its starts. */
  const counting = () => {
    const voice = { starts: 0, start: () => void voice.starts++ };
    return voice;
  };

  it("starts the call once as the view shows, however often it renders", async () => {
    const voice = counting();
    const view = hooked(({ autoStart }: { autoStart: boolean }) => useAutoStartOnce(voice, autoStart), { autoStart: true });
    assert.equal(voice.starts, 1);
    view.rerender({ autoStart: true });
    view.rerender({ autoStart: false });
    view.rerender({ autoStart: true });
    assert.equal(voice.starts, 1);
    await view.unmount();
  });

  it("starts nothing without autoStart, and starts as it first turns on", async () => {
    const voice = counting();
    const view = hooked(({ autoStart }: { autoStart: boolean }) => useAutoStartOnce(voice, autoStart), { autoStart: false });
    view.rerender({ autoStart: false });
    assert.equal(voice.starts, 0);
    view.rerender({ autoStart: true });
    assert.equal(voice.starts, 1);
    await view.unmount();
  });

  it("starts once under StrictMode, which runs each effect twice", async () => {
    const voice = counting();
    function Probe() {
      useAutoStartOnce(voice, true);
      return null;
    }
    const view = mounted(
      <StrictMode>
        <Probe />
      </StrictMode>,
    );
    assert.equal(voice.starts, 1);
    await view.unmount();
  });

  it("starts a view's own start that answers a promise, such as one asking for the microphone", async () => {
    let starts = 0;
    const start = async () => {
      starts++;
    };
    const view = hooked(() => useAutoStartOnce({ start }, true), {});
    assert.equal(starts, 1);
    await view.unmount();
  });
});

describe("useVoiceViewFactory", () => {
  const defaults = Object.freeze({ TopBar: () => null, Captions: () => null });

  it("keeps the defaults when no slot changes", async () => {
    const view = hooked(() => useVoiceViewFactory(defaults, undefined), {});
    assert.equal(view.current, defaults);
    await view.unmount();
  });

  it("changes only the slots given, and keeps one factory while they stay the same", async () => {
    const Captions = () => null;
    const overrides = { Captions };
    const view = hooked(({ viewFactory }: { viewFactory: Partial<typeof defaults> }) => useVoiceViewFactory(defaults, viewFactory), {
      viewFactory: overrides,
    });
    const first = view.current;
    assert.equal(first.Captions, Captions);
    assert.equal(first.TopBar, defaults.TopBar);
    view.rerender({ viewFactory: overrides });
    assert.equal(view.current, first);
    await view.unmount();
  });
});
