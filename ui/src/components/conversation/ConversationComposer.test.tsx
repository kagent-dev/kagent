import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createRef } from "react";
import { ThemeProvider } from "@emotion/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LinkFile } from "@/api/conversation/attachments";
import { themeFor } from "@/theme/theme";
import { ConversationComposer, type ConversationComposerHandle } from "./ConversationComposer";
import { QueuedMessages } from "./QueuedMessages";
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

describe("messages queued during a response", () => {
  it("enqueues text and clears the composer while streaming", async () => {
    const enqueue = vi.fn(() => true);
    render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer send={vi.fn(async () => {})} enqueue={enqueue} isStreaming onCancel={vi.fn(async () => {})} /></ThemeProvider>);
    const input = screen.getByTestId("conversation-input");
    fireEvent.change(input, { target: { value: "first message" } });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(enqueue).toHaveBeenCalledWith("first message", []);
    expect(input).toHaveValue("");
  });

  it("queues attachments and text links with a streaming message", () => {
    const file = new File(["contents"], "notes.txt", { type: "text/plain" });
    let enqueuedText = "";
    let enqueuedFiles: File[] = [];
    const enqueue = vi.fn((text: string, files: File[]) => {
      enqueuedText = text;
      enqueuedFiles = files;
      return true;
    });
    render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer send={vi.fn(async () => {})} enqueue={enqueue} isStreaming onCancel={vi.fn(async () => {})} canAttach /></ThemeProvider>);
    const input = screen.getByTestId("conversation-input");
    fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [file] } });
    fireEvent.change(input, { target: { value: "read https://files.example/a.pdf" } });
    fireEvent.click(screen.getByRole("button", { name: "Queue" }));
    expect(enqueue).toHaveBeenCalledOnce();
    expect(enqueuedText).toBe("read https://files.example/a.pdf");
    expect(enqueuedFiles).toEqual([file, expect.any(LinkFile)]);
    expect(input).toHaveValue("");
    expect(screen.queryByTestId("conversation-staged-files")).toBeNull();
  });

  it("restores queued files before already staged files and places queued text before the draft", () => {
    const ref = createRef<ConversationComposerHandle>();
    const queuedFile = new File(["queued"], "queued.txt", { type: "text/plain" });
    const draftFile = new File(["draft"], "draft.txt", { type: "text/plain" });
    render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer ref={ref} send={vi.fn(async () => {})} canAttach /></ThemeProvider>);
    fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [draftFile] } });
    fireEvent.change(screen.getByTestId("conversation-input"), { target: { value: "draft" } });

    act(() => ref.current?.restore("queued", [queuedFile]));

    expect(screen.getByTestId("conversation-input")).toHaveValue("queued\ndraft");
    expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["queued.txt", "draft.txt"]);
  });

  it("restores queued text in order on ArrowUp only when the draft is empty", () => {
    const restore = vi.fn(() => ({ text: "first\nsecond", files: [] }));
    const enqueue = vi.fn(() => true);
    render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer send={vi.fn(async () => {})} enqueue={enqueue} isStreaming onCancel={vi.fn(async () => {})} onRestoreQueuedMessages={restore} /></ThemeProvider>);
    const input = screen.getByTestId("conversation-input");
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(input).toHaveValue("first\nsecond");
    fireEvent.change(input, { target: { value: "draft" } });
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(restore).toHaveBeenCalledOnce();
    expect(input).toHaveValue("draft");
    fireEvent.change(input, { target: { value: "" } });
    fireEvent.keyDown(input, { key: "ArrowUp" });
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(enqueue).toHaveBeenCalledOnce();
    expect(enqueue).toHaveBeenCalledWith("first\nsecond", []);
  });

  it("shows an unnumbered queue and deletes only the selected message", () => {
    const messages = [
      { id: "1", text: "first", files: [] },
      { id: "2", text: "second", files: [new File(["data"], "notes.txt", { type: "text/plain" })] },
    ];
    const onDelete = vi.fn();
    render(<ThemeProvider theme={themeFor("dark")}><QueuedMessages messages={messages} onDelete={onDelete} /></ThemeProvider>);
    expect(screen.getByRole("heading", { name: "Queued messages" })).toBeInTheDocument();
    expect(screen.getAllByTestId("queued-message")).toHaveLength(2);
    expect(screen.getByText("notes.txt")).toBeInTheDocument();
    expect(screen.queryByText(/Queued message \d/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Delete queued message: second" }));
    expect(onDelete).toHaveBeenCalledWith("2");
    expect(screen.queryByRole("button", { name: /Edit/ })).toBeNull();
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
