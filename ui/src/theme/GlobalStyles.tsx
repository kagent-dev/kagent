import { Global, css, keyframes, useTheme } from "@emotion/react";
import { dataPillLook } from "@/components/form/dataPillLook";
import { overlayShadow, pillBorder } from "./theme";


// antd's own "down" icon, as a mask so it takes the theme colour.
const CHEVRON_MASK = `url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='64 64 896 896'%3E%3Cpath d='M884 256h-75c-5.1 0-9.9 2.5-12.9 6.6L512 654.2 227.9 262.6c-3-4.1-7.8-6.6-12.9-6.6h-75c-6.5 0-10.3 7.4-6.5 12.7l352.6 486.1c12.8 17.6 39 17.6 51.7 0l352.6-486.1c3.9-5.3.1-12.7-6.4-12.7z'/%3E%3C/svg%3E") center / contain no-repeat`;
// A heavier right-pointing chevron for table rows, which turns down when the row opens.
const ROW_CHEVRON_MASK = `url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2.25' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m9 18 6-6-6-6'/%3E%3C/svg%3E") center / 16px no-repeat`;

// An expanded row's opening: from nothing to its natural size, which `interpolate-size` allows.
const rowCellOpen = keyframes({ from: { paddingBlock: 0 } });
const rowContentOpen = keyframes({ from: { height: 0, opacity: 0 } });

