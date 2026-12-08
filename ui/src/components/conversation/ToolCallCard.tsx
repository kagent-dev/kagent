import { useState, type ReactNode } from "react";
import { keyframes, useTheme, type Theme } from "@emotion/react";
import { Ban, Check, ChevronRight, CircleDashed, LoaderCircle, Wrench, X } from "lucide-react";
import type { ConversationDataPart } from "@/api";
import { stableJson } from "./stableJson";
import { splitToolImages } from "./toolImages";
import { pairToolParts, type ToolPairing, type ToolUse } from "./toolRuns";

type ToolStatus = "running" | "done" | "failed" | "not run" | "no result";

type ToolSummary = {
  name: string;
  status: ToolStatus;
  args?: string;
  result?: string;
  /** A short line shown without expanding: the error, or why the tool did not run. */
  note?: string;
  images: string[];
};

/** One tool part on its own, for the part-renderer map. */
export function ToolCallCard({ part }: { part: ConversationDataPart }) {
  return <ToolCallGroup parts={[part]} />;
}

/** A data part that is not a tool, such as a plain A2A JSON payload: its JSON, with no status. */
export function DataPartCard({ part }: { part: ConversationDataPart }) {
  return <Payload testId="conversation-data-payload" body={stableJson(part.data)} />;
}

/**
 * Back-to-back tool parts as one line per tool, or "Used N tools" for several.
 * Failures and images stay visible while collapsed; the JSON is behind "Show details".
 * `pairing` comes from the whole task; without it the parts are paired among themselves.
 */
export function ToolCallGroup({ parts, pairing }: { parts: ConversationDataPart[]; pairing?: ToolPairing }) {
  const theme = useTheme();
  const [isOpen, setOpen] = useState(false);
  const uses = pairing ?? pairToolParts(parts, true);
  // A result missing from the pairing is drawn with its call, which may sit in an earlier message.
  const tools = parts.flatMap((part) => {
    const use = uses.get(part);
    return use ? [summarize(use)] : [];
  });
  if (tools.length === 0) return null;

  const isGroup = tools.length > 1;
  const failed = tools.filter((tool) => tool.status === "failed").length;
  const isRunning = tools.some((tool) => tool.status === "running");
  // Collapsed rows stay mounted, so an open "Show details" survives the group growing or toggling.
  const isShown = (tool: ToolSummary) => !isGroup || isOpen || tool.status === "failed" || tool.images.length > 0;
  return (
    <div data-testid="conversation-tool-group" css={{ display: "grid", gap: theme.space(1), minWidth: 0 }}>
      {isGroup ? (
        <ToggleLine
          testId="conversation-tool-group-toggle"
          isOpen={isOpen}
          onToggle={() => setOpen(!isOpen)}
          label={isOpen ? "Hide tools" : "Show tools"}
        >
          <StatusIcon status={isRunning ? "running" : "done"} neutral />
          <span css={{ color: theme.color.text }}>{`${isRunning ? "Using" : "Used"} ${tools.length} tools`}</span>
          {failed > 0 ? <span css={{ color: theme.color.dangerText }}>{`${failed} failed`}</span> : null}
        </ToggleLine>
      ) : null}
      <div
        css={{
          display: tools.some(isShown) ? "grid" : "none",
          gap: theme.space(1),
          paddingInlineStart: isGroup ? theme.space(4) : 0,
          minWidth: 0,
        }}
      >
        {tools.map((tool, index) => (
          <ToolRow key={index} tool={tool} hidden={!isShown(tool)} />
        ))}
      </div>
    </div>
  );
}

