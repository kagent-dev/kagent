import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createRef, type Ref } from "react";
import { ThemeProvider } from "@emotion/react";
import { afterEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { LinkFile } from "@/api/conversation/attachments";
import { themeFor } from "@/theme/theme";
import { ConversationComposer, type ConversationComposerHandle } from "./ConversationComposer";
import { QueuedMessages } from "./QueuedMessages";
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
    fireEvent.click(screen.getByTestId("conversation-queue"));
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

  describe("message history", () => {
    const up = (input: HTMLElement) => fireEvent.keyDown(input, { key: "ArrowUp" });
    const down = (input: HTMLElement) => fireEvent.keyDown(input, { key: "ArrowDown" });
    function renderWithHistory(
      history: string[],
      restore = vi.fn(() => undefined as { text: string; files: File[] } | undefined),
      ref?: Ref<ConversationComposerHandle>,
    ) {
      render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer ref={ref} send={vi.fn(async () => {})} onRestoreQueuedMessages={restore} history={history} canAttach /></ThemeProvider>);
      return screen.getByTestId<HTMLTextAreaElement>("conversation-input");
    }

    it("loads the queue first, then each older sent message, stopping at the oldest", () => {
      const restore = vi.fn<() => { text: string; files: File[] } | undefined>()
        .mockReturnValueOnce({ text: "queued", files: [] })
        .mockReturnValue(undefined);
      const input = renderWithHistory(["newest", "older"], restore);
      up(input);
      expect(input).toHaveValue("queued");
      up(input);
      expect(input).toHaveValue("newest");
      up(input);
      expect(input).toHaveValue("older");
      up(input);
      expect(input).toHaveValue("older");
      expect(restore).toHaveBeenCalledOnce();
    });

    it("brings the restored queue back, files included, on ArrowDown past the newest", () => {
      const queuedFile = new File(["q"], "queued.txt", { type: "text/plain" });
      const restore = vi.fn<() => { text: string; files: File[] } | undefined>()
        .mockReturnValueOnce({ text: "queued", files: [queuedFile] })
        .mockReturnValue(undefined);
      const input = renderWithHistory(["newest"], restore);
      up(input);
      up(input);
      expect(input).toHaveValue("newest");
      expect(screen.queryByTestId("attachment-name")).toBeNull();
      down(input);
      expect(input).toHaveValue("queued");
      expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["queued.txt"]);
    });

    it("unstacks when ArrowUp swaps a two-line restored queue for a one-line message", () => {
      const restore = vi.fn<() => { text: string; files: File[] } | undefined>()
        .mockReturnValueOnce({ text: "first\nsecond", files: [] })
        .mockReturnValue(undefined);
      // Wide, so the layout is stacked only by the text.
      const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1000);
      onTestFinished(() => width.mockRestore());
      const input = renderWithHistory(["one line"], restore);
      const surface = screen.getByTestId("conversation-composer-surface");
      up(input);
      expect(surface).toHaveAttribute("data-stacked", "true");
      input.setSelectionRange(0, 0);
      up(input);
      expect(input).toHaveValue("one line");
      expect(surface).toHaveAttribute("data-stacked", "false");
    });

    function draftWithFile(input: HTMLTextAreaElement) {
      fireEvent.change(screen.getByTestId("conversation-file-input"), { target: { files: [new File(["d"], "draft.txt", { type: "text/plain" })] } });
      fireEvent.change(input, { target: { value: "my draft" } });
      input.setSelectionRange(0, 0);
    }

    it("walks back with ArrowDown and restores the saved buffer with its files", () => {
      const input = renderWithHistory(["newest", "older"]);
      draftWithFile(input);
      up(input);
      up(input);
      down(input);
      expect(input).toHaveValue("newest");
      down(input);
      expect(input).toHaveValue("my draft");
      expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["draft.txt"]);
      down(input);
      expect(input).toHaveValue("my draft");
    });

    it("keeps the saved buffer when a history entry is edited", () => {
      const input = renderWithHistory(["newest"]);
      draftWithFile(input);
      up(input);
      fireEvent.change(input, { target: { value: "newest, edited" } });
      down(input);
      expect(input).toHaveValue("my draft");
      expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["draft.txt"]);
    });

    it("restores queued text onto the saved buffer, not onto a shown history entry", () => {
      const ref = createRef<ConversationComposerHandle>();
      const input = renderWithHistory(["newest"], undefined, ref);
      draftWithFile(input);
      up(input);
      expect(input).toHaveValue("newest");
      act(() => ref.current?.restore("queued", []));
      expect(input).toHaveValue("queued\nmy draft");
      expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["draft.txt"]);
    });

    it("keeps an edited history entry when queued text is restored over it", () => {
      const ref = createRef<ConversationComposerHandle>();
      const input = renderWithHistory(["newest"], undefined, ref);
      draftWithFile(input);
      up(input);
      fireEvent.change(input, { target: { value: "newest, edited" } });
      act(() => ref.current?.restore("queued", []));
      expect(input).toHaveValue("queued\nnewest, edited\nmy draft");
      expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["draft.txt"]);
    });

    it("keeps stepping through the history it started with when a message is sent mid-browse", () => {
      const ref = createRef<ConversationComposerHandle>();
      const composerWith = (history: string[]) => (
        <ThemeProvider theme={themeFor("dark")}><ConversationComposer ref={ref} send={vi.fn(async () => {})} history={history} /></ThemeProvider>
      );
      const { rerender } = render(composerWith(["M", "older"]));
      const input = screen.getByTestId<HTMLTextAreaElement>("conversation-input");
      up(input);
      expect(input).toHaveValue("M");
      rerender(composerWith(["Q1", "M", "older"]));
      up(input);
      expect(input).toHaveValue("older");
      // Unedited, so a restore does not copy the shown entry into the draft.
      act(() => ref.current?.restore("queued", []));
      expect(input).toHaveValue("queued");
    });

    it("keeps a history edit after arrowing down to the draft and back up", () => {
      const input = renderWithHistory(["newest"]);
      up(input);
      fireEvent.change(input, { target: { value: "newest, edited" } });
      down(input);
      expect(input).toHaveValue("");
      up(input);
      expect(input).toHaveValue("newest, edited");
    });

    it("shows an edited history entry again after arrowing away and back", () => {
      const input = renderWithHistory(["newest", "older"]);
      up(input);
      fireEvent.change(input, { target: { value: "newest, edited" } });
      input.setSelectionRange(0, 0);
      up(input);
      expect(input).toHaveValue("older");
      down(input);
      expect(input).toHaveValue("newest, edited");
    });

    it("moves the caret inside a multi-line message before stepping past it", () => {
      const input = renderWithHistory(["line one\nline two", "older"]);
      up(input);
      expect(input).toHaveValue("line one\nline two");
      input.setSelectionRange(12, 12);
      up(input);
      expect(input).toHaveValue("line one\nline two");
      input.setSelectionRange(3, 3);
      up(input);
      expect(input).toHaveValue("older");
      down(input);
      input.setSelectionRange(3, 3);
      down(input);
      expect(input).toHaveValue("line one\nline two");
      input.setSelectionRange(12, 12);
      down(input);
      expect(input).toHaveValue("");
    });
  });

  it("restores queued text and files above the draft on ArrowUp from the start of the box", () => {
    const queuedFile = new File(["queued"], "queued.txt", { type: "text/plain" });
    const restore = vi.fn(() => ({ text: "first\nsecond", files: [queuedFile] }));
    const enqueue = vi.fn(() => true);
    render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer send={vi.fn(async () => {})} enqueue={enqueue} isStreaming onCancel={vi.fn(async () => {})} onRestoreQueuedMessages={restore} canAttach /></ThemeProvider>);
    const input = screen.getByTestId<HTMLTextAreaElement>("conversation-input");
    fireEvent.change(input, { target: { value: "draft\nline two" } });
    // Caret on the second line: ArrowUp moves the caret, not the queue.
    input.setSelectionRange(10, 10);
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(restore).not.toHaveBeenCalled();
    // Mid first line, which may be a wrapped line: still moves the caret.
    input.setSelectionRange(2, 2);
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(restore).not.toHaveBeenCalled();
    input.setSelectionRange(0, 0);
    fireEvent.keyDown(input, { key: "ArrowUp", isComposing: true });
    expect(restore).not.toHaveBeenCalled();

    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(restore).toHaveBeenCalledOnce();
    expect(input).toHaveValue("first\nsecond\ndraft\nline two");
    expect(screen.getAllByTestId("attachment-name").map((node) => node.textContent)).toEqual(["queued.txt"]);
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
    expect(enqueue).toHaveBeenCalledWith("first\nsecond\ndraft\nline two", [queuedFile]);
  });

  it("swaps Send for Queue in the same slot and shows Stop before the other buttons while streaming", () => {
    const onCancel = vi.fn(async () => {});
    const enqueue = vi.fn(() => true);
    const props = { send: vi.fn(async () => {}), enqueue, onCancel, onCheckpoint: vi.fn() };
    const { rerender } = render(<ThemeProvider theme={themeFor("dark")}><ConversationComposer {...props} /></ThemeProvider>);
    const slotOf = (testId: string) => screen.getByTestId(testId).closest(".ant-space-item");
    const lastSlot = () => [...screen.getAllByRole("button", { hidden: true })].at(-1)?.closest(".ant-space-item");
    const firstSlot = () => screen.getByTestId("conversation-checkpoint").closest(".ant-space-item")?.previousElementSibling;
    expect(slotOf("conversation-send")).toBe(lastSlot());
    // Hidden but kept in the row, so the box keeps its width when a turn starts.
    const stopSlot = firstSlot()?.querySelector("button");
    expect(stopSlot).toHaveAttribute("aria-hidden", "true");
    expect(stopSlot).toBeDisabled();
    expect(screen.queryByTestId("conversation-cancel")).toBeNull();
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();

    rerender(<ThemeProvider theme={themeFor("dark")}><ConversationComposer {...props} isStreaming /></ThemeProvider>);
    expect(screen.queryByTestId("conversation-send")).toBeNull();
    expect(slotOf("conversation-queue")).toBe(lastSlot());
    expect(slotOf("conversation-cancel")).toBe(firstSlot());
    expect(screen.getByRole("button", { name: "Stop" })).not.toHaveAttribute("aria-hidden");
    expect(screen.getByTestId("conversation-queue")).toBeDisabled();
    fireEvent.change(screen.getByTestId("conversation-input"), { target: { value: "next" } });
    fireEvent.click(screen.getByTestId("conversation-queue"));
    expect(enqueue).toHaveBeenCalledWith("next", []);
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    expect(onCancel).toHaveBeenCalledOnce();
  });

  it("clamps a long queued message to three lines and scrolls a long queue inside a capped block", () => {
    const text = Array.from({ length: 60 }, (_, i) => `line ${i}`).join("\n");
    render(<ThemeProvider theme={themeFor("dark")}><QueuedMessages messages={[{ id: "1", text, files: [] }]} onDelete={vi.fn()} onRestore={vi.fn()} /></ThemeProvider>);
    const shown = screen.getByTestId("queued-message-text");
    expect(getComputedStyle(shown).getPropertyValue("-webkit-line-clamp")).toBe("3");
    // Label and tooltip are capped at 200 characters.
    expect(screen.getByTestId("queued-message-restore")).toHaveAttribute("title", `Edit queued message: ${text.slice(0, 199)}…`);
    expect(screen.getByTestId("queued-message-restore")).toHaveAttribute("aria-label", `Edit queued message: ${text.slice(0, 199)}…`);
    expect(getComputedStyle(screen.getByTestId("queued-messages")).maxBlockSize).toBe("40dvh");
    expect(getComputedStyle(screen.getByTestId("queued-messages-list")).overflowY).toBe("auto");
  });

  it("shows an unnumbered queue; a click restores a message and Delete only deletes", () => {
    const messages = [
      { id: "1", text: "first", files: [] },
      { id: "2", text: "second", files: [new File(["data"], "notes.txt", { type: "text/plain" })] },
    ];
    const onDelete = vi.fn();
    const onRestore = vi.fn();
    render(<ThemeProvider theme={themeFor("dark")}><QueuedMessages messages={messages} onDelete={onDelete} onRestore={onRestore} /></ThemeProvider>);
    expect(screen.getByRole("heading", { name: "Queued" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Queued messages" })).toBeInTheDocument();
    expect(screen.getAllByTestId("queued-message")).toHaveLength(2);
    expect(screen.getByText("notes.txt")).toBeInTheDocument();
    expect(screen.queryByText(/Queued message \d/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Delete queued message: second" }));
    expect(onDelete).toHaveBeenCalledWith("2");
    expect(onRestore).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Edit this and 1 later queued message: first" }));
    expect(onRestore).toHaveBeenCalledWith("1");
    expect(onDelete).toHaveBeenCalledOnce();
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

  it("shows every button disabled in place, then enables them", () => {
    vi.stubGlobal("SpeechRecognition", FakeRecognition);
    const ui = (loading: boolean) => (
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationComposer send={vi.fn(async () => {})} onCheckpoint={() => {}} canAttach loading={loading} />
      </ThemeProvider>
    );
    const { rerender } = render(ui(true));

    expect(screen.getByTestId("conversation-composer").getAttribute("aria-busy")).toBe("true");
    for (const name of buttons) expect(screen.getByTestId(`conversation-${name}`).hasAttribute("disabled")).toBe(true);

    rerender(ui(false));
    expect(screen.getByTestId("conversation-composer").hasAttribute("aria-busy")).toBe(false);
    for (const name of ["attach", "dictate"]) {
      expect(screen.getByTestId(`conversation-${name}`).hasAttribute("disabled")).toBe(false);
    }
  });
});

describe("ConversationComposer when attachments are disabled", () => {
  afterEach(() => {
    delete window.environmentVariables;
  });

  it("hides the attach button and disables file paste, drop, links, and restored files", async () => {
    window.environmentVariables = { ENABLE_ATTACHMENTS: "false" };
    const send = vi.fn<(text: string, files: File[]) => Promise<void>>(async () => {});
    const ref = createRef<ConversationComposerHandle>();
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationComposer ref={ref} send={send} canAttach />
      </ThemeProvider>,
    );

    expect(screen.getByTestId("conversation-composer").getAttribute("data-can-attach")).toBe("false");
    expect(screen.queryByTestId("conversation-attach")).toBeNull();
    expect(screen.queryByTestId("conversation-file-input")).toBeNull();

    // Pasting files does nothing; pasting plain text still updates the box.
    const input = screen.getByTestId("conversation-input");
    const file = new File(["png"], "shot.png", { type: "image/png" });
    fireEvent.paste(input, { clipboardData: { getData: () => "", files: [file], types: ["Files"] } });
    expect(screen.queryByTestId("conversation-staged-files")).toBeNull();
    fireEvent.change(input, { target: { value: TEXT } });

    // Dragging and dropping files claims the drop (so the tab does not navigate) without staging or showing the overlay.
    const drag = new Event("dragenter", { bubbles: true, cancelable: true });
    Object.defineProperty(drag, "dataTransfer", { value: { types: ["Files"] } });
    fireEvent(window, drag);
    expect(screen.queryByTestId("conversation-drop-overlay")).toBeNull();

    const drop = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(drop, "dataTransfer", { value: { types: ["Files"], files: [file] } });
    fireEvent(window, drop);
    expect(drop.defaultPrevented).toBe(true);
    expect(screen.queryByTestId("conversation-staged-files")).toBeNull();

    // Restoring a queued draft ignores attached files.
    act(() => ref.current?.restore("queued", [file]));
    expect(screen.queryByTestId("conversation-staged-files")).toBeNull();

    // Sending sends the text without LinkFile parts.
    fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13 });
    await waitFor(() => expect(send).toHaveBeenCalledOnce());
    expect(send.mock.calls[0][1]).toEqual([]);
  });

  it("keeps the attach button visible and disabled when enabled globally for a non-file runtime", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ConversationComposer send={vi.fn(async () => {})} canAttach={false} runtime="codex" />
      </ThemeProvider>,
    );

    const attach = screen.getByTestId("conversation-attach");
    expect(attach.hasAttribute("disabled")).toBe(true);
  });
});
