import type { ThemeConfig } from "antd";

/**
 * Design tokens, in one place so an app extension can override the look
 * without reaching into components. antd consumes `antdTheme`; Emotion
 * consumes `appTheme` via the ThemeProvider.
 */
/** Which of the two palettes is in force. */
export type ThemeMode = "dark" | "light";

/**
 * The two palettes.
 *
 * Both are purple-leaning rather than blue. The borders used to be `#1f2937` — a
 * slate gray whose blue reads clearly against a near-black page, so every card,
 * header and table looked outlined in navy. These are a mid gray tinted toward the
 * brand purple instead, which sits with the surfaces rather than ringing them.
 *
 * `surfaceCard` and `surfaceNav` are gradients, not flat colours: a very shallow
 * one (three or four steps of lightness) gives a panel some depth without becoming
 * a decoration in its own right. They live beside the colours because that is where
 * components look for a surface, and any of these may be a plain colour again if a
 * extension overrides it.
 */
const darkColor = {
  primary: "#6d28d9",
  primaryHover: "#5b21b6",
  /**
   * Text on a `primary` surface.
   *
   * Its own token because `text` is the foreground for the *page*, and on this theme
   * the two happen to agree — which is what hid the bug. On the light theme `text` is
   * near-black, and anything painted on the primary purple with it came out as dark on
   * dark: the conversation's own messages were the worst of it. An extension overriding `primary`
   * needs somewhere to say what goes on top of it, too.
   */
  textOnPrimary: "#f9fafb",
  bg: "#08070c",
  bgElevated: "#17151d",
  surfaceCard: "linear-gradient(180deg, #1b1824 0%, #16141d 100%)",
  surfaceNav: "linear-gradient(180deg, #1a1722 0%, #141219 100%)",
  // Separators: 1.9:1 on the page, 1.66:1 on a card.
  border: "#433c50",
  // A label cell or header strip: a neutral step over whatever surface it sits on.
  surfaceSubtle: "rgba(249, 250, 251, 0.1)",
  // An expanded row's content: sunk below its row, and darker than the row but not the page.
  surfaceRecessed: "#0f0d14",
  // Menus, popups and dialogs: a step above cards (1.2:1 on a table), ringed at 2:1 against it and 2.4:1 on a table.
  bgOverlay: "#2a2535",
  borderOverlay: "#575068",
  shadowOverlay: "0 12px 32px rgba(0, 0, 0, 0.6), 0 2px 8px rgba(0, 0, 0, 0.4)",
  text: "#f9fafb",
  // 4.8:1 on a pressed row.
  textMuted: "#a7adb9",
  success: "#22c55e",
  warning: "#f59e0b",
  // Not the value the previous design system carried for "destructive". That
  // was a dark surface meant to sit behind light text, whereas this token is
  // the foreground: it colours error text, borders and icons. Using the
  // surface value here would make a failure message almost invisible against
  // the page. A mid red is the same intent expressed for a foreground.
  danger: "#ef4444",
  /**
   * Backgrounds, borders and text for a status pill, per status.
   *
   * Stated rather than derived. antd builds a tag's three colours from the one
   * foreground token above, and its derivation assumes a light page: on this theme
   * it produced a mid-green fill under near-white text — legible, but reading as a
   * filled badge rather than the quiet pill the rest of the page uses.
   */
  successBg: "#0c2c18",
  successBorder: "#218045",
  successText: "#4ade80",
  warningBg: "#33240a",
  warningBorder: "#a95c13",
  warningText: "#fbbf24",
  dangerBg: "#3a1417",
  dangerBorder: "#be3d3d",
  dangerText: "#f87171",
  /**
   * The brand colour as *foreground* text on the page.
   *
   * `primary` is a deep purple chosen as a surface with light text on it, and read against
   * this theme's near-black page it measures 2.5:1 — the prompt library's names were the
   * only navigable text on their row and the hardest thing on the page to read. A
   * foreground needs its own value for the same reason `textOnPrimary` does: one token
   * cannot be both the fill and the ink.
   */
  primaryText: "#a78bfa",
  /**
   * Two more pill triples, for cells that classify rather than report health.
   *
   * Which sort of tool server a row is, for instance: borrowing success or warning for
   * that would say something untrue about it. antd's presets fill the gap with colours
   * derived for a light page — on this theme its `geekblue` and `purple` tags measured
   * 4.2:1 and 3.4:1, both under the 4.5 that small text needs.
   */
  infoBg: "#101c33",
  infoBorder: "#4366af",
  infoText: "#93c5fd",
  accentBg: "#1e152e",
  accentBorder: "#5b21b6",
  accentText: "#c4b5fd",
  /**
   * The border of something you can act on — an input, a select, a picker.
   *
   * `border` is for separating surfaces, and at under 2:1 against this page it is right for
   * a card's edge and too quiet for a control: a search field read as a faint smudge
   * rather than as a box to type in. Non-text contrast wants 3:1 for a component
   * boundary, which this clears.
   */
  borderStrong: "#6f6a83",
  // A hovered field's edge: a hue shift from `borderStrong`, 4.7:1 on the page.
  borderHover: "#8b5cf6",
  // Header and sidebar text and states; their surface is `surfaceNav`.
  navText: "#c2c0ca",
  navHoverText: "#f9fafb",
  // Each hover is halfway to its press: the same fill at half the strength.
  navHoverBg: "rgba(249, 250, 251, 0.08)",
  navPressBg: "rgba(249, 250, 251, 0.16)",
  navActiveBg: "rgba(139, 92, 246, 0.24)",
  navActiveHoverBg: "rgba(139, 92, 246, 0.3)",
  navActiveText: "#f9fafb",
  navActiveIcon: "#c4b5fd",
  navActivePressBg: "rgba(139, 92, 246, 0.36)",
  navMuted: "#a9a5b4",
  navFocus: "rgba(249, 250, 251, 0.6)",
  // Rows, list items and option cards: a greyed lavender, hover at half the press (1.25:1 on a resting row).
  rowHoverBg: "rgba(140, 120, 190, 0.18)",
  rowPressBg: "rgba(140, 120, 190, 0.36)",
  // A search match: 9.5:1 text on the mark, which stands out 9.8:1 from an elevated surface.
  markBg: "#c4b5fd",
  markText: "#151927",
} as const;

