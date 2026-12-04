import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { themeFor } from "@/theme/theme";
import { AskUserPrompt } from "./AskUserPrompt";

const request = { kind: "url_elicitation" as const, taskId: "task-1", requestId: "confirmation-1", server: "calendar", url: "https://login.example/connect?state=secret", message: "[Connect](javascript:alert(1))", askedBy: "planner" };

function prompt(overrides: Partial<Parameters<typeof AskUserPrompt>[0]> = {}) {
  return <ThemeProvider theme={themeFor("dark")}><AskUserPrompt request={request} isBusy={false} onAnswer={vi.fn()} onToolApproval={vi.fn()} onDismiss={vi.fn()} {...overrides} /></ThemeProvider>;
}

describe("URL elicitation prompt", () => {
  it("opens a safe isolated tab without completing the interaction or interpreting server markdown", () => {
    const onURLElicitation = vi.fn();
    render(prompt({ onURLElicitation }));
    const link = screen.getByRole("link", { name: "Open link" });
    expect(link.getAttribute("href")).toBe(request.url);
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(link.getAttribute("referrerpolicy")).toBe("no-referrer");
    expect(screen.getByText(request.message)).toBeTruthy();
    expect(screen.getByText("Destination: https://login.example")).toBeTruthy();
    expect(screen.getByText(/planner needs/)).toBeTruthy();
    fireEvent.click(link);
    expect(onURLElicitation).not.toHaveBeenCalled();
  });

  it.each([["I've completed this", "accept"], ["Decline", "decline"], ["Cancel", "cancel"]])("sends %s once", (label, action) => {
    const onURLElicitation = vi.fn();
    render(prompt({ onURLElicitation }));
    fireEvent.click(screen.getByRole("button", { name: label }));
    fireEvent.click(screen.getByRole("button", { name: label }));
    expect(onURLElicitation).toHaveBeenCalledExactlyOnceWith(action);
    expect(screen.getByRole("button", { name: "I've completed this" })).toBeDisabled();
  });

  it("disables replies while busy and resets the sent state for a fresh request", () => {
    const onURLElicitation = vi.fn();
    const { rerender } = render(prompt({ isBusy: true, onURLElicitation }));
    fireEvent.click(screen.getByRole("button", { name: "I've completed this" }));
    expect(onURLElicitation).not.toHaveBeenCalled();
    rerender(prompt({ onURLElicitation }));
    fireEvent.click(screen.getByRole("button", { name: "Decline" }));
    rerender(prompt({ onURLElicitation, request: { ...request, requestId: "fresh" } }));
    expect(screen.getByRole("button", { name: "I've completed this" })).toBeEnabled();
  });

  it("does not render a link or completion control for an unsafe URL", () => {
    const onDismiss = vi.fn();
    render(prompt({ request: { ...request, url: "javascript:alert(1)" }, onDismiss, onURLElicitation: vi.fn() }));
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByRole("button", { name: "I've completed this" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onDismiss).toHaveBeenCalledOnce();
  });

  it("requires separate decisions for URL completion and ordinary approval", () => {
    const onToolApproval = vi.fn();
    render(prompt({ request: { kind: "tool_approval", taskId: "task-1", tools: [
      { id: "url-1", name: "connect", args: {}, urlElicitation: request },
      { id: "read-1", name: "read", args: {} },
    ] }, onToolApproval }));
    expect(screen.getByRole("link", { name: "Open link" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Completed" }));
    expect(screen.getByRole("button", { name: "Submit decisions" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Deny" }));
    fireEvent.click(screen.getByRole("button", { name: "Submit decisions" }));
    expect(onToolApproval).toHaveBeenCalledExactlyOnceWith([{ id: "url-1", approved: true }, { id: "read-1", approved: false }]);
  });
});
