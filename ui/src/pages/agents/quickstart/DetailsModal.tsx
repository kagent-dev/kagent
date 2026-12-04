import { AgentTemplateForm } from "@/components/agent-template-form/AgentTemplateForm";
import { hasUnshownSpecFields } from "@/components/agent-template-form/unshownFields";
import { useTheme } from "@emotion/react";
import { Alert, Button, Modal } from "antd";
import { AgentForm } from "../AgentFormPage";
import { QUICKSTART_NAMESPACE } from "../quickstartExamples";
import type { ItemDetails } from "./QuickstartItems";

/** A template or agent in its own form, read-only: the one that exists, or the one Create would make. */
export function DetailsModal({ details, onClose }: { details: ItemDetails | undefined; onClose: () => void }) {
  const theme = useTheme();
  const kind = details?.kind === "agent" ? "Agent" : "Template";
  const name = details?.kind === "agent" ? details.agent.name : details?.name;
  return (
    <Modal
      open={details !== undefined}
      title={`${kind} ${name ?? ""}`}
      width={820}
      centered
      // The body scrolls, so the title and Close stay in view on a short window.
      styles={{ body: { maxHeight: "min(70vh, 640px)", overflowY: "auto", marginInline: -24, paddingInline: 24 } }}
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
            gap: theme.space(3),
            minWidth: 0,
            // Read-only, so the form's sections and fields sit closer than on the edit page.
            "& > div:last-child": { gap: theme.space(3) },
            "& section[aria-labelledby]": { padding: theme.space(4) },
            "& .ant-form-item": { marginBottom: theme.space(3) },
            // A read-only agent shows no validation, so its empty error rows go.
            ...(details.kind === "agent" ? { "& .ant-form-item-additional": { display: "none" } } : {}),
            // Labels as small muted headings and values in full-strength text, not the disabled grey.
            "& .ant-form-item-label > label": {
              fontSize: 12,
              fontWeight: 600,
              letterSpacing: "0.04em",
              textTransform: "uppercase",
              color: theme.color.textMuted,
            },
            "& .ant-select-disabled, & .ant-input-disabled, & .ant-input-affix-wrapper-disabled, & .ant-input[readonly]": {
              "&, & *": { color: theme.color.text, cursor: "default" },
              background: "transparent",
              borderColor: "transparent",
              paddingInlineStart: 0,
            },
            "& .ant-input-affix-wrapper-disabled .ant-input": { paddingInlineStart: 0 },
            "& .ant-select-borderless, & .ant-select-disabled": { "& .ant-select-content": { paddingInlineStart: 0 } },
          }}
        >
          {details.kind === "template" ? (
            <>
              {/* Up top, since it says what the fields below leave out. */}
              {hasUnshownSpecFields(details.spec) ? (
                <Alert
                  type="info"
                  showIcon
                  data-testid="quickstart-details-unshown"
                  title="This template also has plugins or prompt data sources. This view does not show them."
                />
              ) : null}
              <AgentTemplateForm
                readOnly
                hideExplainer
                draft={details.draft}
                onChange={() => {}}
                isCreate={false}
                namespace={QUICKSTART_NAMESPACE}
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
