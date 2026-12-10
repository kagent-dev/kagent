import { useEffect, useMemo, useRef, useSyncExternalStore } from "react";

// region Types

type Modifiers = { mod?: boolean; shift?: boolean; alt?: boolean };

/**
 * A key plus modifiers; `mod` is ⌘ on a Mac and Ctrl elsewhere. `key` is the character
 * typed (lowercase) or a named key like "Enter", so it works on any layout. With Alt
 * held the character is unreliable (Option+D types "∂"), so `code`, the physical key, is kept instead.
 */
export type Binding = Modifiers & ({ key: string; code?: never } | { code: string; key?: never });

/** `composer` fires from the message box; `page` fires anywhere, plain keys only when not typing. */
export type ShortcutScope = "composer" | "page";

export type ShortcutId = "send" | "dictate" | "focusComposer" | "latest" | "help" | "helpWhileTyping";

type Shortcut = {
  label: string;
  group: string;
  scope: ShortcutScope;
  binding: Binding;
};

/** A key the app handles but nobody can rebind: listed so it shows and so rebinding avoids it. */
type FixedShortcut = { label: string; group: string; binding: Binding };

export type Bindings = Record<ShortcutId, Binding | null>;

/** Stored overrides only: a binding, or `null` for cleared. A missing id means the default. */
type Overrides = Partial<Bindings>;

// region Registry

export const SHORTCUTS: Record<ShortcutId, Shortcut> = {
  send: { label: "Send message (alternate)", group: "Message box", scope: "composer", binding: { key: "Enter", mod: true } },
  focusComposer: { label: "Go to the message box", group: "Message box", scope: "page", binding: { key: "/" } },
  dictate: {
    label: "Start or stop dictation",
    group: "Dictation",
    scope: "composer",
    binding: { key: "Space", mod: true, shift: true },
  },
  latest: { label: "Jump to the latest message", group: "Conversation", scope: "page", binding: { key: "End" } },
  help: { label: "Show shortcuts", group: "Conversation", scope: "page", binding: { key: "?" } },
  helpWhileTyping: {
    label: "Show shortcuts while typing",
    group: "Conversation",
    scope: "page",
    binding: { key: "/", mod: true },
  },
};

export const FIXED_SHORTCUTS: FixedShortcut[] = [
  { label: "Send message", group: "Message box", binding: { key: "Enter" } },
  { label: "New line", group: "Message box", binding: { key: "Enter", shift: true } },
  { label: "Previous sent message", group: "Message box", binding: { key: "ArrowUp" } },
  { label: "Next sent message", group: "Message box", binding: { key: "ArrowDown" } },
  { label: "Stop dictation", group: "Dictation", binding: { key: "Escape" } },
];

export const SHORTCUT_IDS = Object.keys(SHORTCUTS) as ShortcutId[];

export const DEFAULT_BINDINGS = Object.fromEntries(SHORTCUT_IDS.map((id) => [id, SHORTCUTS[id].binding])) as Bindings;

// region Platform

export const IS_MAC = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

// region Matching and display

const MODIFIER_KEYS = new Set(["Shift", "Control", "Alt", "Meta", "AltGraph", "CapsLock", "Fn", "OS"]);

type KeyEventLike = Pick<KeyboardEvent, "code" | "key" | "metaKey" | "ctrlKey" | "shiftKey" | "altKey" | "isComposing">;

// A single character other than a letter: Shift is part of it ("?" is Shift+/ on one layout, Shift+ß on another).
const isSymbol = (key: string) => key.length === 1 && key.toLowerCase() === key.toUpperCase();

