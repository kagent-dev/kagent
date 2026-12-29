import { useMemo } from "react";
import { Editor } from "@monaco-editor/react";
import type * as Monaco from "monaco-editor/editor/editor.api";
import "monaco-editor/editor/contrib/comment/browser/comment";
import "monaco-editor/editor/contrib/find/browser/findController";
import "monaco-editor/editor/contrib/hover/browser/hoverContribution";
import "monaco-editor/editor/contrib/suggest/browser/suggestController";
import "monaco-editor/editor/contrib/toggleTabFocusMode/browser/toggleTabFocusMode";
import "monaco-editor/editor/contrib/wordOperations/browser/wordOperations";
import { configureMonacoYaml, type JSONSchema } from "monaco-yaml";
import YamlWorker from "monaco-yaml/yaml.worker?worker";
import type { CatalogKind } from "@/api";
import { CODE_METRICS } from "@/components/conversation/codeMetrics";
import type { MarkdownPalette } from "@/components/conversation/markdownPalette";
import { monaco } from "@/components/conversation/monaco";
import { defineTheme } from "@/components/conversation/monacoTheme";
import type { ThemeMode } from "@/theme/theme";
import catalogSchema from "./catalogSchema.json";

const modelPath = (kind: string) => `catalog/${kind}.yaml`;

/**
 * monaco-yaml asks for its worker by name, which Monaco stopped supporting: it now takes
 * the worker itself. The two messages are how Monaco's own languages start theirs, the
 * first to load it and the second with its settings.
 */
function createYamlWorker({ createData }: { createData?: unknown }) {
  const worker = new YamlWorker();
  worker.postMessage("ignore");
  worker.postMessage(createData);
  return monaco.editor.createWebWorker({ worker });
}

const yamlMonaco = { ...monaco, editor: { ...monaco.editor, createWebWorker: createYamlWorker } };

// One schema per kind, matched by the name of the editor's document.
configureMonacoYaml(yamlMonaco as unknown as Parameters<typeof configureMonacoYaml>[0], {
  enableSchemaRequest: false,
  format: { enable: false },
  schemas: Object.entries(catalogSchema.kinds).map(([kind, schema]) => ({
    uri: `file:///catalog/${kind}.schema.json`,
    fileMatch: [`**/${modelPath(kind)}`],
    schema: { ...schema, definitions: catalogSchema.definitions } as unknown as JSONSchema,
  })),
});

const OPTIONS: Monaco.editor.IStandaloneEditorConstructionOptions = {
  automaticLayout: true,
  fixedOverflowWidgets: true,
  fontSize: CODE_METRICS.fontSize,
  lineHeight: CODE_METRICS.lineHeight,
  lineNumbersMinChars: 3,
  glyphMargin: false,
  folding: false,
  links: false,
  minimap: { enabled: false },
  overviewRulerLanes: 0,
  padding: { top: CODE_METRICS.padding, bottom: CODE_METRICS.padding },
  quickSuggestions: { other: true, comments: false, strings: true },
  renderLineHighlight: "none",
  scrollBeyondLastLine: false,
  // The page keeps scrolling once the editor has reached its end.
  scrollbar: { alwaysConsumeMouseWheel: false, useShadows: false },
  tabSize: 2,
  unicodeHighlight: { ambiguousCharacters: false },
  wordBasedSuggestions: "off",
};

export interface CatalogYamlMonacoProps {
  kind: CatalogKind;
  value: string;
  onChange: (value: string) => void;
  /** What the schema finds wrong, as "Line 3: …". */
  onHints: (hints: string[]) => void;
  mode: ThemeMode;
  palette: MarkdownPalette;
  fontFamily: string;
  label: string;
}

export default function CatalogYamlMonaco({ kind, value, onChange, onHints, mode, palette, fontFamily, label }: CatalogYamlMonacoProps) {
  const theme = useMemo(() => defineTheme(mode, palette, true), [mode, palette]);
  const options = useMemo(() => ({ ...OPTIONS, fontFamily, ariaLabel: label }), [fontFamily, label]);
  return (
    <Editor
      language="yaml"
      path={modelPath(kind)}
      value={value}
      theme={theme}
      options={options}
      loading={null}
      height="100%"
      onChange={(next) => onChange(next ?? "")}
      onValidate={(markers) => onHints([...markers].sort((a, b) => a.startLineNumber - b.startLineNumber).map(({ startLineNumber, message }) => `Line ${startLineNumber}: ${message}`))}
    />
  );
}
