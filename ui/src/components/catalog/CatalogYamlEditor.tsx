import { lazy, Suspense, useMemo } from "react";
import { Input, Skeleton } from "antd";
import { useTheme } from "@emotion/react";
import { CODE_METRICS } from "@/components/conversation/codeMetrics";
import { markdownPalette } from "@/components/conversation/markdownPalette";
import { useThemeMode } from "@/theme/useThemeMode";
import type { CatalogYamlMonacoProps } from "./CatalogYamlMonaco";

// Monaco and the schema are large, so only this page pays for them. Without them the
// configuration can still be edited as plain text.
const CatalogYamlMonaco = lazy(() => import("./CatalogYamlMonaco").catch(() => ({ default: PlainYaml })));

function PlainYaml({ value, onChange, fontFamily, label }: CatalogYamlMonacoProps) {
  return (
    <Input.TextArea
      aria-label={label}
      value={value}
      onChange={(event) => onChange(event.target.value)}
      variant="borderless"
      css={{ "&&": { height: "100%", resize: "none", fontFamily, fontSize: CODE_METRICS.fontSize } }}
    />
  );
}

/** The YAML of a catalog entry, completed and checked against the gateway's own schema. */
export function CatalogYamlEditor({ invalid, ...props }: Omit<CatalogYamlMonacoProps, "mode" | "palette" | "fontFamily"> & {
  invalid: boolean;
}) {
  const theme = useTheme();
  const { mode } = useThemeMode();
  const palette = useMemo(() => markdownPalette(theme, mode), [theme, mode]);
  return (
    <div
      data-testid="catalog-form-yaml"
      css={{
        height: "min(60vh, 560px)",
        minHeight: 260,
        border: `1px solid ${invalid ? theme.color.danger : palette.codeBorder}`,
        borderRadius: theme.radius.sm,
        overflow: "hidden",
        background: palette.codeBlockBg,
        "&:focus-within": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 2 },
      }}
    >
      <Suspense fallback={<Skeleton active css={{ padding: theme.space(4) }} />}>
        <CatalogYamlMonaco {...props} mode={mode} palette={palette} fontFamily={theme.font.mono} />
      </Suspense>
    </div>
  );
}