const lightColor: Record<keyof typeof darkColor, string> = {
  primary: "#6d28d9",
  primaryHover: "#5b21b6",
  // The same white: `primary` is a deep purple on both themes, so what reads on it
  // does not change when the page around it does.
  textOnPrimary: "#f9fafb",
  bg: "#f6f5f9",
  bgElevated: "#ffffff",
  surfaceCard: "linear-gradient(180deg, #ffffff 0%, #faf9fd 100%)",
  surfaceNav: "linear-gradient(180deg, #fbfafd 0%, #f2f0f7 100%)",
  // 1.65:1 on the page, 1.6:1 on the nav.
  border: "#c6bed3",
  surfaceSubtle: "rgba(21, 25, 39, 0.05)",
  // Sunk below its white row: a neutral grey, so it never reads as the lavender row hover.
  surfaceRecessed: "#eeeef1",
  // White on the page, so the shadow does the lifting and the ring stays quiet (1.5:1).
  bgOverlay: "#ffffff",
  borderOverlay: "#d6d0e0",
  shadowOverlay: "0 12px 32px rgba(21, 25, 39, 0.14), 0 2px 6px rgba(21, 25, 39, 0.08)",
  // The wordmark's own dark, so type and logo agree rather than nearly agreeing.
  text: "#151927",
  // 4.8:1 on a pressed row.
  textMuted: "#575163",
  success: "#15803d",
  warning: "#b45309",
  // Darker than the dark theme's red for the same reason that one is not the old
  // surface value: on white, `#ef4444` is a pale warning rather than an error.
  danger: "#dc2626",
  // Pale fill, saturated border, dark text — the same shape as the dark theme's,
  // inverted. What was there before came out muddy: antd tinted its mid-green
  // towards a light base and landed on something between the two.
  successBg: "#dcfce7",
  successBorder: "#449e65",
  successText: "#166534",
  warningBg: "#fef3c7",
  warningBorder: "#bf7e28",
  warningText: "#92400e",
  dangerBg: "#fee2e2",
  dangerBorder: "#ce6666",
  dangerText: "#991b1b",
  // On a white page the brand purple is already a readable foreground, so this is
  // `primary`. The token exists so a component need not know which theme it is on.
  primaryText: "#6d28d9",
  infoBg: "#eff6ff",
  infoBorder: "#638be8",
  infoText: "#1d4ed8",
  accentBg: "#f5f3ff",
  accentBorder: "#ddd6fe",
  accentText: "#6d28d9",
  /*
   * Same intent on a white page, where `border` sits under 2:1.
   *
   * Darkened once since: at `#9490a6` it cleared 3:1 on white by four hundredths and
   * fell to 2.85:1 on any surface a shade off it — a panel, a card, a product skin's
   * own background — which is most of the places an input is actually drawn. This
   * clears it on both with room to spare (3.5:1 on white, 3.2:1 on a near-white panel).
   */
  borderStrong: "#8a86a0",
  // 5.3:1 on the page, 5.7:1 on white.
  borderHover: "#7c3aed",
  navText: "#383b49",
  navHoverText: "#151927",
  navHoverBg: "rgba(21, 25, 39, 0.05)",
  navPressBg: "rgba(21, 25, 39, 0.1)",
  navActiveBg: "rgba(109, 40, 217, 0.11)",
  navActiveHoverBg: "rgba(109, 40, 217, 0.155)",
  navActiveText: "#5b21b6",
  navActiveIcon: "#6d28d9",
  navActivePressBg: "rgba(109, 40, 217, 0.2)",
  navMuted: "#5f5a6b",
  navFocus: "rgba(21, 25, 39, 0.55)",
  // 1.25:1 hover on a white row.
  rowHoverBg: "rgba(140, 120, 190, 0.2)",
  rowPressBg: "rgba(140, 120, 190, 0.4)",
  // 12.6:1 text on the mark.
  markBg: "#ddd6fe",
  markText: "#151927",
};

