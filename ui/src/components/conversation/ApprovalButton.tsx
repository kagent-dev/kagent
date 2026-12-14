import type { ButtonHTMLAttributes, ReactNode, Ref } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { halfway, type ThemeMode } from "@/theme/theme";
import { useThemeMode } from "@/theme/useThemeMode";
import { mix } from "./markdownPalette";

export type ApprovalButtonKind = "primary" | "neutral" | "quiet" | "danger" | "default" | "allow" | "deny";

// region Styles

/** Rest and pressed looks per kind; hover is halfway between them. */
function looks(theme: Theme, mode: ThemeMode, kind: ApprovalButtonKind, isOn: boolean, isOff: boolean) {
  const c = theme.color;
  if (kind === "primary") return { bg: c.primary, press: c.primaryHover, border: c.primary, color: c.textOnPrimary };
  if (kind === "danger") {
    return { bg: c.dangerBg, press: `color-mix(in srgb, ${c.dangerBorder} 25%, ${c.dangerBg})`, border: c.dangerBorder, color: c.dangerText };
  }
  // A shortcut, not a choice: no edge until hovered.
  if (kind === "quiet") return { bg: "transparent", press: c.rowPressBg, border: "transparent", color: c.textMuted };
  // A solid secondary action beside a primary one.
  if (kind === "neutral") return { bg: c.border, press: c.borderStrong, border: c.borderStrong, color: c.text };
  if (kind === "default") return { bg: "transparent", press: c.rowPressBg, border: c.borderStrong, color: c.text };
  // Not chosen: a quiet solid edge and muted text, over 4.5:1.
  if (isOff) return { bg: "transparent", press: c.rowPressBg, border: c.border, color: c.textMuted };
  // The status tag's border colour, nudged toward its text for 3:1 on a row tile.
  const [tagBorder, tagText] = kind === "allow" ? [c.successBorder, c.successText] : [c.dangerBorder, c.dangerText];
  const outline = mix(tagBorder, tagText, 0.4);
  // Chosen: a solid fill with light ink, over 4.5:1. On light, Allow darkens its tag colour; Deny sits between it and the full red.
  if (isOn) {
    const fill = mode === "dark" ? tagBorder : kind === "deny" ? mix(mix(tagBorder, c.danger, 0.5), "#000000", 0.1) : mix(tagBorder, "#000000", 0.25);
    return { bg: fill, press: `color-mix(in srgb, ${fill} 80%, ${c.text})`, border: outline, color: c.textOnPrimary };
  }
  // Pending: an outline in its own colour; it tints on hover and press, so only a choice is solid.
  return { bg: "transparent", press: `color-mix(in srgb, ${outline} 25%, transparent)`, border: outline, color: tagText };
}

/** The box every approval button and outcome shares, so one can replace the other in place. */
function boxCss(theme: Theme, look: { bg: string; border: string; color: string }) {
  return {
    display: "inline-flex",
    alignItems: "center",
    gap: theme.space(1.5),
    height: 28,
    boxSizing: "border-box",
    paddingInline: theme.space(2.5),
    border: `1px solid ${look.border}`,
    borderRadius: theme.radius.sm,
    background: look.bg,
    color: look.color,
    font: "inherit",
    fontSize: 13,
    fontWeight: 500,
    lineHeight: "20px",
    whiteSpace: "nowrap",
    "& > svg": { flexShrink: 0 },
  } as const;
}

// region Component

/** A compact button for approval prompts: 28px, no transition, hover at half its pressed fill. */
export function ApprovalButton({
  kind = "default",
  isOn = false,
  isOff = false,
  icon,
  children,
  ...rest
}: {
  kind?: ApprovalButtonKind;
  /** A toggle that is currently chosen. */
  isOn?: boolean;
  /** A toggle whose other option is chosen: muted, but still clickable unless disabled. */
  isOff?: boolean;
  icon?: ReactNode;
  /** Left out for an icon-only button, which then needs an `aria-label`. */
  children?: ReactNode;
} & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children">) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  const look = looks(theme, mode, kind, isOn, isOff);
  const pressed = look.press;
  const isToggle = kind === "allow" || kind === "deny";
  return (
    <button
      type="button"
      aria-pressed={isToggle ? isOn : undefined}
      {...rest}
      css={{
        ...boxCss(theme, look),
        cursor: "pointer",
        transition: "none",
        "&:hover:not(:disabled, [aria-disabled='true'])": { background: halfway(look.bg, pressed) },
        "&:active:not(:disabled, [aria-disabled='true'])": { background: pressed },
        "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
        // A toggle keeps its look when locked; other kinds fade while disabled.
        "&:disabled, &[aria-disabled='true']": { opacity: isToggle ? 1 : 0.4, cursor: "not-allowed" },
      }}
    >
      {icon}
      {children}
    </button>
  );
}

/** A decided outcome: the chosen Allow or Deny button's look and size, not interactive. */
export function ApprovalOutcome({
  kind,
  icon,
  children,
  ref,
  ...rest
}: {
  kind: "allow" | "deny";
  icon: ReactNode;
  children: ReactNode;
  ref?: Ref<HTMLSpanElement>;
} & Record<`data-${string}`, string>) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  return (
    <span ref={ref} {...rest} css={{ ...boxCss(theme, looks(theme, mode, kind, true, false)), userSelect: "none", cursor: "default" }}>
      {icon}
      {children}
    </span>
  );
}
