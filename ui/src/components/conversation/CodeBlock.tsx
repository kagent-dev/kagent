import { lazy, Suspense, useEffect, useMemo, useState, type ComponentProps } from "react";
import type MonacoCodeViewType from "./MonacoCodeView";
import { css, useTheme } from "@emotion/react";
import type { Theme } from "@emotion/react";
import { Button, ConfigProvider, Tooltip } from "antd";
import { Check, Copy } from "lucide-react";
import { copyText } from "@/components/common/copyText";
import { useThemeMode } from "@/theme/useThemeMode";
import { resolveCodeLanguage } from "./codeLanguage";
import { markdownPalette, type MarkdownPalette } from "./markdownPalette";
import { CODE_METRICS } from "./codeMetrics";

// Monaco is large: the first code block on the page pays the import, prose-only answers never do.
// A failed import (as when the page closes mid-load) keeps the plain frame rather than crashing the route.
const MonacoCodeView = lazy(() => import("./MonacoCodeView").catch(() => ({ default: PlainCode })));

function PlainCode({ loading }: ComponentProps<typeof MonacoCodeViewType>) {
  return <>{loading}</>;
}

/**
 * A fenced code block, shown in a read-only Monaco editor sized to its content.
 *
 * Until Monaco loads, the same text sits in a plain frame of the same height, so
 * nothing moves when the editor takes over. `copyable` adds a copy button to the header.
 */
export function CodeBlock({
  code,
  fence,
  copyable = false,
  testId,
}: {
  code: string;
  fence?: string;
  copyable?: boolean;
  testId?: string;
}) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  const palette = useMemo(() => markdownPalette(theme, mode), [theme, mode]);
  const text = code.replace(/\n$/, "");
  const language = resolveCodeLanguage(fence, text);
  // Lines never wrap, so the height is known up front and the editor never resizes.
  const height = contentHeight(text);
  const fallback = (
    <pre css={fallbackStyles(theme, palette)}>
      {text}
    </pre>
  );

  return (
    <div data-md-code="" data-language={language.id} css={frameStyles(theme, palette)}>
      <div data-md-code-head="" data-copyable={copyable || undefined}>
        {language.label}
        {copyable ? <CopyButton text={text} testId={testId ? `${testId}-copy` : undefined} /> : null}
      </div>
      <div data-md-code-body="" data-testid={testId} style={{ height }}>
        <Suspense fallback={fallback}>
          <MonacoCodeView
            code={text}
            language={language.id}
            label={`${language.label} code block`}
            mode={mode}
            palette={palette}
            fontFamily={theme.font.mono}
            loading={fallback}
          />
        </Suspense>
      </div>
    </div>
  );
}

function CopyButton({ text, testId }: { text: string; testId?: string }) {
  const [copied, setCopied] = useState<"ok" | "failed">();
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(undefined), 2000);
    return () => window.clearTimeout(timer);
  }, [copied]);
  const label = copied === "ok" ? "Copied" : copied === "failed" ? "Copy failed" : "Copy code";
  return (
    <ConfigProvider wave={{ disabled: true }}>
      <Tooltip title={label}>
        <Button
          type="text"
          size="small"
          aria-label={label}
          data-testid={testId}
          icon={copied === "ok" ? <Check size={14} aria-hidden /> : <Copy size={14} aria-hidden />}
          onClick={() => void copyText(text).then((ok) => setCopied(ok ? "ok" : "failed"))}
        />
      </Tooltip>
    </ConfigProvider>
  );
}

/** The editor height: lines plus its padding. */
function contentHeight(text: string): number {
  return text.split("\n").length * CODE_METRICS.lineHeight + CODE_METRICS.padding * 2;
}

function frameStyles(theme: Theme, palette: MarkdownPalette) {
  return css`
    border: 1px solid ${palette.codeBorder};
    border-radius: ${theme.radius.md}px;
    overflow: hidden;
    background: ${palette.codeBg};
    /* The editor hides its caret, so focus shows on the frame. */
    &:has([data-md-code-body]:focus-within) {
      outline: 2px solid ${theme.color.primaryText};
      outline-offset: 2px;
    }
    & [data-md-code-head] {
      padding: 6px 16px 0;
      font: 600 11px/16px ${theme.font.mono};
      letter-spacing: 0.04em;
      color: ${palette.muted};
    }
    /* With a copy button the header is a bar, ruled off from the code. */
    & [data-md-code-head][data-copyable] {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      padding: 2px 4px 2px 16px;
      border-bottom: 1px solid ${palette.codeBorder};
    }
    & [data-md-code-head] button {
      color: ${palette.muted};
      transition: none;
    }
  `;
}

function fallbackStyles(theme: Theme, palette: MarkdownPalette) {
  return css`
    margin: 0;
    height: 100%;
    overflow: hidden;
    padding: ${CODE_METRICS.padding}px 0 0 ${CODE_METRICS.gutter}px;
    font: ${CODE_METRICS.fontSize}px / ${CODE_METRICS.lineHeight}px ${theme.font.mono};
    white-space: pre;
    color: ${palette.body};
    background: ${palette.codeBg};
  `;
}