export const tokens = {
  color: darkColor,
  // Derived the way the previous design system derived them, from a 12px base:
  // the largest is the base, and the smaller two step down from it. The old
  // 4/8/12 scale made every corner tighter than the app it replaced.
  radius: { sm: 8, md: 10, lg: 12 },
  space: (n: number) => `${n * 4}px`,
  font: {
    body: '-apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif',
    mono: 'ui-monospace, SFMono-Regular, Menlo, monospace',
  },
  layout: { headerHeight: 56, sidebarWidth: 240, sidebarCollapsedWidth: 68, formWidth: 860 },
} as const;

export interface AppTheme {
  color: Record<keyof typeof tokens.color, string>;
  radius: Record<keyof typeof tokens.radius, number>;
  space: (n: number) => string;
  font: Record<keyof typeof tokens.font, string>;
  layout: Record<keyof typeof tokens.layout, number>;
}

/** The tokens for one mode. `appTheme` is the dark set, which is the default. */
export function themeFor(mode: ThemeMode): AppTheme {
  return { ...tokens, color: mode === "light" ? lightColor : darkColor };
}

export const appTheme: AppTheme = themeFor("dark");

/** A pill's edge: its border token blended halfway into its fill, so the outline stays soft (about 2:1). */
export function pillBorder(border: string, fill: string): string {
  return `color-mix(in srgb, ${border} 55%, ${fill})`;
}

/** The colour halfway between two: a hover state's fill, given its rest and pressed fills. */
export function halfway(rest: string, pressed: string): string {
  return `color-mix(in srgb, ${rest}, ${pressed})`;
}

/**
 * The component library's config for one mode.
 *
 * Surfaces are pinned rather than derived. antd tints every surface from
 * `colorBgBase`, and on a near-black page that derivation is what turned tables
 * and cards visibly navy — the design this follows had no such tint. Naming the
 * surface keeps them in the same family as the page.
 *
 * `colorBgContainer` gets the flat elevated colour and not `surfaceCard`: antd
 * puts this value straight into `background-color`, which cannot take a gradient.
 * Components that want the gradient reach for the token themselves.
 */
