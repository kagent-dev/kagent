import { describe, expect, it } from "vitest";
import {
  bindingOf,
  bindingProblem,
  DEFAULT_BINDINGS,
  formatBinding,
  handlesKeys,
  keysOf,
  matches,
  parseOverrides,
  typesText,
  type Binding,
} from "./shortcuts";

const press = (init: Partial<KeyboardEvent>) =>
  ({ key: "", code: "", metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, isComposing: false, ...init }) as KeyboardEvent;

describe("matches", () => {
  const send: Binding = { key: "Enter", mod: true };

  it.each([
    ["⌘ on a Mac", true, { metaKey: true }, true],
    ["Ctrl on a Mac", true, { ctrlKey: true }, false],
    ["Ctrl elsewhere", false, { ctrlKey: true }, true],
    ["Meta elsewhere", false, { metaKey: true }, false],
    ["AltGr (Ctrl+Alt) elsewhere", false, { ctrlKey: true, altKey: true }, false],
    ["an extra Shift", false, { ctrlKey: true, shiftKey: true }, false],
    ["no modifier", false, {}, false],
    ["an IME composition", false, { ctrlKey: true, isComposing: true }, false],
  ])("Enter with %s", (_, mac, modifiers, expected) => {
    expect(matches(send, press({ key: "Enter", code: "Enter", ...modifiers }), mac)).toBe(expected);
  });

  it("never matches a cleared shortcut", () => {
    expect(matches(null, press({ key: "Enter", code: "Enter", ctrlKey: true }), false)).toBe(false);
  });

  it.each([
    ["US: Shift+/", { key: "?", code: "Slash", shiftKey: true }, true],
    ["German: Shift+ß", { key: "?", code: "Minus", shiftKey: true }, true],
    ["AZERTY: Shift+,", { key: "?", code: "KeyM", shiftKey: true }, true],
    ["German: the US slash key, which types -", { key: "-", code: "Slash" }, false],
  ])("? follows the character typed (%s)", (_, init, expected) => {
    expect(matches(DEFAULT_BINDINGS.help, press(init), false)).toBe(expected);
  });

  it.each([
    ["US", { key: "/", code: "Slash" }, true],
    ["German: Shift+7", { key: "/", code: "Digit7", shiftKey: true }, true],
    ["AZERTY: Shift+:", { key: "/", code: "Period", shiftKey: true }, true],
  ])("/ follows the character typed (%s)", (_, init, expected) => {
    expect(matches(DEFAULT_BINDINGS.focusComposer, press(init), false)).toBe(expected);
  });

  it("matches a letter by character, so AZERTY's A key (code KeyQ) is A", () => {
    const binding: Binding = { key: "a", mod: true };
    expect(matches(binding, press({ key: "a", code: "KeyQ", ctrlKey: true }), false)).toBe(true);
    expect(matches(binding, press({ key: "q", code: "KeyA", ctrlKey: true }), false)).toBe(false);
  });

  it("matches a letter on a non-Latin layout by its physical key", () => {
    expect(matches({ key: "j", mod: true }, press({ key: "о", code: "KeyJ", ctrlKey: true }), false)).toBe(true);
  });

  it("matches letters case-insensitively, as a Mac reports ⌘⇧K as k", () => {
    const binding: Binding = { key: "k", mod: true, shift: true };
    expect(matches(binding, press({ key: "k", code: "KeyK", metaKey: true, shiftKey: true }), true)).toBe(true);
    expect(matches(binding, press({ key: "K", code: "KeyK", metaKey: true, shiftKey: true }), true)).toBe(true);
  });

  it("matches Option combos by physical key, since Option+D types ∂", () => {
    const pressed = press({ key: "∂", code: "KeyD", altKey: true, metaKey: true });
    expect(bindingOf(pressed, true)).toEqual({ code: "KeyD", alt: true, mod: true });
    expect(matches({ code: "KeyD", alt: true, mod: true }, pressed, true)).toBe(true);
  });

  it("records a non-Latin letter with ⌘/Ctrl as its Latin key", () => {
    expect(bindingOf(press({ key: "о", code: "KeyJ", ctrlKey: true }), false)).toEqual({ key: "j", mod: true });
    expect(bindingOf(press({ key: "о", code: "KeyJ" }), false)).toEqual({ key: "о" });
  });

  it("ignores dead keys and lone modifiers", () => {
    expect(bindingOf(press({ key: "Dead", code: "Quote" }), false)).toBeUndefined();
    expect(bindingOf(press({ key: "Shift", code: "ShiftLeft", shiftKey: true }), false)).toBeUndefined();
  });
});