function ToolRow({ tool, hidden }: { tool: ToolSummary; hidden: boolean }) {
  const theme = useTheme();
  const [isOpen, setOpen] = useState(false);
  const hasDetails = tool.args !== undefined || tool.result !== undefined;
  return (
    <div
      data-testid="conversation-tool-call"
      data-tool-name={tool.name}
      data-status={tool.status}
      hidden={hidden}
      css={{ display: hidden ? "none" : "grid", gap: theme.space(1), minWidth: 0 }}
    >
      <ToggleLine
        testId="conversation-tool-toggle"
        isOpen={isOpen}
        onToggle={hasDetails ? () => setOpen(!isOpen) : undefined}
        label={isOpen ? "Hide details" : "Show details"}
      >
        <StatusIcon status={tool.status} />
        <span css={{ color: theme.color.text, fontFamily: theme.font.mono, overflowWrap: "anywhere" }}>
          {tool.name}
        </span>
        <span>{tool.status}</span>
      </ToggleLine>
      {tool.note ? (
        <div
          data-testid="conversation-tool-error"
          title={tool.note}
          css={{
            color: tool.status === "failed" ? theme.color.dangerText : theme.color.textMuted,
            fontSize: 12,
            paddingInlineStart: theme.space(6),
            overflow: "hidden",
            textOverflow: "ellipsis",
            whiteSpace: "nowrap",
          }}
        >
          {tool.note}
        </div>
      ) : null}
      {isOpen ? (
        <div css={{ display: "grid", gap: theme.space(2), paddingInlineStart: theme.space(6), minWidth: 0 }}>
          {tool.args !== undefined ? <Payload label="Arguments" testId="conversation-tool-args" body={tool.args} /> : null}
          {tool.result !== undefined ? (
            <Payload label="Result" testId="conversation-tool-result" body={tool.result} />
          ) : null}
        </div>
      ) : null}
      {/* Not through markdown: react-markdown strips `data:` URIs. */}
      {tool.images.map((src, index) => (
        <img
          key={index}
          data-testid="conversation-tool-image"
          src={src}
          alt={`${tool.name} result image ${index + 1}`}
          css={{
            display: "block",
            maxWidth: "100%",
            maxHeight: 480,
            marginInlineStart: theme.space(6),
            borderRadius: theme.radius.sm,
            border: `1px solid ${theme.color.border}`,
          }}
        />
      ))}
    </div>
  );
}

/** A one-line button that opens a section below it; plain text when there is nothing to open. */
function ToggleLine({
  testId,
  isOpen,
  onToggle,
  label,
  children,
}: {
  testId: string;
  isOpen: boolean;
  onToggle?: () => void;
  label: string;
  children: ReactNode;
}) {
  const theme = useTheme();
  const line = {
    display: "inline-flex",
    alignItems: "center",
    gap: theme.space(2),
    justifySelf: "start",
    maxWidth: "100%",
    minHeight: 28,
    paddingInline: theme.space(2),
    marginInlineStart: `calc(-1 * ${theme.space(2)})`,
    border: "none",
    borderRadius: theme.radius.sm,
    background: "transparent",
    color: theme.color.textMuted,
    fontSize: 13,
    fontFamily: "inherit",
    textAlign: "start",
  } as const;
  if (!onToggle) return <div css={line}>{children}</div>;
  return (
    <button
      type="button"
      data-testid={testId}
      aria-expanded={isOpen}
      onClick={onToggle}
      css={{
        ...line,
        cursor: "pointer",
        transition: "none",
        "&:hover": { background: theme.color.rowHoverBg },
        "&:active": { background: theme.color.rowPressBg },
        "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
      }}
    >
      {children}
      <span css={{ display: "inline-flex", alignItems: "center", gap: 2, fontSize: 12, whiteSpace: "nowrap" }}>
        {label}
        <ChevronRight size={14} aria-hidden css={{ transform: isOpen ? "rotate(90deg)" : undefined }} />
      </span>
    </button>
  );
}

const spin = keyframes({ from: { transform: "rotate(0deg)" }, to: { transform: "rotate(360deg)" } });

function StatusIcon({ status, neutral = false }: { status: ToolStatus; neutral?: boolean }) {
  const theme = useTheme();
  const props = { size: 14, "aria-hidden": true, css: { flexShrink: 0, color: iconColor(theme, status) } };
  if (status === "running") return <LoaderCircle {...props} css={{ ...props.css, animation: `${spin} 1s linear infinite` }} />;
  if (neutral) return <Wrench {...props} css={{ ...props.css, color: theme.color.textMuted }} />;
  if (status === "failed") return <X {...props} />;
  if (status === "not run") return <Ban {...props} />;
  if (status === "no result") return <CircleDashed {...props} />;
  return <Check {...props} />;
}

