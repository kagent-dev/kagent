import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LinkFile } from "@/api/conversation/attachments";
import { themeFor } from "@/theme/theme";
import { ConversationComposer } from "./ConversationComposer";
import { setBinding } from "./shortcuts";
import { joinResults, withSpoken, wordGap } from "./useDictation";

const TEXT = "read https://files.example/a.pdf and https://example.com/docs";

/** What the composer hands to `send` when the reader types TEXT and presses Enter. */
async function sent(canAttach: boolean | undefined) {
  const send = vi.fn<(text: string, files: File[]) => Promise<void>>(async () => {});
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <ConversationComposer send={send} canAttach={canAttach} />
    </ThemeProvider>,
  );
  const input = screen.getByTestId("conversation-input");
  fireEvent.change(input, { target: { value: TEXT } });
  fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
  await waitFor(() => expect(send).toHaveBeenCalledOnce());
  return send.mock.calls[0];
}

describe("ConversationComposer and links in the text", () => {
  it("sends a link to a known file type as a LinkFile, and leaves a page link as text", async () => {
    const [text, files] = await sent(true);
    expect(text).toBe(TEXT);
    expect(files).toHaveLength(1);
    expect(files[0]).toBeInstanceOf(LinkFile);
    expect((files[0] as LinkFile).url).toBe("https://files.example/a.pdf");
  });

  it.each([false, undefined])("sends no link when the agent takes no files (canAttach %s)", async (canAttach) => {
    const [, files] = await sent(canAttach);
    expect(files).toEqual([]);
  });
});

/**
 * Stands in for the browser's recognizer; the test plays the browser's part.
 * Like a browser, stopping does not end the session at once: `end()` does.
 */
class FakeRecognition {
  static last: FakeRecognition;
  continuous = false;
  interimResults = false;
  lang = "";
  onresult: ((event: unknown) => void) | null = null;
  onerror: ((event: { error: string }) => void) | null = null;
  onend: (() => void) | null = null;
  start = vi.fn();
  stop = vi.fn();
  abort = vi.fn();
  constructor() {
    FakeRecognition.last = this;
  }
  hear(...transcripts: string[]) {
    act(() => this.onresult?.({ results: transcripts.map((transcript) => [{ transcript }]) }));
  }
  fail(error: string) {
    act(() => this.onerror?.({ error }));
  }
  end() {
    act(() => this.onend?.());
  }
}

function renderComposer({ send = vi.fn(async () => {}), disabled = false } = {}) {
  const ui = (isDisabled: boolean) => (
    <ThemeProvider theme={themeFor("dark")}>
      <ConversationComposer send={send} disabled={isDisabled} />
    </ThemeProvider>
  );
  const { rerender } = render(ui(disabled));
  return {
    send,
    input: screen.getByTestId("conversation-input") as HTMLTextAreaElement,
    setDisabled: (isDisabled: boolean) => rerender(ui(isDisabled)),
  };
}

const mic = () => screen.getByTestId("conversation-dictate");

