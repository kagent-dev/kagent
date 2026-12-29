import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button, Space } from "antd";
import { useTheme } from "@emotion/react";
import { useNavigate } from "react-router-dom";
import { ValidationNotice } from "@/components/form/ValidationNotice";
import { blockedMessage, type FieldIssue } from "@/components/form/useSubmitValidation";

interface FormActionsProps {
  /** "Create", "Save" or a more specific verb. */
  submitLabel: string;
  onSubmit: () => void;
  submitting?: boolean;
  /** A route to go back to, or a callback when the form is not its own page. */
  cancel: { to: string } | { onClick: () => void };
  /** A `SubmitError` or issue list, shown above the buttons. */
  error?: ReactNode;
  /** Holds the submit back. A note beside it gives the reason, or asks for the required fields. */
  blocked?: boolean | string;
  /**
   * The form's `useSubmitValidation`. Holds the submit back while invalid, names the first
   * problem, and on a press shows every field's error and moves to the first.
   */
  validation?: { valid: boolean; allIssues: readonly FieldIssue[]; attempt: () => boolean };
  /** Prefix for `-submit`, `-cancel` and `-blocked` test ids. */
  testIdPrefix?: string;
}

/** A form's footer: any error, then Cancel and the primary action on its right. */
export function FormActions({
  submitLabel,
  onSubmit,
  submitting = false,
  cancel,
  error,
  blocked: blockedProp = false,
  validation,
  testIdPrefix = "form",
}: FormActionsProps) {
  const theme = useTheme();
  const navigate = useNavigate();
  const footer = useRef<HTMLDivElement>(null);
  const noteId = useId();
  const [revealed, setRevealed] = useState(0);
  const blocked = Boolean(blockedProp) || (validation !== undefined && !validation.valid);
  const hasError = error !== undefined && error !== null && error !== false;
  // aria-disabled keeps the button focusable, so keyboard and screen reader users reach the note.
  const disabledLook = {
    color: theme.color.textMuted,
    background: theme.color.border,
    borderColor: theme.color.border,
    boxShadow: "none",
    cursor: "not-allowed",
  };

  // The error pushes the buttons down; keep both in view. jsdom has no scrollIntoView.
  useEffect(() => {
    if (hasError) footer.current?.scrollIntoView?.({ block: "nearest" });
  }, [hasError]);

  // After a blocked press has shown every error, move to the first invalid field of this form,
  // found by walking up from the footer, never past the dialog that holds it.
  useEffect(() => {
    if (revealed === 0) return;
    const boundary = footer.current?.closest(".ant-modal-content");
    let scope = footer.current?.parentElement;
    while (scope && scope !== boundary && !scope.querySelector(".ant-form-item-has-error")) scope = scope.parentElement;
    const item = scope?.querySelector<HTMLElement>(".ant-form-item-has-error");
    item?.scrollIntoView?.({ block: "center" });
    item?.querySelector<HTMLElement>("input:not([type=hidden]), textarea, button")?.focus({ preventScroll: true });
  }, [revealed]);

  const revealIssues = () => {
    if (!validation) return;
    validation.attempt();
    setRevealed((count) => count + 1);
  };

  return (
    <div ref={footer} data-form-actions css={{ display: "flex", flexDirection: "column", gap: theme.space(3) }}>
      {error}
      {/* Like a dialog footer: why it's blocked on the left, Cancel then the primary action on the right. */}
      <div css={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "flex-end", gap: theme.space(3) }}>
        {blocked ? (
          <span css={{ flex: "1 1 240px", minWidth: 0 }}>
            <ValidationNotice
              id={noteId}
              data-testid={`${testIdPrefix}-blocked`}
              message={typeof blockedProp === "string" ? blockedProp : validation ? blockedMessage(validation.allIssues) : undefined}
            />
          </span>
        ) : null}
        <Space size={8}>
          <Button
            data-testid={`${testIdPrefix}-cancel`}
            disabled={submitting}
            onClick={() => ("to" in cancel ? void navigate(cancel.to) : cancel.onClick())}
          >
            Cancel
          </Button>
          <Button
            type="primary"
            data-testid={`${testIdPrefix}-submit`}
            loading={submitting}
            aria-disabled={blocked || undefined}
            aria-describedby={blocked ? noteId : undefined}
            onClick={blocked ? revealIssues : onSubmit}
            css={blocked ? { "&&&, &&&:hover, &&&:active, &&&:focus-visible": disabledLook } : undefined}
          >
            {submitLabel}
          </Button>
        </Space>
      </div>
    </div>
  );
}
