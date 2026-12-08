import { useTheme } from "@emotion/react";
import { Form, Select, Tabs, Typography } from "antd";
import type { ReactNode } from "react";

const { Text } = Typography;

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
  return (
    <Tabs
      data-testid={testId}
      activeKey={value}
      onChange={(key) => onChange(key as Source)}
      animated={false}
      items={[
        { key: "existing", label: "Existing", disabled: !hasExisting, children: existing },
        {
          key: "new",
          label: "New",
          children: <div css={{ display: "grid", gap: theme.space(4), minWidth: 0 }}>{created}</div>,
        },
      ]}
      css={{ ".ant-tabs-nav": { marginBottom: theme.space(4) }, ".ant-tabs-ink-bar": { transition: "none" } }}
    />
  );
}

/** Picks one existing resource by name, with an optional note beside each option. */
export function PickSelect({
  id,
  label,
  placeholder,
  value,
  options,
  onPick,
}: {
  id: string;
  label: string;
  placeholder?: string;
  value: string | undefined;
  options: { value: string; note?: string }[];
  onPick: (name: string) => void;
}) {
  const theme = useTheme();
  const noteOf = new Map(options.map((option) => [option.value, option.note]));
  return (
    <Form layout="vertical" css={{ maxWidth: 480, ".ant-form-item": { marginBottom: 0 } }}>
      <Form.Item label={label} htmlFor={id}>
        <Select
          id={id}
          data-testid={id}
          placeholder={placeholder}
          value={value}
          transitionName=""
          options={options.map((option) => ({ value: option.value, label: option.value }))}
          optionRender={(option) => (
            <span css={{ display: "flex", gap: theme.space(2), justifyContent: "space-between" }}>
              <span css={{ fontFamily: theme.font.mono }}>{option.label}</span>
              <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>{noteOf.get(String(option.value))}</Text>
            </span>
          )}
          onChange={onPick}
          css={{ fontFamily: theme.font.mono }}
        />
      </Form.Item>
    </Form>
  );
}