describe("ConversationComposer dictation", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("offers no microphone when the browser cannot recognize speech", () => {
    renderComposer();
    expect(screen.queryByTestId("conversation-dictate")).toBeNull();
  });

  it("appends what is heard to the typed draft, and keeps words finalized after stop", () => {
    vi.stubGlobal("webkitSpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.change(input, { target: { value: "Hello " } });
    fireEvent.click(mic());
    expect(mic().getAttribute("aria-pressed")).toBe("true");

    FakeRecognition.last.hear("wor");
    expect(input.value).toBe("Hello wor");
    FakeRecognition.last.hear("world", " how are");

    fireEvent.click(mic());
    expect(FakeRecognition.last.stop).toHaveBeenCalled();
    FakeRecognition.last.hear("world", " how are you");
    FakeRecognition.last.end();
    expect(input.value).toBe("Hello world how are you");
    expect(mic().getAttribute("aria-pressed")).toBe("false");
  });

  it("keeps the box read-only while listening, and editable once dictation ends", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.change(input, { target: { value: "Hello" } });
    fireEvent.click(mic());
    expect(input.readOnly).toBe(true);

    fireEvent.click(mic());
    expect(input.readOnly).toBe(true);
    FakeRecognition.last.hear("world");
    FakeRecognition.last.end();
    expect(input.value).toBe("Hello world");
    expect(input.readOnly).toBe(false);
  });

  it("stops on the first typed key and keeps it after the dictated text", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    fireEvent.keyDown(input, { key: "x" });
    expect(FakeRecognition.last.abort).toHaveBeenCalled();
    expect(mic().getAttribute("aria-pressed")).toBe("false");
    FakeRecognition.last.hear("hello there");
    expect(input.value).toBe("hello x");
    expect(input.readOnly).toBe(false);
  });

  it("adds punctuation straight after the dictated text", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    fireEvent.keyDown(input, { key: "." });
    expect(input.value).toBe("hello.");
  });

  it("keeps listening for shortcuts, composition and Enter", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    fireEvent.keyDown(input, { key: "c", metaKey: true });
    fireEvent.keyDown(input, { key: "a", ctrlKey: true });
    fireEvent.keyDown(input, { key: "a", isComposing: true });
    fireEvent.keyDown(input, { key: "ArrowLeft" });
    fireEvent.keyDown(input, { key: "Enter", shiftKey: true });
    expect(FakeRecognition.last.abort).not.toHaveBeenCalled();
    expect(input.value).toBe("hello");
  });

  it.each([
    ["Option", { altKey: true }],
    ["AltGr", { ctrlKey: true, altKey: true }],
  ])("types an %s character like any other key", (_, modifiers) => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    fireEvent.keyDown(input, { key: "@", ...modifiers });
    expect(FakeRecognition.last.abort).toHaveBeenCalled();
    expect(input.value).toBe("hello@");
  });

  it("stops without typing on an IME's first key so composition can start", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    expect(fireEvent.keyDown(input, { key: "Process" })).toBe(true);
    expect(FakeRecognition.last.abort).toHaveBeenCalled();
    expect(input.value).toBe("hello");
  });

  it.each(["Backspace", "Delete"])("stops on %s and leaves the key to edit the box", (key) => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    expect(fireEvent.keyDown(input, { key })).toBe(true);
    expect(FakeRecognition.last.abort).toHaveBeenCalled();
    expect(input.readOnly).toBe(false);
  });

  it("stops on paste and adds the pasted text after the dictated text", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.hear("hello");

    fireEvent.paste(input, { clipboardData: { getData: () => " world", files: [], types: ["text/plain"] } });
    expect(FakeRecognition.last.abort).toHaveBeenCalled();
    expect(input.value).toBe("hello world");
  });

  it("drops late words on send and clears a dictation error", async () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input, send } = renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.fail("no-speech");
    FakeRecognition.last.end();
    expect(screen.getByTestId("conversation-dictation-error").textContent).toBe("No speech was heard.");

    fireEvent.click(mic());
    const recognition = FakeRecognition.last;
    recognition.hear("ship it");
    fireEvent.click(screen.getByTestId("conversation-send"));
    await waitFor(() => expect(send).toHaveBeenCalledWith("ship it", []));
    expect(recognition.abort).toHaveBeenCalled();

    recognition.hear("ship it again");
    recognition.fail("network");
    expect(input.value).toBe("");
    expect(screen.queryByTestId("conversation-dictation-error")).toBeNull();
  });

  it("says why when the microphone is denied", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    renderComposer();
    fireEvent.click(mic());
    FakeRecognition.last.fail("not-allowed");
    FakeRecognition.last.end();
    expect(screen.getByTestId("conversation-dictation-error").textContent).toBe("Microphone access was denied.");
    expect(mic().getAttribute("aria-pressed")).toBe("false");
  });

  it("stops listening when the box becomes unavailable", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { setDisabled } = renderComposer();
    fireEvent.click(mic());
    setDisabled(true);
    expect(FakeRecognition.last.stop).toHaveBeenCalled();
    FakeRecognition.last.end();
    expect(mic().getAttribute("aria-pressed")).toBe("false");
  });
});

describe("ConversationComposer dictation failures", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("says so when the browser refuses to start", () => {
    class Refusing extends FakeRecognition {
      start = vi.fn(() => {
        throw new DOMException("refused", "InvalidStateError");
      });
    }
    vi.stubGlobal("SpeechRecognition", Refusing);
    renderComposer();
    fireEvent.click(mic());
    expect(screen.getByTestId("conversation-dictation-error").textContent).toBe("Dictation could not start.");
    expect(mic().getAttribute("aria-pressed")).toBe("false");
  });

  it("starts a new session on the first click after sending", async () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { send } = renderComposer();
    fireEvent.click(mic());
    const first = FakeRecognition.last;
    first.hear("ship it");
    fireEvent.click(screen.getByTestId("conversation-send"));
    await waitFor(() => expect(send).toHaveBeenCalledOnce());
    expect(mic().getAttribute("aria-pressed")).toBe("false");

    fireEvent.click(mic());
    expect(FakeRecognition.last).not.toBe(first);
    expect(FakeRecognition.last.start).toHaveBeenCalled();
    expect(mic().getAttribute("aria-pressed")).toBe("true");
  });
});

describe("withSpoken", () => {
  it.each([
    ["", "hello", " ", "hello"],
    ["Hi", "there", " ", "Hi there"],
    ["Hi ", "there", " ", "Hi there"],
    ["Hi", "", " ", "Hi"],
    ["今日は", "いい天気", wordGap("ja-JP"), "今日はいい天気"],
  ])("typed %j, heard %j", (typed, spoken, gap, expected) => {
    expect(withSpoken(typed, spoken, gap)).toBe(expected);
  });
});

describe("joinResults", () => {
  it.each([
    [["turn on", " the lights"], " ", "turn on the lights"],
    [["turn on", "turn on the", "turn on the lights"], " ", "turn on the lights"],
    [["hello", "hello world", "again"], " ", "hello world again"],
    [["Turn on", "turn on the lights"], " ", "turn on the lights"],
    [["the", "there it is"], " ", "the there it is"],
    [["a", "about it"], " ", "a about it"],
    [["今日は", "いい天気"], "", "今日はいい天気"],
  ])("%j", (transcripts, gap, expected) => {
    expect(joinResults(transcripts, gap)).toBe(expected);
  });
});