export function antdThemeFor(
  mode: ThemeMode,
  color: AppTheme["color"] = mode === "light" ? lightColor : darkColor,
): ThemeConfig {
  return {
    token: {
      colorPrimary: color.primary,
      colorBgBase: color.bg,
      colorTextBase: color.text,
      colorBorder: color.border,
      // antd derives these from the page colour, which put card, table and descriptions edges near 1.2:1.
      colorBorderSecondary: color.border,
      colorSplit: color.border,
      colorBorderDisabled: color.border,
      colorFillAlter: color.surfaceSubtle,
      colorSuccess: color.success,
      colorWarning: color.warning,
      colorError: color.danger,
      // The three-part surfaces antd would otherwise derive. Tag, Alert and Badge
      // all read these, so a status looks the same wherever it is shown.
      colorSuccessBg: color.successBg,
      colorSuccessBorder: color.successBorder,
      colorSuccessText: color.successText,
      colorWarningBg: color.warningBg,
      colorWarningBorder: color.warningBorder,
      colorWarningText: color.warningText,
      colorErrorBg: color.dangerBg,
      colorErrorBorder: color.dangerBorder,
      colorErrorText: color.dangerText,
      colorInfoBg: color.infoBg,
      colorInfoBorder: color.infoBorder,
      colorInfoText: color.infoText,
      // Anything the library draws as a link takes the readable purple, not the fill.
      colorLink: color.primaryText,
      colorLinkHover: color.primaryText,
      borderRadius: tokens.radius.md,
      fontFamily: tokens.font.body,
      colorBgContainer: color.bgElevated,
      // Floating surfaces: menus, popups, pickers, dialogs and notices. The ring rides in the shadow so nothing shifts.
      colorBgElevated: color.bgOverlay,
      boxShadow: overlayShadow(color),
      boxShadowSecondary: overlayShadow(color),
    },
    components: {
      Layout: {
        headerBg: color.bgElevated,
        bodyBg: color.bg,
        siderBg: color.bgElevated,
      },
      Table: {
        headerBg: color.bgElevated,
        // Pressed is `rowPressBg`, in GlobalStyles.
        rowHoverBg: color.rowHoverBg,
        // The "No … found" line, which antd paints in its disabled grey (about 1.9:1).
        colorTextDisabled: color.textMuted,
      },
      // Empty states in selects, lists and panels: muted, but readable.
      Empty: { colorTextDescription: color.textMuted },
      // A plain tag takes the data pill's fill; antd's vanished on the light page.
      Tag: { defaultBg: `${color.text}14` },
      // Menu and option rows hover with the row tint; pressed is `rowPressBg`, in GlobalStyles.
      Dropdown: { controlItemBgHover: color.rowHoverBg },
      /*
       * Inputs, selects and pickers: a stronger edge and a legible placeholder.
       *
       * antd derives both from the shared border and text tokens, which are tuned for
       * surfaces and prose. Measured before this: a control border at 1.35:1 on the dark
       * theme and 1.4:1 on the light one, and placeholder text at a quarter opacity —
       * about 2.2:1. The border is a component boundary (3:1) and the placeholder is text
       * somebody has to read to know what the field is for.
       */
      // Focus lands on the field's frame: a readable purple edge and a soft ring, in both themes.
      Input: {
        colorBorder: color.borderStrong,
        colorTextPlaceholder: color.textMuted,
        ...fieldStates(color),
      },
      Select: {
        colorBorder: color.borderStrong,
        colorTextPlaceholder: color.textMuted,
        hoverBorderColor: color.borderHover,
        activeBorderColor: color.primaryText,
        activeOutlineColor: `${color.primary}40`,
        // Tag and multiple-mode values, drawn as data pills (see DataPill).
        multipleItemBg: `${color.text}14`,
        multipleItemBorderColor: color.borderStrong,
        /*
         * The chevron, which antd paints from its quaternary text token — a quarter
         * opacity, measured at 2.2:1. It is the only mark saying the control opens, so it
         * was the least visible part of the thing a reader is looking for.
         */
        colorTextQuaternary: color.textMuted,
        optionActiveBg: color.rowHoverBg,
      },
      DatePicker: {
        colorBorder: color.borderStrong,
        colorTextPlaceholder: color.textMuted,
        ...fieldStates(color),
      },
      InputNumber: {
        colorBorder: color.borderStrong,
        colorTextPlaceholder: color.textMuted,
        ...fieldStates(color),
      },
      /*
       * The segmented control, which on the dark theme had no visible edge anywhere.
       *
       * Measured rather than looked at: the track sat at 1.00:1 against the page — the
       * same colour — and the selected pill at 1.12:1 against the track, behind an
       * elevation shadow antd paints at one percent white. So nothing said "toggle" and
       * nothing but a slightly brighter label said which half was chosen. The light
       * theme escapes it because its pill is white with a dark shadow under it, so the
       * edge below is dark-only.
       *
       * Fixed with an edge rather than a fill, the way the inputs above are. A fill
       * cannot carry it at this end of the range: the page is near-black, so reaching
       * 3:1 on luminance alone takes a mid-grey pill that reads as disabled. A
       * one-pixel `borderStrong` ring measures 3.9:1 against the page and is the same
       * boundary every other control in the app is outlined with, which leaves the two
       * fills with only the pill's shape to carry.
       */
      // Dark takes the tabs' hover and press fills: antd's hover matched the selected pill there.
      Segmented: {
        itemColor: color.navText,
        itemHoverColor: color.navHoverText,
        itemSelectedColor: color.text,
        ...(mode === "dark"
          ? {
              trackBg: color.bgElevated,
              itemSelectedBg: color.border,
              itemHoverBg: color.navHoverBg,
              itemActiveBg: color.navPressBg,
              boxShadowTertiary: `0 0 0 1px ${color.borderStrong}`,
            }
          : {}),
      },
      // An empty box is a control boundary, so it takes the 3:1 field edge, disabled included.
      Checkbox: { colorBorder: color.borderStrong },
      Radio: {
        colorBorder: color.borderStrong,
        /*
         * The selected option's label and border are the brand colour used as ink, and
         * antd takes that from `colorPrimary` — which is the fill. On the dark theme the
         * agent type toggle's chosen half measured 2.2:1 against the page while the
         * unchosen half sat at 13:1, so the option that was *not* selected was the one you
         * could read. Pointed at `primaryText` for the same reason the prompt links are.
         */
        colorPrimary: color.primaryText,
        colorPrimaryHover: color.primaryText,
      },
      /*
       * The selected tab, in ink rather than in fill.
       *
       * antd colours a selected tab and its ink bar from `colorPrimary`, which is the
       * deep purple chosen as a *background* with light text on it. On the dark theme
       * that measured 2.37:1 against the page while the unselected tabs sat at 19:1 —
       * so the tab you were not on was the one you could read, which is the same
       * mistake recorded against the segmented control above and the prompt links.
       */
      // Hover and press are neutral (ink plus a fill from GlobalStyles), so only the selected tab is purple.
      // Padding holds the fill inside the tab; the label gap stays 32px.
      Tabs: {
        itemColor: color.navText,
        itemHoverColor: color.navHoverText,
        itemActiveColor: color.navHoverText,
        itemSelectedColor: color.primaryText,
        inkBarColor: color.primaryText,
        horizontalItemPadding: "12px 12px 11px",
        horizontalItemGutter: 8,
      },
      // The rail's states, all instant: motion tokens are zeroed for the menu only.
      Menu: {
        itemBg: "transparent",
        subMenuItemBg: "transparent",
        // Extension menus may still pass theme="dark"; give them the same rows.
        darkItemBg: "transparent",
        darkSubMenuItemBg: "transparent",
        darkItemColor: color.navText,
        darkItemHoverColor: color.navHoverText,
        darkItemHoverBg: color.navHoverBg,
        darkItemSelectedBg: color.navActiveBg,
        darkItemSelectedColor: color.navActiveText,
        darkPopupBg: color.bgOverlay,
        itemColor: color.navText,
        itemHoverColor: color.navHoverText,
        itemHoverBg: color.navHoverBg,
        itemActiveBg: color.navPressBg,
        itemSelectedBg: color.navActiveBg,
        itemSelectedColor: color.navActiveText,
        itemHeight: 40,
        itemMarginInline: 8,
        itemMarginBlock: 2,
        itemBorderRadius: tokens.radius.md,
        iconSize: 16,
        iconMarginInlineEnd: 10,
        fontSize: 14,
        activeBarBorderWidth: 0,
        motionDurationFast: "0s",
        motionDurationMid: "0s",
        motionDurationSlow: "0s",
      },
    },
  };
}

/** A floating surface's 1px ring plus its drop shadow, as one box-shadow. */
export function overlayShadow(color: Record<keyof typeof darkColor, string>): string {
  return `0 0 0 1px ${color.borderOverlay}, ${color.shadowOverlay}`;
}

/**
 * Hover and focus for text-entry controls. Hover turns the border `borderHover`
 * violet; focus uses `primaryText` plus a ring (6.6:1, 7.1:1).
 */
function fieldStates(color: Record<keyof typeof darkColor, string>) {
  return {
    hoverBorderColor: color.borderHover,
    activeBorderColor: color.primaryText,
    activeShadow: `0 0 0 3px ${color.primary}40`,
  };
}

export const antdTheme: ThemeConfig = antdThemeFor("dark");

declare module "@emotion/react" {
  // Emotion's Theme is intentionally empty; this widens it to our tokens so
  // styled components get autocomplete on `props.theme`. Declaration merging
  // needs an interface here, so the empty body is load-bearing.
  // eslint-disable-next-line @typescript-eslint/no-empty-object-type
  export interface Theme extends AppTheme {}
}
