import { useEffect, useId, useState } from "react";
import { Button, Modal, Tooltip } from "antd";
import { useTheme, type Theme } from "@emotion/react";
import { Eraser, Lock, RotateCcw } from "lucide-react";
import {
  bindingOf,
  bindingProblem,
  FIXED_SHORTCUTS,
  formatBinding,
  keysOf,
  resetAllBindings,
  sameBinding,
  setBinding,
  SHORTCUT_IDS,
  SHORTCUTS,
  useShortcutBindings,
  type Binding,
  type ShortcutId,
} from "./shortcuts";

// region Styles

const ROW_HEIGHT = 52;
// One column template for every card, so keys and controls line up down the dialog.
const COLUMNS = "minmax(0, 1fr) 10rem 8.5rem";

// Hover is the press at half strength, with no transition.
const quietButton = (theme: Theme) => ({
  "&.ant-btn": { transition: "none", color: theme.color.textMuted },
  "&.ant-btn:not(:disabled):hover": { background: theme.color.navHoverBg, color: theme.color.text },
  "&.ant-btn:not(:disabled):active": { background: theme.color.navPressBg, color: theme.color.text },
});

// region Helpers

type Row = { key: string; label: string; binding: Binding | null; id?: ShortcutId };

const GROUPS = ["Message box", "Dictation", "Conversation"];

/** A group's rows: fixed keys first, except Stop dictation, which follows the toggle it ends. */
function rowsOf(group: string, bindings: Record<ShortcutId, Binding | null>): Row[] {
  const fixed = FIXED_SHORTCUTS.filter((f) => f.group === group).map((f) => ({
    key: f.label,
    label: f.label,
    binding: f.binding,
  }));
  const configurable = SHORTCUT_IDS.filter((id) => SHORTCUTS[id].group === group).map((id) => ({
    key: id,
    id,
    label: SHORTCUTS[id].label,
    binding: bindings[id],
  }));
  return group === "Dictation" ? [...configurable, ...fixed] : [...fixed, ...configurable];
}

const lower = (label: string) => label.charAt(0).toLowerCase() + label.slice(1);

// region Component

