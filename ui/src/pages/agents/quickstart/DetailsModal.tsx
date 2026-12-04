import { AgentTemplateForm } from "@/components/agent-template-form/AgentTemplateForm";
import { hasUnshownSpecFields } from "@/components/agent-template-form/unshownFields";
import { useTheme } from "@emotion/react";
import { Button, Modal } from "antd";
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
          }}
        >
          {details.kind === "template" ? (
            <AgentTemplateForm
              readOnly
              draft={details.draft}
              onChange={() => {}}
              isCreate={false}
              namespace={QUICKSTART_NAMESPACE}
              hasUnshownFields={hasUnshownSpecFields(details.spec)}
            />
          ) : (
            <AgentForm readOnly agent={details.agent} />
          )}
        </div>
      ) : null}
    </Modal>
  );
}
