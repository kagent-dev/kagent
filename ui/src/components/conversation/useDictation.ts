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

/**
 * The draft after dictation hears `spoken`, where `previous` is what it heard last
 * time and is still at the end of the draft.
 *
 * Swapping only that tail keeps whatever was typed while listening.
 */
export function withSpoken(draft: string, previous: string, spoken: string, gap: string): string {
  // ponytail: an edit inside the spoken tail detaches it, so the next result is appended after it.
  const base = draft.endsWith(previous) ? draft.slice(0, draft.length - previous.length) : draft;
  return base && spoken && !/\s$/.test(base) ? `${base}${gap}${spoken}` : `${base}${spoken}`;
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
        Array.from(event.results, (result) => result[0]?.transcript.trim() ?? "")
          .filter(Boolean)
          .join(gap)
          .replace(/\s+/g, " "),
        gap,
      );
    recognition.onerror = (event) => setError(dictationError(event.error));
    recognition.onend = () => {
      if (active.current === recognition) active.current = null;
      setListening(false);
    };
    active.current = recognition;
    setError(undefined);
    recognition.start();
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
      if (!active.current) return;
      active.current.onresult = active.current.onerror = null;
      active.current.abort();
    },
  };
}
