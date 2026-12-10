import { useMemo } from "react";
import { useTheme, type Theme } from "@emotion/react";
import type { ThemeMode } from "@/theme/theme";
import { useThemeMode } from "@/theme/useThemeMode";

const RGB_HEX = /^#[0-9a-f]{6}$/i;

/** `#rrggbb` or `#rrggbbaa`: the only colour forms Monaco's theme accepts. */
export const isHexColor = (value: string) => /^#[0-9a-f]{6}([0-9a-f]{2})?$/i.test(value);

/** `a` blended toward `b` by `amount` (0–1), as `#rrggbb`; `a` unchanged if either isn't `#rrggbb`. */
export function mix(a: string, b: string, amount: number): string {
  if (!RGB_HEX.test(a) || !RGB_HEX.test(b)) return a;
  const channels = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
  const [x, y] = [channels(a), channels(b)];
  return `#${x.map((v, i) => Math.round(v + (y[i] - v) * amount).toString(16).padStart(2, "0")).join("")}`;
}

/** Colours for rendered markdown and its code blocks, derived from the app theme. */
export interface MarkdownPalette {
  heading: string;
  body: string;
  muted: string;
  link: string;
  rule: string;
  quoteBg: string;
  quoteBar: string;
  quoteText: string;
  tableHeadBg: string;
  tableRule: string;
  /** A raised surface for nested tool rows and their payloads: a clear step off both the page and a card. */
  codeBg: string;
  /** A code frame's hairline edge and header divider. */
  codeBorder: string;
  /** A code frame's body. */
  codeBlockBg: string;
  /** A code frame's header strip and its label. */
  codeHeadBg: string;
  codeLabel: string;
  /** A pressable row on `codeBg`; hover is halfway. Kept close so muted and status text stay 4.5:1. */
  codeHoverBg: string;
  codePressBg: string;
  inlineCodeBg: string;
  syntax: SyntaxColors;
}

export interface SyntaxColors {
  keyword: string;
  key: string;
  string: string;
  number: string;
  comment: string;
  variable: string;
  punctuation: string;
}

/** Lavender: brand-tinted quotes and tables; code frames sit under a quiet hairline. */
export function markdownPalette(theme: Theme, mode: ThemeMode): MarkdownPalette {
  const { color } = theme;
  const surface = color.bgElevated;
  // Light tiles take the page's lavender tint rather than a flat grey.
  const codeBg = mode === "dark" ? mix(surface, color.text, 0.08) : color.bg;
  const codePressBg = mix(codeBg, color.text, mode === "dark" ? 0.05 : 0.08);
  // A code frame: white (light) or near-black (dark) body under a quiet hairline and a header a step off it.
  const toText = (amount: number) => mix(color.bg, color.text, amount);
  const frame =
    mode === "dark"
      ? { codeBlockBg: mix(color.bg, "#000000", 0.5), codeHeadBg: toText(0.035), codeBorder: toText(0.15), codeLabel: toText(0.62) }
      : { codeBlockBg: "#ffffff", codeHeadBg: mix("#ffffff", color.bg, 0.6), codeBorder: mix(color.border, color.bg, 0.35), codeLabel: color.textMuted };
  const code = { codeBg, ...frame, codeHoverBg: mix(codeBg, codePressBg, 0.5), codePressBg };
  if (mode === "dark") {
    return {
      heading: color.text,
      body: mix(color.text, surface, 0.12),
      muted: mix(mix(color.text, surface, 0.38), color.primaryText, 0.12),
      link: color.primaryText,
      rule: mix(surface, color.primaryText, 0.28),
      quoteBg: mix(surface, color.primaryText, 0.09),
      quoteBar: color.primaryText,
      quoteText: mix(color.text, surface, 0.16),
      tableHeadBg: mix(surface, color.primaryText, 0.07),
      tableRule: mix(surface, color.text, 0.12),
      ...code,
      inlineCodeBg: mix(surface, color.text, 0.09),
      syntax: {
        keyword: "#c4b5fd",
        key: "#93c5fd",
        string: "#86efac",
        number: "#fcd34d",
        comment: "#9d98ab",
        variable: "#f0abfc",
        punctuation: "#b9b6c4",
      },
    };
  }
  return {
    heading: color.text,
    body: color.text,
    muted: color.textMuted,
    link: color.primaryText,
    rule: color.border,
    quoteBg: color.accentBg,
    quoteBar: color.primary,
    quoteText: mix(color.text, surface, 0.12),
    tableHeadBg: mix(surface, color.primary, 0.04),
    tableRule: color.border,
    ...code,
    inlineCodeBg: mix(surface, color.primary, 0.06),
    syntax: {
      keyword: "#6d28d9",
      key: "#1d4ed8",
      string: "#15703a",
      number: "#a14a06",
      comment: "#5f596b",
      variable: "#9d1b8f",
      punctuation: "#57536a",
    },
  };
}

/** A nested row's raised tile: the code surface's colour under a subtle ring, with its hover and press fills. */
export function useNestedTile() {
  const theme = useTheme();
  const { mode } = useThemeMode();
  return useMemo(() => {
    const palette = markdownPalette(theme, mode);
    return {
      rest: { borderRadius: theme.radius.sm, background: palette.codeBg, boxShadow: `inset 0 0 0 1px ${theme.color.border}` },
      hoverBg: palette.codeHoverBg,
      pressBg: palette.codePressBg,
      // A step down from the tile, for its open details, so the clickable head stands out.
      detailsBg: mix(palette.codeBg, theme.color.bgElevated, 0.6),
    };
  }, [theme, mode]);
}