function iconColor(theme: Theme, status: ToolStatus): string {
  if (status === "failed") return theme.color.dangerText;
  if (status === "done") return theme.color.successText;
  return theme.color.textMuted;
}

function Payload({ label, testId, body }: { label?: string; testId: string; body: string }) {
  const theme = useTheme();
  return (
    <div css={{ display: "grid", gap: theme.space(1), minWidth: 0 }}>
      {label ? <span css={{ color: theme.color.textMuted, fontSize: 12 }}>{label}</span> : null}
      <pre
        data-testid={testId}
        css={{
          margin: 0,
          padding: theme.space(2),
          border: `1px solid ${theme.color.border}`,
          borderRadius: theme.radius.sm,
          background: theme.color.bgElevated,
          fontFamily: theme.font.mono,
          fontSize: 12,
          color: theme.color.text,
          // Not wrapped: wrapping JSON breaks indentation and splits tokens, so it scrolls instead.
          whiteSpace: "pre",
          overflowX: "auto",
          maxWidth: "100%",
        }}
      >
        {body}
      </pre>
    </div>
  );
}

const NOT_RUN_NOTE = "Permission was denied, so this tool was not run.";

// Keyed by part object, so a re-render with a new parts array does not rebuild megabytes of image data URIs.
const argsCache = new WeakMap<ConversationDataPart, string>();
const resultCache = new WeakMap<ConversationDataPart, ResultSummary>();

type ResultSummary = Omit<ToolSummary, "name" | "args">;

/** Reduces a call and its answer to what the line and its details show. */
function summarize({ call, result, missing }: ToolUse): ToolSummary {
  const name = [call?.data.name, result?.data.name].find((value) => typeof value === "string") ?? "tool";
  let args: string | undefined;
  if (call) {
    args = argsCache.get(call) ?? stableJson(call.data.args ?? {});
    argsCache.set(call, args);
  }
  if (!result) {
    const status = missing ?? "running";
    return { name, status, args, note: status === "not run" ? NOT_RUN_NOTE : undefined, images: [] };
  }
  let summary = resultCache.get(result);
  if (!summary) resultCache.set(result, (summary = summarizeResult(result)));
  return { name, args, ...summary };
}

function summarizeResult(result: ConversationDataPart): ResultSummary {
  if (result.dataKind === "tool_not_run") return { status: "not run", note: NOT_RUN_NOTE, images: [] };

  const response = result.data.response;
  if (result.dataKind !== "tool_result" || !response || typeof response !== "object") {
    return { status: "done", result: stableJson(result.data), images: [] };
  }
  // `output` is what the controller sends and `result` the other spelling; anything else prints whole.
  const { images, rest } = splitToolImages(response as Record<string, unknown>);
  const { output, result: other, isError, error, content } = rest as Record<string, unknown>;
  const payload = output ?? other;
  const body = typeof payload === "string" ? payload : stableJson(payload ?? rest);
  const failed = isError === true || error !== undefined;
  const sources = images.map((image) => `data:${image.mimeType};base64,${image.data}`);
  // An image-only result has no text worth a details section.
  const resultText = sources.length > 0 && (body === "" || body === "{}") ? undefined : body;
  return {
    status: failed ? "failed" : "done",
    result: resultText,
    note: failed ? errorLine(error, payload, content) : undefined,
    images: sources,
  };
}

/** The first line of an error's text, from a string or the first `{type: "text"}` block of a structured failure. */
function errorLine(...candidates: unknown[]): string {
  for (const value of candidates) {
    const text =
      typeof value === "string"
        ? value
        : Array.isArray(value)
          ? (value.find((block) => block?.type === "text" && typeof block.text === "string")?.text as string | undefined)
          : undefined;
    const line = text?.trim().split("\n", 1)[0];
    if (line) return line;
  }
  return "The tool returned an error.";
}
