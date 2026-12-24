import type { ThemeMode } from "@/theme/theme";
import { isHexColor, type MarkdownPalette } from "./markdownPalette";
import { monaco } from "./monaco";

/** Monaco token colours from the markdown palette, so code matches the prose around it. Only an `editable` one shows a caret. */
export function defineTheme(mode: ThemeMode, palette: MarkdownPalette, editable = false): string {
  const name = `kagent-${editable ? "editor" : "markdown"}-${mode}`;
  const hex = (value: string) => value.replace("#", "");
  const { syntax } = palette;
  // Monaco throws on a non-hex colour (an extension may set `rgb()`), so those fall back to the base theme.
  const rules: monaco.editor.ITokenThemeRule[] = [
    { token: "", foreground: hex(palette.body) },
    { token: "keyword", foreground: hex(syntax.keyword) },
    { token: "tag", foreground: hex(syntax.keyword) },
    { token: "type", foreground: hex(syntax.key) },
    { token: "attribute.name", foreground: hex(syntax.key) },
    { token: "string", foreground: hex(syntax.string) },
    { token: "attribute.value", foreground: hex(syntax.string) },
    { token: "number", foreground: hex(syntax.number) },
    { token: "comment", foreground: hex(syntax.comment), fontStyle: "italic" },
    { token: "variable", foreground: hex(syntax.variable) },
    { token: "delimiter", foreground: hex(syntax.punctuation) },
    { token: "operator", foreground: hex(syntax.punctuation) },
    { token: "operators", foreground: hex(syntax.punctuation) },
  ];
  const colors: Record<string, string> = {
    // Transparent, so the frame's `codeBlockBg` shows through whatever form that colour takes.
    "editor.background": "#00000000",
    "editor.foreground": palette.body,
    "editorLineNumber.foreground": palette.muted,
    "editorLineNumber.activeForeground": palette.muted,
    "editorCursor.foreground": editable ? palette.body : "#00000000",
    "editor.selectionBackground": mix40(palette.link),
    "editor.inactiveSelectionBackground": mix40(palette.link),
    "scrollbarSlider.background": `${palette.muted}40`,
    "scrollbarSlider.hoverBackground": `${palette.muted}88`,
    "scrollbarSlider.activeBackground": `${palette.muted}aa`,
  };
  const data: monaco.editor.IStandaloneThemeData = {
    base: mode === "dark" ? "vs-dark" : "vs",
    inherit: true,
    rules: rules.filter((rule) => isHexColor(`#${rule.foreground}`)),
    colors: Object.fromEntries(Object.entries(colors).filter(([, value]) => isHexColor(value))),
  };
  // Redefining the active theme restyles every editor, so only do it when the colours change.
  const key = JSON.stringify(data);
  if (definedThemes.get(name) !== key) {
    monaco.editor.defineTheme(name, data);
    definedThemes.set(name, key);
  }
  return name;
}

const definedThemes = new Map<string, string>();
const mix40 = (value: string) => `${value}40`;