/** The binding a key press makes, or undefined for a lone modifier, a dead key or an IME composition. */
export function bindingOf(event: KeyEventLike, mac = IS_MAC): Binding | undefined {
  if (event.isComposing || MODIFIER_KEYS.has(event.key)) return undefined;
  const mods: Modifiers = {};
  if (mac ? event.metaKey : event.ctrlKey) mods.mod = true;
  if (event.altKey) mods.alt = true;
  if (event.altKey) {
    if (!event.code) return undefined;
    if (event.shiftKey) mods.shift = true;
    return { code: event.code, ...mods };
  }
  const key = event.key === " " ? "Space" : event.key;
  if (!key || key === "Dead" || key === "Process" || key === "Unidentified") return undefined;
  if (event.shiftKey && !isSymbol(key)) mods.shift = true;
  // With ⌘/Ctrl, a non-Latin letter records as its Latin key (Ctrl+J, not Ctrl+о), as matching expects.
  const latin = /^Key([A-Z])$/.exec(event.code)?.[1];
  if (mods.mod && latin && /^\p{L}$/u.test(key) && !/^[a-z]$/i.test(key)) return { key: latin.toLowerCase(), ...mods };
  return { key: key.length === 1 ? key.toLowerCase() : key, ...mods };
}

export function sameBinding(a: Binding | null | undefined, b: Binding | null | undefined): boolean {
  if (!a || !b) return a === b;
  return a.key === b.key && a.code === b.code && !!a.mod === !!b.mod && !!a.shift === !!b.shift && !!a.alt === !!b.alt;
}

/**
 * Whether a key press triggers the binding. The other platform's modifier (Ctrl on a
 * Mac) never matches, nor does AltGr (Ctrl+Alt) a Ctrl binding.
 */
export function matches(binding: Binding | null, event: KeyEventLike, mac = IS_MAC): boolean {
  if (!binding || event.isComposing) return false;
  if (mac ? event.ctrlKey : event.metaKey) return false;
  const pressed = bindingOf(event, mac);
  if (sameBinding(binding, pressed)) return true;
  // A Latin letter binding still fires on a non-Latin layout (Ctrl+J types "о" on Russian).
  const letter = /^Key([A-Z])$/.exec(event.code)?.[1].toLowerCase();
  return !!letter && !!pressed?.key && !/^[a-z]$/.test(pressed.key) && sameBinding(binding, { ...pressed, key: letter });
}

const KEY_NAMES: Record<string, string> = {
  Space: "Space",
  Escape: "Esc",
  ArrowUp: "↑",
  ArrowDown: "↓",
  ArrowLeft: "←",
  ArrowRight: "→",
  Backspace: "⌫",
};

// US labels for physical keys, used when the browser can't report the real layout.
const US_CODES: Record<string, string> = {
  Period: ".",
  Comma: ",",
  Slash: "/",
  Backslash: "\\",
  Semicolon: ";",
  Quote: "'",
  BracketLeft: "[",
  BracketRight: "]",
  Minus: "-",
  Equal: "=",
  Backquote: "`",
};

/** What a physical key types on the reader's layout where Chromium reports it, else on a US one. */
let layoutMap: ReadonlyMap<string, string> | undefined;
type LayoutNavigator = Navigator & { keyboard?: { getLayoutMap?: () => Promise<ReadonlyMap<string, string>> } };
if (typeof navigator !== "undefined") {
  (navigator as LayoutNavigator).keyboard
    ?.getLayoutMap?.()
    .then((map) => {
      layoutMap = map;
      listeners.forEach((notify) => notify());
    })
    .catch(() => {});
}

function codeLabel(code: string): string {
  const typed = layoutMap?.get(code);
  if (typed) return typed.toUpperCase();
  return US_CODES[code] ?? code.replace(/^(Key|Digit|Numpad)/, "");
}

/** The keys of a binding as chip labels, in the platform's order and glyphs. */
export function keysOf(binding: Binding, mac = IS_MAC): string[] {
  const keys: string[] = [];
  if (mac) {
    if (binding.mod) keys.push("⌘");
    if (binding.alt) keys.push("⌥");
    if (binding.shift) keys.push("⇧");
  } else {
    if (binding.mod) keys.push("Ctrl");
    if (binding.alt) keys.push("Alt");
    if (binding.shift) keys.push("Shift");
  }
  if (binding.key === undefined) return [...keys, codeLabel(binding.code)];
  const { key } = binding;
  // Mac laptops have no End key; Fn+→ sends it.
  if (mac && key === "End") return [...keys, "Fn", "→"];
  if (key === "Enter") return [...keys, mac ? "↵" : "Enter"];
  return [...keys, KEY_NAMES[key] ?? (key.length === 1 ? key.toUpperCase() : key)];
}

