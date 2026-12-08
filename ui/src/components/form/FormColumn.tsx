import type { ComponentProps } from "react";
import { useTheme } from "@emotion/react";

/**
 * Every form's column: one width, so `FormActions` ends where the fields end.
 * The block above the footer drops its trailing margin, so every footer sits 24px below it.
 */
export function FormColumn(props: ComponentProps<"div">) {
  const theme = useTheme();
  const above = "& > :has(+ [data-form-actions])";
  const lastForms = `${above}.ant-form, ${above} .ant-form:last-child`;
  return (
    <div
      {...props}
      css={{
        display: "flex",
        flexDirection: "column",
        gap: theme.space(4),
        width: "100%",
        maxWidth: theme.layout.formWidth,
        [lastForms]: {
          "& > :last-child, & > [data-field-row]:last-child > .ant-form-item": { marginBottom: 0 },
        },
        "& > [data-form-actions]": { marginTop: theme.space(2) },
      }}
    />
  );
}
