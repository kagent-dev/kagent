import type { AgentTemplateSpec } from "@/api/domain/agentTemplates";
import { AgentTemplateForm } from "@/components/agent-template-form/AgentTemplateForm";
import { useTheme } from "@emotion/react";
import { Alert, Button, Modal } from "antd";
import { AgentForm } from "../AgentFormPage";
import { quickstartNamespace } from "../quickstartExamples";
import type { ItemDetails } from "./QuickstartItems";

/** What the template has that this view leaves out, said plainly; undefined when it leaves nothing out. */
function unshownNote(spec: AgentTemplateSpec): string | undefined {
  const sources = (spec.promptTemplate?.dataSources ?? []).map((source) => source.name);
  const plugins = spec.plugins?.length ?? 0;
  const lines = [
    sources.length > 0 ? `The prompt also pulls in text from ${sources.join(", ")}. This view doesn't show it.` : undefined,
    plugins > 0 ? `It also has ${plugins === 1 ? "1 plugin" : `${plugins} plugins`}. This view doesn't show ${plugins === 1 ? "it" : "them"}.` : undefined,
  ].filter(Boolean);
  return lines.length > 0 ? lines.join(" ") : undefined;
}

/** A template or agent in its own form, read-only: the one that exists, or the one Create would make. */
export function DetailsModal({
  details,
  reason,
  onClose,
}: {
  details: ItemDetails | undefined;
  /** Why the item can't be created yet, from `unavailableReason`. */
  reason?: string;
  onClose: () => void;
}) {
  const theme = useTheme();
  const kind = details?.kind === "agent" ? "Agent" : "Template";
  const name = details?.kind === "agent" ? details.agent.name : details?.name;
  const note = details?.kind === "template" ? unshownNote(details.spec) : undefined;
  return (
    <Modal
      open={details !== undefined}
      title={`${kind} ${name ?? ""}`}
      width="min(820px, calc(100vw - 32px))"
      centered
      // Only the body scrolls, and only up and down, so the title and Close stay in view.
      styles={{
        body: {
          maxHeight: "min(70vh, 640px)",
          overflowY: "auto",
          overflowX: "hidden",
          marginInline: -24,
          paddingInline: 24,
        },
      }}
      destroyOnHidden
      onCancel={onClose}
      // Opens and closes in place, without the zoom and fade.
      transitionName=""
      maskTransitionName=""
      footer={
        <Button data-testid="quickstart-details-close" onClick={onClose}>
          Close
        </Button>
      }
      data-testid="quickstart-details"
    >
      {details ? (
        <div
          data-testid={`quickstart-details-${details.kind}`}
          css={{
            display: "grid",
            gridTemplateColumns: "minmax(0, 1fr)",
            gap: theme.space(3),
            minWidth: 0,
            // Read-only, so the form's sections and fields sit closer than on the edit page.
            "& > div:last-child": { gap: theme.space(3) },
            "& section[aria-labelledby]": { padding: theme.space(4) },
            "& .ant-form-item": { marginBottom: theme.space(3) },
            // A read-only form shows no validation, so its empty error rows go.
            "& .ant-form-item-additional": { display: "none" },
            // Disabled fields keep their frame, with values in full-strength text rather than the faint disabled grey.
            "& .ant-select-disabled, & .ant-input-disabled, & .ant-input-affix-wrapper-disabled": {
              "&, & *": { color: theme.color.text, cursor: "default" },
            },
            // Fields never grow past the dialog; long values scroll inside their own field.
            "& .ant-select, & .ant-input, & .ant-input-affix-wrapper": { maxWidth: "100%" },
          }}
        >
          {reason ? (
            <Alert type="warning" showIcon data-testid="quickstart-details-reason" title="Not available" description={reason} />
          ) : null}
          {details.kind === "template" ? (
            <>
              {note ? <Alert type="info" showIcon data-testid="quickstart-details-unshown" title={note} /> : null}
              <AgentTemplateForm
                readOnly
                readOnlyAs="inputs"
                hideExplainer
                draft={details.draft}
                onChange={() => {}}
                isCreate={false}
                namespace={quickstartNamespace()}
              />
            </>
          ) : (
            <AgentForm readOnly agent={details.agent} />
          )}
        </div>
      ) : null}
    </Modal>
  );
}
