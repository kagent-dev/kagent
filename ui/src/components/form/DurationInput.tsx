import { useState } from "react";
import { InputNumber, Select, Space } from "antd";
import { DURATION_UNITS, roundSeconds, unitFor } from "./duration";

interface DurationInputProps {
  /** In seconds; null when empty. */
  value: number | null;
  onChange: (seconds: number | null) => void;
  id?: string;
  "data-testid"?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
  /** Shown when empty, in seconds; also picks the unit an empty field starts in. */
  placeholder?: number;
  /** Bounds in seconds; the field shows them in the chosen unit. */
  min?: number;
  max?: number;
  disabled?: boolean;
  status?: "error";
}

/** An amount and a unit for a length of time. The value is always in seconds. */
export function DurationInput({ value, onChange, status, placeholder, min = 0, max, "data-testid": testId, ...rest }: DurationInputProps) {
  const [unit, setUnit] = useState(() => unitFor(value ?? placeholder ?? null));
  const amount = value === null ? null : roundSeconds(value / unit);
  // Wide enough for its digits, between 4 and 12 characters, so the field never fills the row.
  const shown = amount ?? (placeholder === undefined ? null : placeholder / unit);
  const chars = Math.min(Math.max(String(shown ?? "").length, 4), 12);

  return (
    <Space.Compact css={{ maxWidth: "100%" }}>
      <InputNumber<number>
        {...rest}
        data-testid={testId}
        min={min / unit}
        max={max === undefined ? undefined : max / unit}
        placeholder={placeholder === undefined ? undefined : String(placeholder / unit)}
        status={status}
        value={amount}
        onChange={(next) => onChange(next === null ? null : roundSeconds(next * unit))}
        css={{ "&&": { width: `calc(${chars}ch + 48px)`, minWidth: 0 } }}
      />
      <Select
        aria-label="Unit"
        data-testid={testId ? `${testId}-unit` : undefined}
        disabled={rest.disabled}
        value={unit}
        options={DURATION_UNITS}
        // The amount keeps its number: 5 seconds becomes 5 minutes.
        onChange={(next: number) => {
          setUnit(next);
          if (amount !== null) onChange(roundSeconds(amount * next));
        }}
        css={{ "&&": { width: 116, flex: "none" } }}
      />
    </Space.Compact>
  );
}