/** A binding as one string for a tooltip: "⌘⇧." on a Mac, "Ctrl+Shift+." elsewhere. */
export function formatBinding(binding: Binding, mac = IS_MAC): string {
  return keysOf(binding, mac).join(mac ? "" : "+");
}

/** "Label (keys)", or the bare label when the shortcut is cleared. */
export function withKeys(label: string, binding: Binding | null): string {
  return binding ? `${label} (${formatBinding(binding)})` : label;
}

// region Validation

const PRINTABLE_CODE = /^(Key[A-Z]|Digit\d|Numpad\d|Space|Period|Comma|Slash|Backslash|Semicolon|Quote|BracketLeft|BracketRight|Minus|Equal|Backquote|IntlBackslash)$/;

const printable = (binding: Binding) =>
  binding.key === undefined ? PRINTABLE_CODE.test(binding.code) : binding.key.length === 1 || binding.key === "Space";

/** Whether pressing it in a field types a character: plain keys, Option without ⌘ on a Mac, Ctrl+Alt (AltGr) elsewhere. */
export function typesText(binding: Binding, mac = IS_MAC): boolean {
  if (binding.alt) return mac ? !binding.mod : !!binding.mod;
  return !binding.mod && printable(binding);
}

/** Why a binding can't be used for a shortcut, or undefined when it can. */
export function bindingProblem(id: ShortcutId, binding: Binding, bindings: Bindings, mac = IS_MAC): string | undefined {
  const taken =
    SHORTCUT_IDS.find((other) => other !== id && sameBinding(bindings[other], binding)) ??
    FIXED_SHORTCUTS.find((fixed) => sameBinding(fixed.binding, binding));
  if (taken) {
    const label = typeof taken === "string" ? SHORTCUTS[taken].label : taken.label;
    return `${formatBinding(binding, mac)} is used by ${label}.`;
  }
  const mod = mac ? "⌘" : "Ctrl";
  // Option types characters on a Mac (⌥E is é), and Ctrl+Alt is AltGr elsewhere.
  // Without one, a message box shortcut also takes keys the box uses, like the arrows and Backspace.
  if (SHORTCUTS[id].scope === "composer" && ((!binding.mod && !binding.alt) || typesText(binding, mac))) {
    if (binding.alt) return mac ? "Option types characters. Add ⌘." : "Ctrl+Alt types characters on some keyboards. Drop Alt.";
    return `Add ${mod}, or it fires while you type.`;
  }
  // These move focus and press buttons, so they need a modifier.
  if (!binding.mod && !binding.alt && binding.key && /^(Tab|Enter|Space)$/.test(binding.key)) {
    return `Add ${mod} to use ${binding.key}.`;
  }
  return undefined;
}

// region Storage

export const SHORTCUTS_STORAGE_KEY = "kagent.shortcuts.v2";

function isBinding(value: unknown): value is Binding {
  if (!value || typeof value !== "object") return false;
  const { key, code, mod, shift, alt } = value as Record<string, unknown>;
  const flag = (v: unknown) => v === undefined || typeof v === "boolean";
  const validKey = typeof key === "string" && /^([^\p{Lu}\p{C}\s]|[A-Za-z][A-Za-z0-9]{1,15})$/u.test(key) && code === undefined;
  const validCode = typeof code === "string" && /^[A-Za-z0-9]{1,24}$/.test(code) && key === undefined;
  return (validKey || validCode) && flag(mod) && flag(shift) && flag(alt);
}

