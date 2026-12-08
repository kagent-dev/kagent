import { useTheme } from "@emotion/react";
import { Tabs } from "antd";
import { List, Plus, type LucideIcon } from "lucide-react";
import type { ReactNode } from "react";

export type Source = "existing" | "new";

/** A step's two ways to get a resource: pick one that exists, or create one. */
export function SourceTabs({
  testId,
  value,
  onChange,
  hasExisting,
  existing,
  created,
}: {
  testId: string;
  value: Source;
  onChange: (source: Source) => void;
  /** With nothing to pick, Existing stays in view but disabled. */
  hasExisting: boolean;
  existing: ReactNode;
  created: ReactNode;
}) {
  const theme = useTheme();
  const label = (Icon: LucideIcon, text: string) => (
    <span css={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
      <Icon size={14} aria-hidden />
      {text}
    </span>
  );
  const pane = (children: ReactNode) => <div css={{ display: "grid", gap: theme.space(4), minWidth: 0 }}>{children}</div>;
  return (
    <Tabs
      data-testid={testId}
      activeKey={value}
      onChange={(key) => onChange(key as Source)}
      animated={false}
      items={[
        { key: "existing", label: label(List, "Existing"), disabled: !hasExisting, children: pane(existing) },
        { key: "new", label: label(Plus, "New"), children: pane(created) },
      ]}
      css={{ ".ant-tabs-nav": { marginBottom: theme.space(4) }, ".ant-tabs-ink-bar": { transition: "none" } }}
    />
  );
}