export function GlobalStyles() {
  const theme = useTheme();
  const pill = dataPillLook(theme);
  const c = theme.color;
  // Status tags wear the theme's pill triples: antd's filled variant has no border and inks with the mid foreground.
  const statusTag = (status: string, bg: string, border: string, text: string) => `
    .ant-tag.ant-tag.ant-tag-${status}:not(.ant-tag-disabled):not(.ant-tag-solid) {
      background-color: ${bg};
      border: 1px solid ${pillBorder(border, bg)};
      color: ${text};
    }`;
  return (
    <Global
      styles={css`
        *,
        *::before,
        *::after {
          box-sizing: border-box;
        }
        html,
        body,
        #root {
          height: 100%;
          margin: 0;
        }
        body {
          background: ${theme.color.bg};
          color: ${theme.color.text};
          font-family: ${theme.font.body};
          -webkit-font-smoothing: antialiased;
        }
        a {
          color: inherit;
          text-decoration: none;
        }
        /*
         * antd's 1.57 line-height seats a label's glyphs below the icon's centre.
         * A button is a fixed-height flex row, so a one-em line box centres both.
         */
        .ant-btn {
          line-height: 1;
        }
        /* AutoComplete ships with no suffix, so it gets the same chevron as Select. */
        .ant-select-auto-complete::after {
          content: "";
          flex: none;
          align-self: center;
          width: 12px;
          height: 12px;
          margin-inline-start: 4px;
          background-color: ${theme.color.textMuted};
          mask: ${CHEVRON_MASK};
          -webkit-mask: ${CHEVRON_MASK};
          pointer-events: none;
        }
        /* A closed searchable select still reads as a dropdown; the text cursor appears once it opens. */
        .ant-select-single.ant-select-show-search:not(.ant-select-auto-complete):not(.ant-select-open):not(.ant-select-disabled),
        .ant-select-single.ant-select-show-search:not(.ant-select-auto-complete):not(.ant-select-open):not(.ant-select-disabled) input {
          cursor: pointer;
        }
        /* Tag and multiple-mode values render as data pills. */
        .ant-select-multiple .ant-select-selection-item {
          border-radius: ${pill.borderRadius}px;
          font-family: ${pill.fontFamily};
          font-size: ${pill.fontSize}px;
        }
        .ant-select-multiple .ant-select-selection-item-remove {
          border-radius: 2px;
          color: ${theme.color.textMuted};
        }
        .ant-select-multiple .ant-select-selection-item-remove:hover {
          background: ${theme.color.text}29;
          color: ${theme.color.text};
        }
        .ant-select-multiple .ant-select-selection-item-remove:active {
          background: ${theme.color.text}3d;
          color: ${theme.color.text};
        }
        /*
         * The surfaces, given a very shallow gradient.
         *
         * Here rather than on each component because these are the component
         * library's own elements — a card's background is drawn by antd, and antd
         * takes a colour rather than a gradient for it. Three or four steps of
         * lightness is the whole effect: enough that a panel reads as sitting on
         * the page rather than cut out of it, and not enough to notice as an
         * effect.
         */
        .ant-card,
        .ant-layout-header {
          background: ${theme.color.surfaceCard};
        }
        .ant-layout-header {
          background: ${theme.color.surfaceNav};
        }
        /* Popovers and popconfirms take the overlay ring and shadow; antd gives them neither token. */
        .ant-popover .ant-popover-container {
          box-shadow: ${overlayShadow(c)};
        }

        ${statusTag("success", c.successBg, c.successBorder, c.successText)}
        ${statusTag("processing", c.infoBg, c.infoBorder, c.infoText)}
        ${statusTag("warning", c.warningBg, c.warningBorder, c.warningText)}
        ${statusTag("error", c.dangerBg, c.dangerBorder, c.dangerText)}
        ${statusTag("default", c.bg, c.borderStrong, c.textMuted)}
        /* Pills are labels, not text to copy: a drag or double-click shouldn't highlight them. */
        .ant-tag {
          user-select: none;
        }

        /*
         * Table rows are not assumed interactive. Hover treatment and pointer cursor
         * are opt-in via the clickable-table-row class so static data tables do not imply
         * a click target.
         *
         * Matched on the cell class antd paints the hover from rather than on a hovered
         * row's cells, which is what this rule used to say. A virtual table has no table
         * markup at all — its body is divs — so the old tr/td selector could not reach
         * one, and the substrate page's actors and workers went on lighting up under the
         * pointer while every other static table had stopped. The class is on the cells
         * of both bodies, so one rule covers both.
         *
         * Selected rows need no exception of their own. The one table in the app with
         * row selection is the conversations list, where a row is selectable exactly
         * when it is openable — an unopenable row gets a disabled checkbox — so every
         * row that can be selected already carries clickable-table-row, and this rule
         * has passed it by before selection is reached.
         */
        .ant-table-wrapper
          .ant-table-tbody
          .ant-table-row:not(.clickable-table-row)
          > .ant-table-cell-row-hover {
          background: inherit;
        }

        /* Written against the cell class for the same reason as the rule above: a
           virtual body has no table cell for a tr/td selector to find. */
        .ant-table-wrapper
          .ant-table-tbody
          .ant-table-row.clickable-table-row
          > .ant-table-cell {
          cursor: pointer;
        }
        /* Clicks here open, expand or sort; a double-click should not select text. */
        .ant-table-wrapper .ant-table-tbody .ant-table-row.clickable-table-row > .ant-table-cell,
        .ant-table-wrapper .ant-table-thead > tr > th {
          user-select: none;
        }

        /* Pressed rows, menu items and options: the row tint at twice the hover's strength.
           A row is not pressed while one of its own controls is. */
        .ant-table-wrapper
          .ant-table-tbody
          .ant-table-row.clickable-table-row:not(.link-table-row):active:not(:has(
            button:not(.ant-table-row-expand-icon):active,
            [role="button"]:active,
            a:active,
            .ant-table-selection-column:active
          ))
          > .ant-table-cell,
        .ant-table-wrapper
          .ant-table-tbody
          .ant-table-row.link-table-row:active:not(:has(
            button:active,
            [role="button"]:active,
            a:not([data-row-link]):active,
            .ant-table-selection-column:active
          ))
          > .ant-table-cell,
        .ant-dropdown-menu-item:not(.ant-dropdown-menu-item-disabled):not(.ant-dropdown-menu-item-danger):active,
        .ant-select-item-option:not(.ant-select-item-option-disabled):not(.ant-select-item-option-selected):active {
          background: ${c.rowPressBg};
        }
        .ant-table-wrapper .ant-table-tbody .ant-table-row.clickable-table-row > .ant-table-cell,
        .ant-dropdown-menu-item,
        .ant-select-item-option {
          transition: none;
        }

        /* The whole expand cell toggles its row, so the icon is a bare chevron showing
           state, not a button: it points down once the row opens and darkens with the row. */
        .ant-table-wrapper .ant-table-row-expand-icon,
        .ant-table-wrapper .ant-table-row-expand-icon:hover,
        .ant-table-wrapper .ant-table-row-expand-icon:active,
        .ant-table-wrapper .ant-table-row-expand-icon:focus {
          width: 20px;
          height: 20px;
          cursor: pointer;
          border-color: transparent;
          background: transparent;
          box-shadow: none;
          outline: none;
          color: ${c.textMuted};
          transition: none;
        }
        .ant-table-wrapper .ant-table-row-expand-icon:focus-visible {
          outline: 2px solid ${c.primaryText};
          outline-offset: 1px;
        }
        .ant-table-wrapper .ant-table-row-expand-icon::after {
          display: none;
        }
        .ant-table-wrapper .ant-table-row-expand-icon::before {
          inset: 0;
          width: auto;
          height: auto;
          background: currentColor;
          mask: ${ROW_CHEVRON_MASK};
          -webkit-mask: ${ROW_CHEVRON_MASK};
          transform: none;
          transition: transform 120ms ease-out;
        }
        .ant-table-wrapper .ant-table-row-expand-icon-expanded::before {
          transform: rotate(90deg);
        }
        /* Sort arrows sit beside their title, not pushed to the column's far edge. */
        .ant-table-wrapper .ant-table-column-sorters {
          justify-content: flex-start;
          gap: ${theme.space(2)};
        }
        .ant-table-wrapper .ant-table-column-sorters > .ant-table-column-title {
          flex: 0 1 auto;
        }
        /* No column dividers in headers: a hovered column's tint already marks it, and antd's
           short divider looked broken against that tint. !important beats antd's long :not() chain. */
        .ant-table-wrapper .ant-table-thead > tr > th::before {
          display: none !important;
        }
        /* An expanded row's content sits a level below its row. */
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row > .ant-table-cell,
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row:hover > .ant-table-cell {
          background: ${c.surfaceRecessed};
          box-shadow: inset 0 8px 8px -8px rgba(21, 25, 39, 0.16);
        }
        /* Every expanded row slides open and shut over 100ms. antd hides a closed row with an inline
           display: none; the discrete display transition keeps it on screen while it shrinks. */
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row {
          opacity: 1;
          transition: opacity 100ms ease-out, display 100ms allow-discrete;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row > td {
          interpolate-size: allow-keywords;
          transition: padding-block 100ms ease-out;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row > td > * {
          height: auto;
          overflow-x: visible;
          overflow-y: clip;
          transition: height 100ms ease-out;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row[style*="display: none"] {
          opacity: 0;
          transition-timing-function: ease-in;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row[style*="display: none"] > td {
          padding-block: 0;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row[style*="display: none"] > td > * {
          height: 0;
        }
        /* Opening is a keyframe animation: it restarts each time antd shows the row again. */
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row:not([style*="display: none"]) > td {
          animation: ${rowCellOpen} 100ms ease-out;
        }
        .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row:not([style*="display: none"]) > td > * {
          animation: ${rowContentOpen} 100ms ease-out;
        }
        .ant-table-wrapper .ant-table-row:hover .ant-table-row-expand-icon {
          color: ${c.text};
        }
        @media (prefers-reduced-motion: reduce) {
          .ant-table-wrapper .ant-table-row-expand-icon::before,
          .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row,
          .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row > td,
          .ant-table-wrapper .ant-table-tbody > tr.ant-table-expanded-row > td > * {
            transition: none;
            animation: none;
          }
        }

        /* Focus shows on the field's frame (antd's border and glow), never as a browser ring on the bare input inside it. */
        .ant-input-affix-wrapper input:focus,
        .ant-input-number input:focus,
        .ant-input-number-affix-wrapper input:focus,
        .ant-input-textarea-affix-wrapper textarea:focus,
        .ant-select input:focus,
        .ant-picker input:focus,
        .ant-input-outlined:focus,
        .ant-input-filled:focus {
          outline: none;
        }

        /* Tabs and segmented options: instant hover and press fills, drawn behind the label so nothing moves. */
        .ant-tabs:not(.ant-tabs-card) > .ant-tabs-nav .ant-tabs-tab {
          isolation: isolate;
        }
        .ant-tabs:not(.ant-tabs-card) > .ant-tabs-nav .ant-tabs-tab::before {
          content: "";
          position: absolute;
          /* Square at the foot, so the fill sits flat on the tab line. */
          inset: 6px 0 0;
          z-index: -1;
          border-radius: ${theme.radius.sm}px ${theme.radius.sm}px 0 0;
          pointer-events: none;
        }
        .ant-tabs:not(.ant-tabs-card) > .ant-tabs-nav .ant-tabs-tab:not(.ant-tabs-tab-disabled):hover::before {
          background: ${c.navHoverBg};
        }
        .ant-tabs:not(.ant-tabs-card) > .ant-tabs-nav .ant-tabs-tab:not(.ant-tabs-tab-disabled):active::before {
          background: ${c.navPressBg};
        }
        .ant-tabs > .ant-tabs-nav .ant-tabs-tab,
        .ant-tabs > .ant-tabs-nav .ant-tabs-tab-btn,
        .ant-segmented .ant-segmented-item,
        .ant-segmented .ant-segmented-item::after {
          transition: none;
        }

        /* Modals fade in place: antd's zoom grows them from the click point, so they slid across the page. */
        @keyframes kagentModalFadeIn {
          from {
            opacity: 0;
          }
          to {
            opacity: 1;
          }
        }
        @keyframes kagentModalFadeOut {
          from {
            opacity: 1;
          }
          to {
            opacity: 0;
          }
        }
        .ant-modal-root .ant-modal.ant-zoom-enter,
        .ant-modal-root .ant-modal.ant-zoom-appear,
        .ant-modal-root .ant-modal.ant-zoom-leave,
        .ant-modal-root .ant-fade-enter,
        .ant-modal-root .ant-fade-appear,
        .ant-modal-root .ant-fade-leave {
          animation-duration: 120ms;
          animation-timing-function: ease-out;
        }
        .ant-modal-root .ant-modal.ant-zoom-enter.ant-zoom-enter-active,
        .ant-modal-root .ant-modal.ant-zoom-appear.ant-zoom-appear-active {
          animation-name: kagentModalFadeIn;
        }
        .ant-modal-root .ant-modal.ant-zoom-leave.ant-zoom-leave-active {
          animation-name: kagentModalFadeOut;
        }
      `}
    />
  );
}
