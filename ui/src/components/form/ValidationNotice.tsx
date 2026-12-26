import { useTheme } from "@emotion/react";
import { FIX_FIELDS_MESSAGE } from "@/components/form/useSubmitValidation";

/** Says why the submit button is disabled. Nothing is sent until the fields pass. */
export function ValidationNotice({
  id,
  message = FIX_FIELDS_MESSAGE,
  "data-testid": testId,
}: {
  id?: string;
  message?: string;
  "data-testid"?: string;
}) {
  const theme = useTheme();
  return (
    <span id={id} data-testid={testId} css={{ color: theme.color.textMuted }}>
      {message}
    </span>
  );
}