/** Stored overrides, keeping only known ids with a valid binding or `null`. Anything unreadable is no overrides. */
export function parseOverrides(raw: string | null): Overrides {
  if (!raw) return {};
  let data: unknown;
  try {
    data = JSON.parse(raw);
  } catch {
    return {};
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) return {};
  const overrides: Overrides = {};
  for (const id of SHORTCUT_IDS) {
    const value = (data as Record<string, unknown>)[id];
    if (value === null || isBinding(value)) overrides[id] = value;
  }
  // A stored binding the dialog would refuse (a clash, or a key that types) falls back to its default.
  const merged = { ...DEFAULT_BINDINGS, ...overrides };
  for (const id of SHORTCUT_IDS) {
    const value = overrides[id];
    if (value && bindingProblem(id, value, merged)) delete overrides[id];
  }
  return overrides;
}

const listeners = new Set<() => void>();

function readRaw(): string | null {
  try {
    return window.localStorage.getItem(SHORTCUTS_STORAGE_KEY);
  } catch {
    return null;
  }
}

/** Sets one shortcut: a binding, `null` to clear it, or `undefined` to reset it to its default. */
export function setBinding(id: ShortcutId, binding: Binding | null | undefined) {
  const overrides = parseOverrides(readRaw());
  if (binding === undefined || sameBinding(binding, SHORTCUTS[id].binding)) delete overrides[id];
  else overrides[id] = binding;
  writeOverrides(overrides);
}

export function resetAllBindings() {
  writeOverrides({});
}

function writeOverrides(overrides: Overrides) {
  if (Object.keys(overrides).length) window.localStorage.setItem(SHORTCUTS_STORAGE_KEY, JSON.stringify(overrides));
  else window.localStorage.removeItem(SHORTCUTS_STORAGE_KEY);
  listeners.forEach((notify) => notify());
}

function subscribe(notify: () => void) {
  listeners.add(notify);
  window.addEventListener("storage", notify);
  return () => {
    listeners.delete(notify);
    window.removeEventListener("storage", notify);
  };
}

/** Every shortcut's live binding: the stored override, else the default. */
export function useShortcutBindings(): Bindings {
  const raw = useSyncExternalStore(subscribe, readRaw, () => null);
  // Re-renders labels once the reader's keyboard layout arrives.
  useSyncExternalStore(subscribe, () => layoutMap);
  return useMemo(() => ({ ...DEFAULT_BINDINGS, ...parseOverrides(raw) }), [raw]);
}

// region Page shortcuts

const TEXT_FIELDS = "input:not([type=radio]):not([type=checkbox]), textarea, select, [role=textbox], [role=combobox], [role=spinbutton]";
const WIDGETS = "[role=listbox], [role=tablist], [role=menu], [role=menubar], [role=grid], [role=treegrid], [role=tree], [role=slider], [role=radiogroup]";

/**
 * Whether the focused element uses this binding's keys itself. A character only gives way to
 * text fields; a named key like End also gives way to widgets and focusable scroll regions.
 */
export function handlesKeys(target: EventTarget | null, binding: Binding): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable || target.closest(TEXT_FIELDS)) return true;
  if (printable(binding)) return false;
  return !!target.closest(WIDGETS) || target.matches('[tabindex]:not([tabindex^="-"]):not(a, button, [role])');
}

/**
 * Runs page-scope shortcuts from a window listener. Plain and Alt keys skip elements
 * that handle keys themselves, and nothing fires from inside a dialog.
 */
export function usePageShortcuts(handlers: Partial<Record<ShortcutId, () => void>>) {
  const bindings = useShortcutBindings();
  const latest = useRef({ bindings, handlers });
  useEffect(() => {
    latest.current = { bindings, handlers };
  });
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || (event.target instanceof Element && event.target.closest("[role=dialog]"))) return;
      const { bindings, handlers } = latest.current;
      for (const [id, run] of Object.entries(handlers) as [ShortcutId, () => void][]) {
        const binding = bindings[id];
        if (!run || !binding || !matches(binding, event)) continue;
        // ⌘/Ctrl stops text input, except Ctrl+Alt (AltGr), so only those combos fire from a field.
        if ((!binding.mod || typesText(binding)) && handlesKeys(event.target, binding)) continue;
        event.preventDefault();
        run();
        return;
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);
}
