import type { VoiceAgentState } from "@stream-io/stream-agents/react";
import type { ComponentPropsWithoutRef } from "react";

// The core's, named here too for the modules that draw it.
export type { VoiceAgentState };

/**
 * How `VoiceGlow` is drawn. Either way it moves the same; only the look and the cost differ.
 *
 * - `auto`: a WebGL shader computing every pixel, the richest look: noise-marbled color masses
 *   and ripples from a tap or a hovering pointer. It falls back to `css` where the browser
 *   cannot create a WebGL context or later loses it.
 * - `css`: the shader's composition in CSS, animated by the browser's compositor. It keeps
 *   moving while the page is busy and needs no canvas or WebGL, at the cost of the shader's fine
 *   marbling; a tap sends out a ring instead of a ripple, and a hovering pointer does nothing.
 */
export type VoiceGlowRendering = "auto" | "css";

export type VoiceVisualizationProps = Omit<
  ComponentPropsWithoutRef<"div">,
  "children"
> & {
  /** What the agent is doing, which sets how the visualization moves. */
  state: VoiceAgentState;
  /**
   * The level of whoever is talking, from 0 to 1, read once a frame. Feed it at 15 Hz or more
   * for the visualization to move with the words; returning `null` animates speech on its own.
   * See `useAudioLevel` to read it from a `MediaStream`.
   */
  audioLevel?: (() => number | null | undefined) | undefined;
  /**
   * One to five CSS colors. Past five are ignored. When omitted or empty, the theme's accent
   * color (`--str-agents__accent-primary`) is used.
   */
  colors?: string[] | undefined;
  /** From 0 to 2: how far and how fast it moves. Colors never change with it. Defaults to 1. */
  expressivity?: number | undefined;
};

/** A color as hue (a fraction of a turn), saturation and value, each from 0 to 1. */
export type Hsv = { hue: number; saturation: number; value: number };
