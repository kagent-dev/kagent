import { lazy, Suspense, useMemo, type ComponentProps } from "react";
import type MonacoCodeViewType from "./MonacoCodeView";
import { css, useTheme } from "@emotion/react";
import type { Theme } from "@emotion/react";
import { useThemeMode } from "@/theme/useThemeMode";
import { resolveCodeLanguage } from "./codeLanguage";
import { markdownPalette, type MarkdownPalette } from "./markdownPalette";
import { CODE_METRICS } from "./codeMetrics";
import { CodeFrame } from "./CodeFrame";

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
 * nothing moves when the editor takes over.
 */
export function CodeBlock({
  code,
  fence,
  testId,
}: {
  code: string;
  fence?: string;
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
    <CodeFrame data-md-code="" data-language={language.id} label={language.label} copyName="Code" copyTestId={testId && `${testId}-copy`} text={text}>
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
    </CodeFrame>
  );
}

/** The editor height: lines plus its padding. */
function contentHeight(text: string): number {
  return text.split("\n").length * CODE_METRICS.lineHeight + CODE_METRICS.padding * 2;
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
    background: ${palette.codeBlockBg};
  `;
}