describe("ConversationComposer shortcuts", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("sends on Ctrl+Enter off a Mac", async () => {
    const { input, send } = renderComposer();
    fireEvent.change(input, { target: { value: "hi" } });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", ctrlKey: true });
    await waitFor(() => expect(send).toHaveBeenCalledOnce());
  });

  it("sends on Cmd+Enter on a Mac", async () => {
    vi.resetModules();
    vi.spyOn(navigator, "platform", "get").mockReturnValue("MacIntel");
    // Fresh modules so the platform is read again.
    const { ConversationComposer: MacComposer } = await import("./ConversationComposer");
    const emotion = await import("@emotion/react");
    const { themeFor: macTheme } = await import("@/theme/theme");
    vi.restoreAllMocks();
    const send = vi.fn(async () => {});
    render(
      <emotion.ThemeProvider theme={macTheme("dark")}>
        <MacComposer send={send} />
      </emotion.ThemeProvider>,
    );
    const input = screen.getByTestId("conversation-input");
    fireEvent.change(input, { target: { value: "hi" } });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", ctrlKey: true });
    expect(send).not.toHaveBeenCalled();
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", metaKey: true });
    await waitFor(() => expect(send).toHaveBeenCalledOnce());
  });

  it("ignores shortcuts inside an IME composition", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input, send } = renderComposer();
    fireEvent.change(input, { target: { value: "hi" } });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", ctrlKey: true, isComposing: true });
    fireEvent.keyDown(input, { key: " ", code: "Space", ctrlKey: true, shiftKey: true, isComposing: true });
    expect(send).not.toHaveBeenCalled();
    expect(mic().getAttribute("aria-pressed")).toBe("false");
  });

  it("starts and stops dictation with its shortcut, and Escape stops it", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const { input } = renderComposer();
    const toggle = () => fireEvent.keyDown(input, { key: " ", code: "Space", ctrlKey: true, shiftKey: true });

    toggle();
    expect(mic().getAttribute("aria-pressed")).toBe("true");
    toggle();
    expect(FakeRecognition.last.stop).toHaveBeenCalledOnce();
    FakeRecognition.last.end();
    expect(mic().getAttribute("aria-pressed")).toBe("false");

    toggle();
    fireEvent.keyDown(input, { key: "Escape", code: "Escape" });
    expect(FakeRecognition.last.stop).toHaveBeenCalledOnce();
  });

  it("follows a changed send shortcut, and sends on nothing but Enter once cleared", async () => {
    const { input, send } = renderComposer();
    fireEvent.change(input, { target: { value: "hi" } });
    act(() => setBinding("send", { key: "j", mod: true }));
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", ctrlKey: true });
    expect(send).not.toHaveBeenCalled();
    fireEvent.keyDown(input, { key: "j", code: "KeyJ", ctrlKey: true });
    await waitFor(() => expect(send).toHaveBeenCalledOnce());

    fireEvent.change(input, { target: { value: "again" } });
    act(() => setBinding("send", null));
    fireEvent.keyDown(input, { key: "j", code: "KeyJ", ctrlKey: true });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", ctrlKey: true });
    expect(send).toHaveBeenCalledOnce();
  });
});

describe("ConversationComposer while loading", () => {
  afterEach(() => vi.unstubAllGlobals());

  const buttons = ["attach", "checkpoint", "dictate", "send"];
  // antd's classes set a button's size and shape; emotion's add only colours.
  const shape = (el: Element) => [...el.classList].filter((name) => name.startsWith("ant-btn")).sort();

  it("shows each button as an inert skeleton of the same antd shape, then swaps in the real one", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const ui = (loading: boolean) => (
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationComposer send={vi.fn(async () => {})} onCheckpoint={() => {}} canAttach loading={loading} />
      </ThemeProvider>
    );
    const { rerender } = render(ui(true));

    expect(screen.getByTestId("conversation-composer").getAttribute("aria-busy")).toBe("true");
    expect(screen.getByText("Loading")).toBeTruthy();
    expect(screen.queryAllByRole("button")).toHaveLength(0);
    const shapes = buttons.map((name) => {
      const skeleton = screen.getByTestId(`conversation-${name}-skeleton`);
      expect(skeleton.getAttribute("aria-hidden")).toBe("true");
      expect(skeleton.hasAttribute("inert")).toBe(true);
      expect(screen.queryByTestId(`conversation-${name}`)).toBeNull();
      return shape(skeleton.querySelector("button")!);
    });

    rerender(ui(false));
    expect(screen.getByTestId("conversation-composer").hasAttribute("aria-busy")).toBe(false);
    for (const [index, name] of buttons.entries()) {
      expect(screen.queryByTestId(`conversation-${name}-skeleton`)).toBeNull();
      expect(shape(screen.getByTestId(`conversation-${name}`))).toEqual(shapes[index]);
    }
  });
});
