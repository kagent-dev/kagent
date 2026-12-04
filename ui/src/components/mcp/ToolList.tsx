import type { ReactElement, ReactNode } from "react";
import { Typography } from "antd";
import { useTheme } from "@emotion/react";
import { Link, type To } from "react-router-dom";
import type { BackLinkState } from "@/router/backLink";

const { Paragraph } = Typography;

export interface ToolListItem {
  name: string;
  /** Undefined when the server has not reported the tool. */
  description?: string;
}

interface ToolListProps {
  tools: readonly ToolListItem[];
  /** Marked inside names and descriptions. */
  highlight?: readonly string[];
  /** Where a tool's name links to; no link when it returns undefined. */
  toolTo?: (tool: ToolListItem) => To | undefined;
  linkState?: BackLinkState;
  /** Called when a name link is followed. */
  onSelect?: (name: string) => void;
  /** 12px type, for side panels and table cells. */
  dense?: boolean;
  /** Name and description side by side under a header, for a full-width list. Its start inset is `--tool-list-inset`. */
  columns?: boolean;
  /** For each `li`. */
  itemTestId?: string;
  "data-testid"?: string;
  className?: string;
}

/** Tools, one per row and sorted by name: the name, and its description cut to two lines. */
export function ToolList({
  tools,
  highlight: terms,
  toolTo,
  linkState,
  onSelect,
  dense,
  columns,
  itemTestId = "tool-list-item",
  "data-testid": testId = "tool-list",
  className,
}: ToolListProps) {
  const theme = useTheme();
  const size = dense ? 12 : 13;
  const divider = `1px solid ${columns ? `color-mix(in srgb, ${theme.color.border} 55%, transparent)` : theme.color.border}`;
  // Two columns on a wide list, stacked again when the row gets narrow.
  const row = columns && {
    gridTemplateColumns: "minmax(200px, 320px) 1fr",
    columnGap: theme.space(6),
    alignItems: "baseline",
    paddingInline: `var(--tool-list-inset, ${theme.space(3)}) ${theme.space(6)}`,
    "@media (max-width: 900px)": { gridTemplateColumns: "1fr" },
  };

  const list = (
    <ul
      data-testid={testId}
      className={columns ? undefined : className}
      css={{ listStyle: "none", margin: 0, padding: 0, display: "grid", minWidth: 0 }}
    >
      {sortToolsByName(tools).map((tool) => {
        const name = <Highlighted text={tool.name} terms={terms} />;
        const to = toolTo?.(tool);
        return (
          <li
            key={tool.name}
            data-testid={itemTestId}
            css={{
              display: "grid",
              minWidth: 0,
              fontSize: size,
              lineHeight: "18px",
              padding: columns ? `${theme.space(2.5)} 0` : `${theme.space(2)} ${theme.space(3)}`,
              "&:not(:first-of-type)": { borderTop: divider },
              ...row,
              // A linked tool is one target, like a table row: its name link covers the item.
              ...(to && {
                position: "relative",
                cursor: "pointer",
                "&:hover": { background: theme.color.rowHoverBg },
                "&:active:not(:has(.ant-typography-expand:active, .ant-typography-collapse:active))": { background: theme.color.rowPressBg, ".ant-typography": { color: theme.color.text } },
                "&:has([data-testid=tool-list-link]:focus-visible)": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: -2 },
                ".ant-typography-expand, .ant-typography-collapse": { position: "relative", zIndex: 1 },
              }),
            }}
          >
            <span css={{ fontFamily: columns ? theme.font.body : theme.font.mono, fontWeight: columns ? 600 : undefined, overflowWrap: "anywhere", color: theme.color.text }}>
              {to ? (
                <Link
                  to={to}
                  state={linkState}
                  onClick={() => onSelect?.(tool.name)}
                  data-testid="tool-list-link"
                  css={{
                    "&&, &&:hover, &&:active": { color: theme.color.text },
                    fontWeight: "inherit",
                    outline: "none",
                    "&::after": { content: '""', position: "absolute", inset: 0 },
                  }}
                >
                  {name}
                </Link>
              ) : (
                name
              )}
            </span>
            <ClampedText size={size}>
              {tool.description ? highlight(tool.description, terms) : "No description reported."}
            </ClampedText>
          </li>
        );
      })}
    </ul>
  );
  if (!columns) return list;
  return (
    <div className={className} css={{ minWidth: 0 }}>
      <div
        aria-hidden
        css={{
          display: "grid",
          ...row,
          fontSize: 12,
          lineHeight: "18px",
          fontWeight: 600,
          color: theme.color.textMuted,
          paddingBlock: theme.space(2),
          borderBottom: `1px solid ${theme.color.border}`,
        }}
      >
        <span>Tool</span>
        <span>Description</span>
      </div>
      {list}
    </div>
  );
}

/** Muted text cut to two lines, with more/less when there is more to see. */
export function ClampedText({ children, size = 12 }: { children: ReactNode; size?: number }) {
  const theme = useTheme();
  return (
    <Paragraph
      css={{ "&&": { margin: 0, fontSize: size, lineHeight: "18px", color: theme.color.textMuted } }}
      ellipsis={{ rows: 2, expandable: "collapsible", symbol: (expanded) => (expanded ? "less" : "more") }}
    >
      {children}
    </Paragraph>
  );
}

/**
 * The tools in alphabetical order by name. Numeric-aware, so `tool_2` sorts before
 * `tool_10`; names that differ only in case still get one fixed order.
 */
function sortToolsByName<T extends ToolListItem>(tools: readonly T[]): T[] {
  return [...tools].sort(
    (a, b) =>
      a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" }) ||
      a.name.localeCompare(b.name, undefined, { numeric: true }),
  );
}

/** `text` with each occurrence of any of `terms` in a `<mark>`. */
export function Highlighted({ text, terms }: { text: string; terms?: readonly string[] }) {
  return <>{highlight(text, terms)}</>;
}

/**
 * The same as plain strings and marks rather than one element, so a clamped paragraph can
 * still cut the text. Text nodes rather than HTML, so a description cannot inject markup.
 */
function highlight(text: string, terms?: readonly string[]): Array<string | ReactElement> {
  const needles = (terms ?? []).map((term) => term.trim().toLowerCase()).filter(Boolean);
  const nodes: Array<string | ReactElement> = [];
  const haystack = text.toLowerCase();
  let cursor = 0;
  for (;;) {
    let at = -1;
    let length = 0;
    for (const needle of needles) {
      const found = haystack.indexOf(needle, cursor);
      if (found !== -1 && (at === -1 || found < at || (found === at && needle.length > length))) {
        at = found;
        length = needle.length;
      }
    }
    if (at === -1) break;
    if (at > cursor) nodes.push(text.slice(cursor, at));
    nodes.push(
      // Positional keys: the list is rebuilt whenever the terms change.
      // Doubled class, so antd's yellow `.ant-typography mark` does not win inside a description.
      <mark key={at} css={(theme) => ({ "&&": { background: theme.color.markBg, color: theme.color.markText, borderRadius: 2, padding: "0 1px" } })}>
        {text.slice(at, at + length)}
      </mark>,
    );
    cursor = at + length;
  }
  if (cursor < text.length) nodes.push(text.slice(cursor));
  return nodes;
}