describe("keysOf and formatBinding", () => {
  it.each([
    [{ key: "Space", mod: true, shift: true }, true, ["⌘", "⇧", "Space"], "⌘⇧Space"],
    [{ key: "Space", mod: true, shift: true }, false, ["Ctrl", "Shift", "Space"], "Ctrl+Shift+Space"],
    [{ key: "Enter", mod: true }, true, ["⌘", "↵"], "⌘↵"],
    [{ key: "?" }, false, ["?"], "?"],
    [{ key: "End" }, true, ["Fn", "→"], "Fn→"],
    [{ key: "End" }, false, ["End"], "End"],
    [{ code: "KeyK", alt: true }, true, ["⌥", "K"], "⌥K"],
  ] as [Binding, boolean, string[], string][])("%j on a Mac: %s", (binding, mac, keys, text) => {
    expect(keysOf(binding, mac)).toEqual(keys);
    expect(formatBinding(binding, mac)).toBe(text);
  });
});

describe("bindingProblem", () => {
  it("names the shortcut a combo is already used by", () => {
    expect(bindingProblem("dictate", { key: "Enter", mod: true }, DEFAULT_BINDINGS, false)).toBe(
      "Ctrl+Enter is used by Send message (alternate).",
    );
  });

  it("counts fixed keys as used", () => {
    expect(bindingProblem("latest", { key: "Escape" }, DEFAULT_BINDINGS, false)).toMatch(/used by Stop dictation/);
  });

  it("allows a shortcut to keep its own binding", () => {
    expect(bindingProblem("send", DEFAULT_BINDINGS.send!, DEFAULT_BINDINGS, false)).toBeUndefined();
  });

  it.each([
    ["a letter", { key: "k" }],
    ["Shift and a letter", { key: "k", shift: true }],
  ] as [string, Binding][])("refuses %s for a shortcut that fires while typing", (_, binding) => {
    expect(bindingProblem("send", binding, DEFAULT_BINDINGS, false)).toBe("Add Ctrl, or it fires while you type.");
  });

  it("refuses Option without ⌘ on a Mac and Ctrl+Alt elsewhere for a shortcut that fires while typing", () => {
    expect(bindingProblem("send", { code: "KeyE", alt: true }, DEFAULT_BINDINGS, true)).toBe(
      "Option types characters. Add ⌘.",
    );
    expect(bindingProblem("send", { code: "KeyQ", alt: true, mod: true }, DEFAULT_BINDINGS, false)).toBe(
      "Ctrl+Alt types characters on some keyboards. Drop Alt.",
    );
  });

  it("allows ⌘⌥ on a Mac and Alt without Ctrl elsewhere", () => {
    expect(bindingProblem("send", { code: "KeyE", alt: true, mod: true }, DEFAULT_BINDINGS, true)).toBeUndefined();
    expect(bindingProblem("send", { code: "KeyQ", alt: true }, DEFAULT_BINDINGS, false)).toBeUndefined();
  });

  it("allows a plain key for a page shortcut, but not Tab", () => {
    expect(bindingProblem("focusComposer", { key: "g" }, DEFAULT_BINDINGS, false)).toBeUndefined();
    expect(bindingProblem("focusComposer", { key: "Tab" }, DEFAULT_BINDINGS, false)).toBe("Add Ctrl to use Tab.");
  });

  it("frees a key once the shortcut using it is cleared", () => {
    const bindings = { ...DEFAULT_BINDINGS, send: null };
    expect(bindingProblem("dictate", { key: "Enter", mod: true }, bindings, false)).toBeUndefined();
  });
});

