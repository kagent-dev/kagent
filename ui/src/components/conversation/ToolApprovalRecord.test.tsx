import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { themeFor } from "@/theme/theme";
import { ToolApprovalRecord } from "./ToolApprovalRecord";

describe("ToolApprovalRecord", () => {
  it("renders a compact decision without repeating the tool arguments", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ToolApprovalRecord
          part={{
            kind: "tool_approval",
            approval: {
              tools: [{ id: "approval-1", name: "delete_pod", args: { name: "old" } }],
              decisions: [{ id: "approval-1", approved: true }],
            },
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.getByText("The agent asked to run a tool")).toBeTruthy();
    expect(screen.getByText("delete_pod")).toBeTruthy();
    expect(screen.getByTestId("conversation-approval-row")).toHaveAttribute("data-decision", "approved");
    expect(screen.getByTestId("conversation-approval-summary")).toHaveTextContent("You allowed it");
    // Arguments stay behind the row's toggle until opened.
    expect(screen.queryByText(/"name": "old"/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /show arguments/i }));
    expect(screen.getByTestId("conversation-approval-args")).toHaveTextContent('"name": "old"');
  });

  it("shows each outcome in place of Allow and Deny, and opens every row's arguments with Expand all", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ToolApprovalRecord
          part={{
            kind: "tool_approval",
            approval: {
              tools: [
                { id: "lock-1", name: "delete_pod", args: { name: "old" } },
                { id: "lock-2", name: "scale", args: { replicas: 0 } },
              ],
              decisions: [
                { id: "lock-1", approved: true },
                { id: "lock-2", approved: false },
              ],
            },
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.queryByRole("button", { name: "Allow" })).toBeNull();
    expect(screen.getAllByTestId("conversation-approval-outcome").map((tag) => tag.textContent)).toEqual(["Allowed", "Denied"]);

    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    expect(screen.getAllByRole("button", { name: /hide arguments/i })).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(screen.getAllByRole("button", { name: /show arguments/i })).toHaveLength(2);
  });

  it("keeps a rejection reason with the completed decision", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ToolApprovalRecord
          part={{
            kind: "tool_approval",
            approval: {
              tools: [{ id: "approval-1", name: "delete_pod", args: {} }],
              decisions: [
                {
                  id: "approval-1",
                  approved: false,
                  rejectionReason: "Production is still serving traffic",
                },
              ],
            },
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.getByTestId("conversation-approval-summary")).toHaveTextContent("You denied it");
    expect(screen.getByTestId("conversation-approval-reason")).toHaveTextContent("Production is still serving traffic");
  });
});
