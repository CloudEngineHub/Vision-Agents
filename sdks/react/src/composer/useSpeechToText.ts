import { useEffect, useRef, useState } from "react";
import { type SpeechToTextError, useStableCallback } from "@stream-io/stream-agents/react";


// The Web Speech API, which TypeScript's DOM types leave out. Kept here rather than added to the
// global `Window`, which would reach every app's types through this package's declarations.
interface SpeechRecognition extends EventTarget {
  lang: string;
  continuous: boolean;
  interimResults: boolean;
  maxAlternatives: number;
  start(): void;
  stop(): void;
  abort(): void;
  onerror: ((event: { readonly error: string }) => unknown) | null;
  onresult: ((event: { readonly results: ArrayLike<SpeechRecognitionResult> }) => unknown) | null;
  onstart: (() => unknown) | null;
  onend: (() => unknown) | null;
}

interface SpeechRecognitionResult {
  readonly isFinal: boolean;
  readonly [index: number]: { readonly transcript: string } | undefined;
}

type SpeechRecognitionConstructor = new () => SpeechRecognition;

const speechRecognition = (): SpeechRecognitionConstructor | undefined => {
  if (typeof window === "undefined") {
    return undefined;
  }
  const speech = window as Window & {
    SpeechRecognition?: SpeechRecognitionConstructor;
    webkitSpeechRecognition?: SpeechRecognitionConstructor;
  };
  return speech.SpeechRecognition ?? speech.webkitSpeechRecognition;
};


export type UseSpeechToTextOptions = {
  /** The language listened for, such as `es-ES`. The page's, else `en-US`, by default. */
  readonly lang?: string | undefined;
  /** Called with all that was heard so far, on every result. */
  readonly onTranscript?: ((text: string) => void) | undefined;
  /** Called when dictation fails or can't start, with the browser's error code. */
  readonly onError?: ((error: SpeechToTextError) => void) | undefined;
};

/** Dictation with the browser's `SpeechRecognition`, where it has one. */
export const useSpeechToText = ({ lang, onError, onTranscript }: UseSpeechToTextOptions = {}) => {
  const [isListening, setIsListening] = useState(false);
  const emitTranscript = useStableCallback((text: string) => onTranscript?.(text));
  const emitError = useStableCallback((error: string) => onError?.(error));
  const recognitionRef = useRef<SpeechRecognition | null>(null);
  const isSupported = !!speechRecognition();
  const language = lang ?? (typeof document === "undefined" ? undefined : document.documentElement.lang) ?? "en-US";

  useEffect(() => {
    const Recognition = speechRecognition();
    if (!Recognition) {
      return;
    }
    const recognition = new Recognition();
    recognitionRef.current = recognition;
    recognition.lang = language || "en-US";
    recognition.interimResults = true;
    recognition.maxAlternatives = 1;
    recognition.continuous = false;
    recognition.onresult = (event) => {
      let text = "";
      for (const result of Array.from(event.results)) {
        const transcript = result[0]?.transcript ?? "";
        text = result.isFinal ? transcript : text + transcript;
      }
      emitTranscript(text);
    };
    recognition.onerror = (event) => emitError(event.error);
    recognition.onend = () => setIsListening(false);
    recognition.onstart = () => setIsListening(true);
    return () => {
      recognition.onresult = null;
      recognition.onerror = null;
      recognition.onend = null;
      recognition.onstart = null;
      recognition.abort();
      recognitionRef.current = null;
      // Its `onend` is gone, so the abort can't say it stopped listening.
      setIsListening(false);
    };
  }, [emitError, emitTranscript, language]);

  const start = useStableCallback(() => {
    if (!recognitionRef.current || isListening) {
      return;
    }
    try {
      recognitionRef.current.start();
    } catch {
      emitError("start-failed");
    }
  });
  const stop = useStableCallback(() => {
    if (recognitionRef.current && isListening) {
      recognitionRef.current.stop();
    }
  });
  return { isListening, isSupported, start, stop } as const;
};