describe("parseOverrides", () => {
  it("keeps valid overrides and cleared shortcuts", () => {
    const raw = JSON.stringify({ send: { key: "j", mod: true }, latest: { code: "KeyL", alt: true }, dictate: null });
    expect(parseOverrides(raw)).toEqual({ send: { key: "j", mod: true }, latest: { code: "KeyL", alt: true }, dictate: null });
  });

  it.each([
    ["not JSON", "{oops"],
    ["an array", "[1]"],
    ["a number", "4"],
    ["an unknown id", JSON.stringify({ nope: { key: "j" } })],
    ["a bad code", JSON.stringify({ send: { code: "<script>" } })],
    ["both key and code", JSON.stringify({ send: { key: "j", code: "KeyJ" } })],
    ["an uppercase letter", JSON.stringify({ send: { key: "J" } })],
    ["a non-boolean flag", JSON.stringify({ send: { key: "j", mod: "yes" } })],
    ["neither key nor code", JSON.stringify({ send: { mod: true } })],
  ])("falls back to defaults for %s", (_, raw) => {
    expect(parseOverrides(raw)).toEqual({});
  });

  it.each([
    ["plain Enter, which would send twice", { send: { key: "Enter" } }],
    ["a key that types, for a composer shortcut", { dictate: { key: "k" } }],
    ["a clash with another shortcut", { latest: { key: "Enter", mod: true } }],
  ])("drops a stored binding the dialog would refuse: %s", (_, stored) => {
    expect(parseOverrides(JSON.stringify(stored))).toEqual({});
  });
});

describe("handlesKeys", () => {
  const slash: Binding = { key: "/" };
  const end: Binding = { key: "End" };
  it.each([
    ["/ from a text field", "<input />", slash, true],
    ["/ from a radio button", '<input type="radio" />', slash, false],
    ["/ from a checkbox", '<input type="checkbox" />', slash, false],
    ["/ from a menu item", '<ul role="menu"><li role="menuitem" data-target tabindex="-1"></li></ul>', slash, false],
    ["/ from a role=button div", '<div role="button" tabindex="0"></div>', slash, false],
    ["/ from a focusable payload block", '<pre tabindex="0"></pre>', slash, false],
    ["End from a text field", "<textarea></textarea>", end, true],
    ["End from a focusable payload block", '<pre tabindex="0"></pre>', end, true],
    ["End from an option in a listbox", '<div role="listbox"><div role="option" data-target tabindex="-1"></div></div>', end, true],
    ["End from a button", '<button tabindex="0"></button>', end, false],
    ["End from a region focused by script only", '<div tabindex="-1"></div>', end, false],
  ] as [string, string, Binding, boolean][])("%s", (_, html, binding, expected) => {
    document.body.innerHTML = html;
    const target = document.body.querySelector("[data-target]") ?? document.body.firstElementChild;
    expect(handlesKeys(target, binding)).toBe(expected);
  });
});

describe("typesText", () => {
  it.each([
    ["a plain letter", { key: "k" }, false, true],
    ["End", { key: "End" }, false, false],
    ["Ctrl and a letter", { key: "k", mod: true }, false, false],
    ["Ctrl+Alt (AltGr) elsewhere", { code: "KeyQ", mod: true, alt: true }, false, true],
    ["Alt without Ctrl elsewhere", { code: "KeyQ", alt: true }, false, false],
    ["Option without ⌘ on a Mac", { code: "KeyE", alt: true }, true, true],
    ["⌘⌥ on a Mac", { code: "KeyE", mod: true, alt: true }, true, false],
  ] as [string, Binding, boolean, boolean][])("%s", (_, binding, mac, expected) => {
    expect(typesText(binding, mac)).toBe(expected);
  });
});
