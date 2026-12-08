import type { ButtonHTMLAttributes, ReactNode } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { halfway } from "@/theme/theme";

export type ApprovalButtonKind = "primary" | "danger" | "default" | "allow" | "deny";

// region Styles

/** Rest and pressed looks per kind; hover is halfway between them. */
function looks(theme: Theme, kind: ApprovalButtonKind, isOn: boolean, isOff: boolean) {
  const c = theme.color;
  if (kind === "primary") return { bg: c.primary, press: c.primaryHover, border: c.primary, color: c.textOnPrimary };
  if (kind === "danger") {
    return { bg: c.dangerBg, press: `color-mix(in srgb, ${c.dangerBorder} 25%, ${c.dangerBg})`, border: c.dangerBorder, color: c.dangerText };
  }
  // A chosen toggle is solid: the status text colour as fill, the page colour as ink.
  if (isOn && (kind === "allow" || kind === "deny")) {
    const fill = kind === "allow" ? c.successText : c.dangerText;
    return { bg: fill, press: `color-mix(in srgb, ${fill} 80%, ${c.text})`, border: fill, color: c.bg };
  }
  if (isOff) return { bg: "transparent", press: c.rowPressBg, border: c.border, color: c.textMuted };
  return { bg: "transparent", press: c.rowPressBg, border: c.borderStrong, color: c.text };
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
  children: ReactNode;
} & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children">) {
  const theme = useTheme();
  const look = looks(theme, kind, isOn, isOff);
  const pressed = look.press;
  return (
    <button
      type="button"
      aria-pressed={kind === "allow" || kind === "deny" ? isOn : undefined}
      {...rest}
      css={{
        display: "inline-flex",
        alignItems: "center",
        gap: theme.space(1.5),
        height: 28,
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
        cursor: "pointer",
        transition: "none",
        "& > svg": { flexShrink: 0 },
        "&:hover:not(:disabled)": { background: halfway(look.bg, pressed) },
        "&:active:not(:disabled)": { background: pressed },
        "&:focus-visible": { outline: `2px solid ${theme.color.borderHover}`, outlineOffset: 1 },
        // A decided choice keeps its look; the option not taken and other buttons fade.
        "&:disabled": { opacity: isOn ? 1 : 0.4, cursor: "not-allowed" },
      }}
    >
      {icon}
      {children}
    </button>
  );
}
