import { useCallback, useMemo, useState } from "react";
import { Alert, Button, Form, Input, Space, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { isApiError, type CatalogEntry, type CatalogWrite } from "@/api";
import { SubmitError } from "@/components/common/SubmitError";
import { CodeBlock } from "@/components/conversation/CodeBlock";
import { FormActions } from "@/components/form/FormActions";
import { FormColumn } from "@/components/form/FormColumn";
import { FormField } from "@/components/form/FormField";
import { UnsavedChangesModal } from "@/components/form/UnsavedChangesModal";
import { useSubmitValidation, type FieldIssue } from "@/components/form/useSubmitValidation";
import { useUnsavedChangesGuard } from "@/components/form/useUnsavedChangesGuard";
import { CatalogYamlEditor } from "./CatalogYamlEditor";
import {
  CATALOG_KIND_LABELS,
  REDACTED,
  catalogNameProblem,
  catalogYaml,
  holdsRedacted,
  isUnreachableByAgents,
  parseCatalogYaml,
} from "./catalogYaml";

const { Text } = Typography;

const MAX_HINTS = 3;

type Field = "name" | "yaml";

const failedAs = (error: unknown, code: string): boolean => isApiError(error) && error.code === code;

/** The name and YAML of a catalog entry. The caller owns the requests. */
export function CatalogEntryForm({ kind, initial, existing, taken, onSubmit, onReadLatest, onSaved, cancelTo }: {
  kind: CatalogEntry["kind"];
  /** What a new entry starts from. */
  initial?: { name: string; yaml: string };
  /** The entry being edited, as it was read when the form opened. */
  existing?: CatalogEntry;
  /** Names a new entry cannot have. */
  taken: readonly string[];
  onSubmit: (entry: CatalogWrite) => Promise<unknown>;
  /** Reads the entry again after it changed under the edit; nothing when it is gone. */
  onReadLatest: () => Promise<CatalogEntry | undefined>;
  /** Called once the guard is released; usually navigates. */
  onSaved: (name: string) => void;
  cancelTo: string;
}) {
  const theme = useTheme();
  const label = CATALOG_KIND_LABELS[kind];
  // Kept from the first render: a list that refreshes meanwhile must not change what the edit started from.
  const [start] = useState(() => (existing ? { name: existing.name, yaml: catalogYaml(existing) } : (initial ?? { name: "", yaml: "" })));
  const [name, setName] = useState(start.name);
  const [yaml, setYaml] = useState(start.yaml);
  const [expectedRevision, setExpectedRevision] = useState(existing ? existing.revision : "");
  const [hints, setHints] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState<unknown>();
  /** The entry as someone else left it, when that stopped a save. `entry` is unset when they deleted it. */
  const [conflict, setConflict] = useState<{ entry?: CatalogEntry }>();

  const parsed = useMemo(() => parseCatalogYaml(yaml), [yaml]);
  const issues = useMemo(() => {
    const found: FieldIssue<Field>[] = [];
    const nameProblem = existing ? undefined
      : (catalogNameProblem(kind, name) ?? (!saving && taken.includes(name) ? `The catalog already has "${name}".` : undefined));
    if (nameProblem) found.push({ field: "name", message: nameProblem });
    if (parsed.problem !== undefined) found.push({ field: "yaml", message: parsed.problem });
    // An edit sends the mark back to keep its secret; a new entry has none to keep.
    else if (!existing && holdsRedacted(parsed.spec)) found.push({ field: "yaml", message: `Replace each ${REDACTED} with a secret.` });
    return found;
  }, [existing, kind, name, parsed, saving, taken]);
  const validation = useSubmitValidation(issues);
  const { blocker, release } = useUnsavedChangesGuard(name !== start.name || yaml !== start.yaml);
  const yamlField = validation.field("yaml");
  const { onType } = yamlField;

  const editYaml = useCallback((next: string) => {
    setYaml(next);
    setFailure(undefined);
    onType?.(next);
  }, [onType]);

  async function submit() {
    setFailure(undefined);
    if (!validation.attempt() || parsed.spec === undefined) return;
    setSaving(true);
    try {
      await onSubmit({ kind, name, spec: parsed.spec, expectedRevision });
      release();
      onSaved(name);
    } catch (error) {
      if (failedAs(error, "Aborted")) {
        try {
          setConflict({ entry: await onReadLatest() });
        } catch (readError) {
          setFailure(readError);
        }
      } else setFailure(error);
      // Not after a success: the form stays busy until the caller has left it.
      setSaving(false);
    }
  }

  /** Continues from the entry as it is now, with its text or with the text in the editor. */
  function settle(latest: CatalogEntry | undefined, useLatest: boolean) {
    setExpectedRevision(latest ? latest.revision : "");
    if (latest && useLatest) setYaml(catalogYaml(latest));
    setConflict(undefined);
  }

  return (
    <FormColumn>
      <Form layout="vertical" component="div">
        <FormField
          htmlFor="catalog-form-name-input"
          label="Name"
          required
          {...validation.field("name")}
          help={existing ? "The name cannot be changed." : NAME_HELP[kind]}
        >
          <Input
            id="catalog-form-name-input"
            data-testid="catalog-form-name"
            value={name}
            readOnly={Boolean(existing)}
            status={validation.errorFor("name") ? "error" : undefined}
            onChange={(event) => { setName(event.target.value); setFailure(undefined); }}
            css={{ fontFamily: theme.font.mono }}
          />
        </FormField>
        {!existing && issues.length === 0 && isUnreachableByAgents(kind, name) ? (
          <Alert
            type="warning"
            showIcon
            data-testid="catalog-form-unreachable"
            title="Agents cannot name this entry"
            description="An agent's model has a lowercase name of letters, digits, '-' and '.'. Other clients of the gateway can use this one, and so can a virtual model."
            css={{ marginBottom: theme.space(4) }}
          />
        ) : null}
        <FormField
          label="Configuration"
          required
          error={yamlField.error}
          help={`The gateway's own configuration, as YAML. ${
            existing ? `Leave ${REDACTED} where it is to keep the secret stored there. ` : ""
          }Comments are not kept.`}
        >
          <CatalogYamlEditor
            kind={kind}
            label={`Configuration of the ${label}`}
            value={yaml}
            onChange={editYaml}
            onHints={setHints}
            invalid={Boolean(yamlField.error)}
          />
        </FormField>
        {parsed.problem === undefined && hints.length > 0 ? (
          <Alert
            type="warning"
            showIcon
            data-testid="catalog-form-hints"
            title="This may not be what the gateway expects"
            description={
              <>
                <ul css={{ margin: 0, paddingInlineStart: theme.space(4) }}>
                  {hints.slice(0, MAX_HINTS).map((hint, index) => <li key={index}>{hint}</li>)}
                </ul>
                {hints.length > MAX_HINTS ? `And ${hints.length - MAX_HINTS} more. ` : ""}
                You can still save: the gateway checks it again.
              </>
            }
          />
        ) : null}
      </Form>
      <FormActions
        submitLabel={existing ? "Save" : "Create"}
        onSubmit={() => void submit()}
        submitting={saving}
        cancel={{ to: cancelTo }}
        validation={validation}
        // Until the conflict is settled, saving again would only fail again.
        blocked={conflict ? "Choose what to do with your text first." : false}
        testIdPrefix="catalog-form"
        error={
          conflict ? (
            <Alert
              type="warning"
              showIcon
              data-testid="catalog-form-conflict"
              title={conflict.entry ? `This ${label} changed since you opened it` : `This ${label} was deleted since you opened it`}
              description={
                <Space orientation="vertical" css={{ display: "flex" }}>
                  <Text>
                    Nothing was saved, and your text is still in the editor.{" "}
                    {conflict.entry ? "This is the entry now:" : "Keep your text to create it again."}
                  </Text>
                  {conflict.entry ? <CodeBlock code={catalogYaml(conflict.entry)} fence="yaml" testId="catalog-form-latest" /> : null}
                  <Space wrap>
                    <Button onClick={() => settle(conflict.entry, false)} data-testid="catalog-form-keep-mine">Keep my text</Button>
                    {conflict.entry ? (
                      <Button onClick={() => settle(conflict.entry, true)} data-testid="catalog-form-use-latest">Replace my text with it</Button>
                    ) : null}
                  </Space>
                </Space>
              }
            />
          ) : failure !== undefined ? (
            <SubmitError
              // The shared text for a taken name speaks of a namespace, which an entry has not.
              error={failedAs(failure, "AlreadyExists") ? new Error((failure as Error).message) : failure}
              what={label}
              outcome={existing ? "saved" : "created"}
              onRetry={() => void submit()}
              data-testid="catalog-form-error"
            />
          ) : undefined
        }
      />
      <UnsavedChangesModal blocker={blocker} testIdPrefix="catalog-form" />
    </FormColumn>
  );
}

const NAME_HELP: Record<CatalogEntry["kind"], string> = {
  Model: "What agents ask for. A * at the start or the end covers every name that matches.",
  VirtualModel: "What agents ask for, in place of a model's name.",
  MCPServer: "What agents call the server.",
};