/** Lists every chat shortcut, and lets each configurable one be changed, cleared or reset. */
export function ShortcutsDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const theme = useTheme();
  const bindings = useShortcutBindings();
  const headingId = useId();
  const [listening, setListening] = useState<ShortcutId>();
  const [notice, setNotice] = useState<{ id: ShortcutId; text: string; error?: boolean }>();
  const anyCustom = SHORTCUT_IDS.some((id) => !sameBinding(bindings[id], SHORTCUTS[id].binding));

  function close() {
    setListening(undefined);
    setNotice(undefined);
    onClose();
  }

  // Closed from outside (a route change), it drops what it was doing.
  if (!open && (listening || notice)) {
    setListening(undefined);
    setNotice(undefined);
  }

  // While listening, the next key or combo anywhere is the new binding; Escape or a click outside the row cancels.
  useEffect(() => {
    if (!open || !listening) return;
    const cancel = () => {
      setListening(undefined);
      setNotice(undefined);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      event.preventDefault();
      event.stopPropagation();
      if (event.key === "Escape") return cancel();
      const binding = bindingOf(event);
      if (!binding) return;
      const problem = bindingProblem(listening, binding, bindings);
      if (problem) return setNotice({ id: listening, text: problem, error: true });
      setBinding(listening, binding);
      setNotice({ id: listening, text: `Set to ${formatBinding(binding)}` });
      setListening(undefined);
    };
    const onPointerDown = (event: PointerEvent) => {
      if (!(event.target instanceof Element && event.target.closest(`[data-shortcut-row="${listening}"]`))) cancel();
    };
    window.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("pointerdown", onPointerDown, true);
    return () => {
      window.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("pointerdown", onPointerDown, true);
    };
  }, [open, listening, bindings]);

  function act(id: ShortcutId, binding: Binding | null | undefined, text: string) {
    setListening(undefined);
    setBinding(id, binding);
    setNotice({ id, text });
  }

  const chip = (key: string) => (
    <kbd
      key={key}
      css={{
        minWidth: 24,
        height: 24,
        padding: `0 ${theme.space(1.5)}`,
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        borderRadius: 6,
        border: `1px solid ${theme.color.border}`,
        borderBottomWidth: 2,
        background: theme.color.surfaceRecessed,
        color: theme.color.text,
        fontFamily: theme.font.body,
        fontSize: 12,
        fontWeight: 600,
        lineHeight: 1,
      }}
    >
      {key}
    </kbd>
  );

  return (
    <Modal
      open={open}
      onCancel={close}
      title="Keyboard shortcuts"
      width={680}
      // No open animation, and Escape belongs to the capture while it listens.
      transitionName=""
      maskTransitionName=""
      keyboard={!listening}
      footer={
        <>
          <Button
            disabled={!anyCustom}
            data-testid="shortcuts-reset-all"
            onClick={() => {
              resetAllBindings();
              setListening(undefined);
              setNotice(undefined);
            }}
          >
            Reset all
          </Button>
          <Button type="primary" data-testid="shortcuts-done" onClick={close}>
            Done
          </Button>
        </>
      }
    >
      <div data-testid="shortcuts-dialog" css={{ display: "grid", gap: theme.space(3) }}>
        <p css={{ margin: 0, color: theme.color.textMuted }}>Click Change, then press the new keys. Esc cancels.</p>
        {GROUPS.map((group, index) => (
          <section
            key={group}
            aria-labelledby={`${headingId}-${index}`}
            css={{
              border: `1px solid ${theme.color.border}`,
              borderRadius: theme.radius.md,
              overflow: "hidden",
            }}
          >
            <h3
              id={`${headingId}-${index}`}
              css={{
                margin: 0,
                padding: `${theme.space(2)} ${theme.space(3)}`,
                fontSize: 13,
                fontWeight: 600,
                color: theme.color.text,
                background: theme.color.surfaceSubtle,
                borderBottom: `1px solid ${theme.color.border}`,
              }}
            >
              {group}
            </h3>
            <ul css={{ listStyle: "none", margin: 0, padding: 0 }}>
              {rowsOf(group, bindings).map(({ key, label, binding, id }) => {
                const custom = !!id && !sameBinding(binding, SHORTCUTS[id].binding);
                const isListening = !!id && listening === id;
                const rowNotice = id && notice?.id === id ? notice : undefined;
                const name = lower(label);
                return (
                  <li
                    key={key}
                    data-testid={`shortcut-row-${key}`}
                    data-shortcut-row={key}
                    data-custom={custom}
                    css={{
                      height: ROW_HEIGHT,
                      display: "grid",
                      gridTemplateColumns: COLUMNS,
                      alignItems: "center",
                      gap: theme.space(3),
                      paddingInline: theme.space(3),
                      background: custom ? theme.color.accentBg : undefined,
                      "&:not(:first-of-type)": { borderTop: `1px solid ${theme.color.border}` },
                    }}
                  >
                    <div css={{ minWidth: 0, display: "grid" }}>
                      <span css={{ display: "flex", alignItems: "center", gap: theme.space(2), minWidth: 0 }}>
                        <span css={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{label}</span>
                        {custom ? (
                          <span
                            data-testid="shortcut-custom-tag"
                            css={{
                              flex: "none",
                              padding: "0 6px",
                              borderRadius: 4,
                              fontSize: 11,
                              fontWeight: 600,
                              lineHeight: "18px",
                              color: theme.color.accentText,
                              border: `1px solid ${theme.color.accentBorder}`,
                            }}
                          >
                            Custom
                          </span>
                        ) : null}
                      </span>
                      <span
                        aria-live="polite"
                        data-testid="shortcut-notice"
                        css={{
                          // Empty, it takes no height, so a one-line label centres; the row height is fixed either way.
                          fontSize: 12,
                          lineHeight: "16px",
                          overflow: "hidden",
                          textOverflow: "ellipsis",
                          whiteSpace: "nowrap",
                          color: rowNotice?.error ? theme.color.dangerText : theme.color.textMuted,
                        }}
                      >
                        {rowNotice?.text ??
                          (custom && id ? `Default: ${formatBinding(SHORTCUTS[id].binding)}` : "")}
                      </span>
                    </div>
                    <span
                      aria-live="polite"
                      data-testid="shortcut-keys"
                      css={{ display: "flex", justifyContent: "flex-end", alignItems: "center", gap: 4 }}
                    >
                      {isListening ? (
                        <span css={{ color: theme.color.accentText, fontSize: 13 }}>Press keys…</span>
                      ) : binding ? (
                        keysOf(binding).map(chip)
                      ) : (
                        <span css={{ color: theme.color.textMuted, fontSize: 13 }}>Not set</span>
                      )}
                    </span>
                    {id ? (
                      <span css={{ display: "flex", alignItems: "center", gap: 2 }}>
                        <Button
                          size="small"
                          data-testid="shortcut-change"
                          aria-label={isListening ? `Cancel changing ${name}` : `Change ${name} shortcut`}
                          onClick={() => {
                            setNotice(undefined);
                            setListening(isListening ? undefined : id);
                          }}
                          css={{ minWidth: 68, "&.ant-btn": { transition: "none" } }}
                        >
                          {isListening ? "Cancel" : "Change"}
                        </Button>
                        {/* Hidden rather than removed, so the row never shifts. */}
                        <Tooltip title="Clear">
                          <Button
                            type="text"
                            size="small"
                            icon={<Eraser size={14} />}
                            data-testid="shortcut-clear"
                            aria-label={`Clear ${name} shortcut`}
                            onClick={() => act(id, null, "Cleared")}
                            css={[quietButton(theme), { visibility: binding ? "visible" : "hidden" }]}
                          />
                        </Tooltip>
                        <Tooltip title={`Reset to ${formatBinding(SHORTCUTS[id].binding)}`}>
                          <Button
                            type="text"
                            size="small"
                            icon={<RotateCcw size={14} />}
                            data-testid="shortcut-reset"
                            aria-label={`Reset ${name} shortcut`}
                            onClick={() => act(id, undefined, `Reset to ${formatBinding(SHORTCUTS[id].binding)}`)}
                            css={[quietButton(theme), { visibility: custom ? "visible" : "hidden" }]}
                          />
                        </Tooltip>
                      </span>
                    ) : (
                      <span
                        data-testid="shortcut-fixed"
                        css={{
                          display: "inline-flex",
                          alignItems: "center",
                          gap: 6,
                          paddingInlineStart: theme.space(2),
                          fontSize: 13,
                          color: theme.color.textMuted,
                        }}
                      >
                        <Lock size={13} aria-hidden />
                        Fixed
                      </span>
                    )}
                  </li>
                );
              })}
            </ul>
          </section>
        ))}
      </div>
    </Modal>
  );
}
