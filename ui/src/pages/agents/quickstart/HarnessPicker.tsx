import type { Harness } from "@/api";
import { useTheme } from "@emotion/react";
import { Form, Radio, Select, Typography } from "antd";
import type { ReactNode } from "react";
import { QUICKSTART_HARNESS } from "../quickstartExamples";

const { Text } = Typography;

export type HarnessMode = "existing" | "new";

/** Use a harness that is already there, or create kagent-default. `children` is the create view. */
export function HarnessPicker({
  harnesses,
  mode,
  canCreate,
  value,
  disabled,
  onMode,
  onPick,
  children,
}: {
  harnesses: Harness[];
  mode: HarnessMode;
  /** False once kagent-default was there on arrival: it is then one of the existing ones. */
  canCreate: boolean;
  value: string;
  disabled: boolean;
  onMode: (mode: HarnessMode) => void;
  onPick: (name: string) => void;
  children: ReactNode;
}) {
  const theme = useTheme();
  const runtimeOf = new Map(harnesses.map((row) => [row.name, row.runtime]));
  return (
    <>
      {canCreate ? (
        <Radio.Group
          optionType="button"
          aria-label="Harness source"
          data-testid="quickstart-harness-mode"
          value={mode}
          disabled={disabled}
          onChange={(event) => onMode(event.target.value)}
          options={[
            { value: "existing", label: "Use existing" },
            { value: "new", label: `Create ${QUICKSTART_HARNESS}` },
          ]}
          css={{ justifySelf: "start" }}
        />
      ) : null}
      {mode === "existing" ? (
        <Form layout="vertical" css={{ maxWidth: 480, ".ant-form-item": { marginBottom: 0 } }}>
          <Form.Item label="Harness for the agents" htmlFor="quickstart-harness-select">
            <Select
              id="quickstart-harness-select"
              data-testid="quickstart-harness-select"
              value={value}
              disabled={disabled}
              transitionName=""
              options={harnesses.map((row) => ({ value: row.name, label: row.name }))}
              optionRender={(option) => (
                <span css={{ display: "flex", gap: theme.space(2), justifyContent: "space-between" }}>
                  <span css={{ fontFamily: theme.font.mono }}>{option.label}</span>
                  <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>{runtimeOf.get(String(option.value))}</Text>
                </span>
              )}
              onChange={onPick}
              css={{ fontFamily: theme.font.mono }}
            />
          </Form.Item>
        </Form>
      ) : (
        children
      )}
    </>
  );
}
