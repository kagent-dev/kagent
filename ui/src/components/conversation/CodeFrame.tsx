import { useMemo, type HTMLAttributes, type ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { Copy } from "lucide-react";
import toast from "react-hot-toast";
import { copyText } from "@/components/common/copyText";
import { useThemeMode } from "@/theme/useThemeMode";
import { markdownPalette } from "./markdownPalette";

/** Header strip height: label on the left, copy button on the right. */
const HEAD_HEIGHT = 36;

interface CodeFrameProps extends HTMLAttributes<HTMLElement> {
  /** The header label, e.g. "yaml" or "Arguments". */
  label: string;
  /** What the copy button and its toast call the text, e.g. "Arguments". */
  copyName: string;
  copyTestId?: string;
  text: string;
  children: ReactNode;
}

/** A code surface: a header strip with its label and copy button over the code. Code blocks and tool payloads share it. */
export function CodeFrame({ label, copyName, copyTestId, text, children, ...rest }: CodeFrameProps) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  const palette = useMemo(() => markdownPalette(theme, mode), [theme, mode]);
  async function copy() {
    if (await copyText(text)) toast.success(`${copyName} copied`);
    else toast.error(`Could not copy ${copyName.toLowerCase()}`);
  }
  return (
    <section
      {...rest}
      css={{
        minWidth: 0,
        border: `1px solid ${palette.codeBorder}`,
        borderRadius: theme.radius.sm,
        overflow: "hidden",
        background: palette.codeBlockBg,
        // The editor hides its caret, so focus shows on the frame.
        "&:has([data-md-code-body]:focus-within)": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 2 },
      }}
    >
      <div
        css={{
          display: "flex",
          alignItems: "center",
          gap: theme.space(2),
          height: HEAD_HEIGHT,
          padding: "0 4px 0 16px",
          background: palette.codeHeadBg,
          borderBottom: `1px solid ${palette.codeBorder}`,
        }}
      >
        <span
          css={{
            flex: 1,
            minWidth: 0,
            overflow: "hidden",
            textOverflow: "ellipsis",
            whiteSpace: "nowrap",
            font: `500 12px/16px ${theme.font.body}`,
            color: palette.codeLabel,
          }}
        >
          {label}
        </span>
        <button
          type="button"
          aria-label={`Copy ${copyName.toLowerCase()}`}
          data-testid={copyTestId}
          onClick={() => void copy()}
          css={{
            display: "inline-grid",
            placeItems: "center",
            width: 28,
            height: 28,
            flex: "none",
            border: "none",
            borderRadius: 6,
            background: "transparent",
            color: palette.codeLabel,
            cursor: "pointer",
            transition: "none",
            "&:hover": { background: theme.color.rowHoverBg, color: theme.color.text },
            "&:active": { background: theme.color.rowPressBg, color: theme.color.text },
            "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: -2 },
          }}
        >
          <Copy size={14} aria-hidden />
        </button>
      </div>
      {children}
    </section>
  );
}
