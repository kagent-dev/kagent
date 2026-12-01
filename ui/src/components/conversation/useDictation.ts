import { useEffect, useRef, useState } from "react";

// The DOM lib types the speech events but not the recognizer itself.
type Recognition = {
  continuous: boolean;
  interimResults: boolean;
  lang: string;
  onresult: ((event: SpeechRecognitionEvent) => void) | null;
  onerror: ((event: SpeechRecognitionErrorEvent) => void) | null;
  onend: (() => void) | null;
  start(): void;
  stop(): void;
  abort(): void;
};

function recognizer(): (new () => Recognition) | undefined {
  const w = window as { SpeechRecognition?: new () => Recognition; webkitSpeechRecognition?: new () => Recognition };
  return w.SpeechRecognition ?? w.webkitSpeechRecognition;
}

/** Languages written without spaces between words, where a joining space is a typo. */
const UNSPACED = /^(zh|ja|th|lo|km|my)\b/i;

/** What goes between two runs of text in `lang`. */
export function wordGap(lang: string): string {
  return UNSPACED.test(lang) ? "" : " ";
}

/** The draft once dictation has heard `spoken` after what was `typed` when it began. */
export function withSpoken(typed: string, spoken: string, gap: string): string {
  return typed && spoken && !/\s$/.test(typed) ? `${typed}${gap}${spoken}` : `${typed}${spoken}`;
}

/**
 * One transcript from a session's results.
 *
 * Android Chrome and iOS Safari often repeat everything said so far in each new
 * result, so a result that starts with the whole words of the one before replaces
 * it instead of following it. Whole words, because desktop Chrome splits at pauses
 * and "the" followed by "there it is" is two results, not one repeated.
 */
export function joinResults(transcripts: readonly string[], gap: string): string {
  // ponytail: a word genuinely said twice across two results ("no", "no") collapses to one.
  return transcripts
    .map((t) => t.trim())
    .filter(Boolean)
    .reduce<string[]>((parts, t) => {
      const last = parts.at(-1)?.toLowerCase();
      const next = t.toLowerCase();
      if (last && (next === last || next.startsWith(last + gap))) parts[parts.length - 1] = t;
      else parts.push(t);
      return parts;
    }, [])
    .join(gap)
    .replace(/\s+/g, " ");
}

/** The words of a reason dictation stopped, or nothing when it was ours to stop. */
export function dictationError(code: string): string | undefined {
  if (code === "aborted") return undefined;
  if (code === "not-allowed" || code === "service-not-allowed") return "Microphone access was denied.";
  if (code === "no-speech") return "No speech was heard.";
  if (code === "audio-capture") return "No microphone was found.";
  return `Dictation stopped: ${code}.`;
}

/**
 * Dictation through the browser's Web Speech API.
 *
 * `start` takes the callback rather than the hook, so each session reports into
 * whatever started it. Turning `enabled` off stops a session in progress, so a box
 * that becomes unavailable never leaves the microphone on behind a disabled button.
 */
export function useDictation(enabled = true) {
  const [listening, setListening] = useState(false);
  const [error, setError] = useState<string>();
  const active = useRef<Recognition | null>(null);

  useEffect(() => () => active.current?.abort(), []);
  useEffect(() => {
    if (!enabled) active.current?.stop();
  }, [enabled]);

  function start(onSpeech: (spoken: string, gap: string) => void) {
    const Ctor = recognizer();
    if (!Ctor) return;
    const previous = active.current;
    if (previous) {
      // Superseded: nothing it still delivers belongs to the new session.
      previous.onresult = previous.onerror = previous.onend = null;
      previous.abort();
    }
    const recognition = new Ctor();
    recognition.continuous = true;
    recognition.interimResults = true;
    recognition.lang = navigator.language;
    const gap = wordGap(recognition.lang);
    // Every result of the session, final and interim, so a guess is replaced
    // rather than appended once it is settled.
    recognition.onresult = (event) =>
      onSpeech(
        joinResults(
          Array.from(event.results, (result) => result[0]?.transcript ?? ""),
          gap,
        ),
        gap,
      );
    recognition.onerror = (event) => setError(dictationError(event.error));
    recognition.onend = () => {
      if (active.current === recognition) active.current = null;
      setListening(false);
    };
    active.current = recognition;
    setError(undefined);
    try {
      recognition.start();
    } catch {
      active.current = null;
      setError("Dictation could not start.");
      return;
    }
    setListening(true);
  }

  return {
    supported: typeof window !== "undefined" && !!recognizer(),
    listening,
    error,
    start,
    /** Stop listening, keeping what the browser still has to finalize. */
    stop: () => active.current?.stop(),
    /** Stop listening and drop anything not yet delivered: the draft was sent. */
    abort: () => {
      setError(undefined);
      // Idle at once, so the mic starts a new session on the next click rather than
      // stopping one that is already going.
      setListening(false);
      if (!active.current) return;
      active.current.onresult = active.current.onerror = null;
      active.current.abort();
    },
  };
}
