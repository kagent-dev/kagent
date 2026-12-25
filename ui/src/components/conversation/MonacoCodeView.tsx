import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Editor } from "@monaco-editor/react";
import type * as Monaco from "monaco-editor/editor/editor.api";
import type { ThemeMode } from "@/theme/theme";
import type { MarkdownPalette } from "./markdownPalette";
import { CODE_METRICS } from "./codeMetrics";
import { monaco } from "./monaco";
import { defineTheme } from "./monacoTheme";

const OPTIONS: Monaco.editor.IStandaloneEditorConstructionOptions = {
  readOnly: true,
  domReadOnly: true,
  contextmenu: false,
  links: false,
  hover: { enabled: "off" },
  minimap: { enabled: false },
  folding: false,
  glyphMargin: false,
  lineNumbers: CODE_METRICS.lineNumbers ? "on" : "off",
  lineNumbersMinChars: 3,
  lineDecorationsWidth: CODE_METRICS.lineNumbers ? 12 : CODE_METRICS.gutter,
  renderLineHighlight: "none",
  occurrencesHighlight: "off",
  selectionHighlight: false,
  matchBrackets: "never",
  guides: { indentation: false },
  stickyScroll: { enabled: false },
  overviewRulerLanes: 0,
  overviewRulerBorder: false,
  hideCursorInOverviewRuler: true,
  scrollBeyondLastLine: false,
  scrollBeyondLastColumn: 2,
  // The page scrolls past a block; only a long line scrolls it sideways.
  scrollbar: {
    vertical: "hidden",
    horizontal: "auto",
    horizontalScrollbarSize: 6,
    // The bar sits in the bottom padding, so the fixed height still fits.
    ignoreHorizontalScrollbarInContentHeight: true,
    alwaysConsumeMouseWheel: false,
    useShadows: false,
  },
  padding: { top: CODE_METRICS.padding, bottom: CODE_METRICS.padding },
  fontSize: CODE_METRICS.fontSize,
  lineHeight: CODE_METRICS.lineHeight,
  wordWrap: "off",
  automaticLayout: true,
  renderValidationDecorations: "off",
  unicodeHighlight: { ambiguousCharacters: false, invisibleCharacters: false },
};

const grammars = new Map<string, Promise<boolean>>();

/**
 * Imports a language's grammar before the editor names it. Monaco's own lazy import leaves a
 * failure uncaught (as when the page closes mid-load), so a failed one shows as plain text.
 */
function loadGrammar(id: string): Promise<boolean> {
  let loading = grammars.get(id);
  if (!loading) {
    const entry = monaco.languages.getLanguages().find((language) => language.id === id) as
      | { loader?: () => Promise<unknown> }
      | undefined;
    loading = Promise.resolve()
      .then(() => entry?.loader?.())
      .then(
        () => true,
        () => {
          grammars.delete(id);
          return false;
        },
      );
    grammars.set(id, loading);
  }
  return loading;
}

interface MonacoCodeViewProps {
  code: string;
  language: string;
  /** The screen reader name, e.g. "YAML code block". */
  label: string;
  mode: ThemeMode;
  palette: MarkdownPalette;
  fontFamily: string;
  loading: ReactNode;
}

export default function MonacoCodeView({
  code,
  language,
  label,
  mode,
  palette,
  fontFamily,
  loading,
}: MonacoCodeViewProps) {
  const theme = useMemo(() => defineTheme(mode, palette), [mode, palette]);
  const options = useMemo(() => ({ ...OPTIONS, fontFamily, ariaLabel: label }), [fontFamily, label]);
  const [grammar, setGrammar] = useState<{ language: string; id: string }>();
  useEffect(() => {
    let live = true;
    void loadGrammar(language).then((ok) => {
      if (live) setGrammar({ language, id: ok ? language : "plaintext" });
    });
    return () => {
      live = false;
    };
  }, [language]);
  if (grammar?.language !== language) return <>{loading}</>;
  return (
    <Editor
      value={code}
      language={grammar.id}
      theme={theme}
      options={options}
      loading={loading}
      height="100%"
    />
  );
}
