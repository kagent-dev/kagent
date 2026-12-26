import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { DurationInput } from "./DurationInput";
import { durationFromSeconds, durationLabel, secondsFromDuration, unitFor } from "./duration";

describe("DurationInput helpers", () => {
  it("reads Go durations as seconds and writes them back", () => {
    expect(secondsFromDuration("5s")).toBe(5);
    expect(secondsFromDuration("1m30s")).toBe(90);
    expect(secondsFromDuration("1.5h")).toBe(5400);
    expect(secondsFromDuration("")).toBeNull();
    expect(secondsFromDuration("soon")).toBeNull();
    expect(durationFromSeconds(300)).toBe("300s");
    expect(durationFromSeconds(null)).toBe("");
    expect(durationFromSeconds(1e-7)).toBe("0.0000001s");
    expect(secondsFromDuration(".5s")).toBe(0.5);
    expect(secondsFromDuration("0")).toBe(0);
  });

  it("names a duration in the unit the field would show", () => {
    expect(durationLabel(900)).toBe("15 minutes");
    expect(durationLabel(3600)).toBe("1 hour");
    expect(durationLabel(90)).toBe("90 seconds");
  });

  it("shows a value in the largest unit that keeps it whole", () => {
    expect(unitFor(7200)).toBe(3600);
    expect(unitFor(900)).toBe(60);
    expect(unitFor(90.5)).toBe(1);
    expect(unitFor(null)).toBe(1);
  });
});

describe("DurationInput", () => {
  it("shows minutes for a whole number of them and sends seconds", () => {
    let sent: number | null = null;
    function Field() {
      const [seconds, setSeconds] = useState<number | null>(900);
      return <DurationInput data-testid="timeout" value={seconds} onChange={(next) => { sent = next; setSeconds(next); }} />;
    }
    render(<Field />);
    const amount = screen.getByTestId("timeout");
    expect(amount).toHaveValue("15");
    expect(screen.getByTestId("timeout-unit")).toHaveTextContent("minutes");
    fireEvent.change(amount, { target: { value: "2" } });
    expect(sent).toBe(120);
  });
});
