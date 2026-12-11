import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { HITL_EXTENSION_URI } from "@/api";
import { readHitlRequest } from "@/api/conversation/hitl";
import { themeFor } from "@/theme/theme";
import { AskUserPrompt } from "./AskUserPrompt";

const SIGN_IN_URL = "https://gateway.example/oauth/proxy/start?s=1";

describe("AskUserPrompt tool approval", () => {
  it("identifies the invocation without repeating its arguments and returns an approval", () => {
    const onToolApproval = vi.fn();
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={{
            kind: "tool_approval",
            taskId: "task-1",
            hint: "This reads resources from the cluster.",
            tools: [
              {
                id: "approval-7",
                name: "kagent-tool-server.k8s_get_resources",
                args: { namespace: "default", kind: "Pod" },
              },
            ],
          }}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={onToolApproval}
          onUrlElicitation={vi.fn()}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );

    expect(screen.getByText("kagent-tool-server.k8s_get_resources")).toBeTruthy();
    expect(screen.queryByText(/"namespace": "default"/)).toBeNull();

    fireEvent.click(screen.getByTestId("conversation-approval-approve"));

    expect(onToolApproval).toHaveBeenCalledWith([
      { id: "approval-7", approved: true },
    ]);
  });

  it("collects an optional reason before sending a rejection", () => {
    const onToolApproval = vi.fn();
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={{
            kind: "tool_approval",
            taskId: "task-1",
            tools: [{ id: "approval-7", name: "delete_pod", args: {} }],
          }}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={onToolApproval}
          onUrlElicitation={vi.fn()}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );

    fireEvent.click(screen.getByTestId("conversation-approval-reject"));
    expect(onToolApproval).not.toHaveBeenCalled();
    // The visible label points at the field too, not only the aria-label.
    const label = screen.getByText("Deny reason", { selector: "label" }) as HTMLLabelElement;
    expect(label.control).toBe(screen.getByLabelText("Deny reason for delete_pod"));
    fireEvent.change(screen.getByLabelText("Deny reason for delete_pod"), {
      target: { value: "The production pod is still serving traffic" },
    });
    fireEvent.click(screen.getByTestId("conversation-approval-submit"));

    expect(onToolApproval).toHaveBeenCalledWith([
      {
        id: "approval-7",
        approved: false,
        rejectionReason: "The production pod is still serving traffic",
      },
    ]);
  });

  it("collects an independent decision for every concurrent invocation", () => {
    const onToolApproval = vi.fn();
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={{
            kind: "tool_approval",
            taskId: "task-1",
            tools: [
              { id: "approval-1", name: "read", args: {} },
              { id: "approval-2", name: "write", args: {} },
            ],
          }}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={onToolApproval}
          onUrlElicitation={vi.fn()}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );

    const allow = screen.getAllByRole("button", { name: "Allow" });
    const deny = screen.getAllByRole("button", { name: "Deny" });
    fireEvent.click(allow[0]);
    fireEvent.click(deny[1]);
    fireEvent.click(screen.getByTestId("conversation-approval-submit"));

    expect(onToolApproval).toHaveBeenCalledWith([
      { id: "approval-1", approved: true },
      { id: "approval-2", approved: false },
    ]);
  });

  it("shows a call's URL elicitation with its link and approves it as done", () => {
    const onToolApproval = vi.fn();
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={{
            kind: "tool_approval",
            taskId: "task-1",
            tools: [
              {
                id: "approval-1",
                name: "whoami",
                args: {},
                urlElicitation: { server: "github", message: "Sign in to github", url: SIGN_IN_URL },
              },
              { id: "approval-2", name: "write", args: {} },
            ],
          }}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={onToolApproval}
          onUrlElicitation={vi.fn()}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );

    expect(screen.getByText("Sign in to github")).toBeTruthy();
    expect(screen.getByText(/github asks you to open a link/)).toBeTruthy();
    const link = screen.getByRole("link", { name: /open link/i });
    expect(link.getAttribute("href")).toBe(SIGN_IN_URL);
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");

    fireEvent.click(screen.getByRole("button", { name: /done/i }));
    fireEvent.click(screen.getByRole("button", { name: "Allow" }));
    fireEvent.click(screen.getByTestId("conversation-approval-submit"));

    expect(onToolApproval).toHaveBeenCalledWith([
      { id: "approval-1", approved: true },
      { id: "approval-2", approved: true },
    ]);
  });
});

describe("AskUserPrompt URL elicitation", () => {
  function renderElicitation(onUrlElicitation = vi.fn()) {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={{
            kind: "url_elicitation",
            taskId: "task-1",
            requestId: "confirm-1",
            server: "github",
            message: "Sign in to github",
            url: SIGN_IN_URL,
          }}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={vi.fn()}
          onUrlElicitation={onUrlElicitation}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );
    return onUrlElicitation;
  }

  it("names the server, opens its link in a new tab and accepts once finished", () => {
    const onUrlElicitation = renderElicitation();

    expect(screen.getByText(/github asks you to open a link/)).toBeTruthy();
    expect(screen.getByText("Sign in to github")).toBeTruthy();
    const link = screen.getByRole("link", { name: /open link/i });
    expect(link.getAttribute("href")).toBe(SIGN_IN_URL);
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");

    fireEvent.click(screen.getByTestId("conversation-url-elicitation-accept"));
    fireEvent.click(screen.getByTestId("conversation-url-elicitation-accept"));

    expect(onUrlElicitation).toHaveBeenCalledTimes(1);
    expect(onUrlElicitation).toHaveBeenCalledWith("accept");
    expect(screen.getByTestId("conversation-url-elicitation-decline").hasAttribute("disabled")).toBe(true);
  });

  it("declines", () => {
    const onUrlElicitation = renderElicitation();

    fireEvent.click(screen.getByTestId("conversation-url-elicitation-decline"));

    expect(onUrlElicitation).toHaveBeenCalledWith("decline");
  });

  it("never renders a javascript: URL from the wire as a link", () => {
    const request = readHitlRequest(
      "task-1",
      {
        [HITL_EXTENSION_URI]: {
          type: "url_elicitation_request",
          id: "confirm-1",
          server: "github",
          url: "javascript:alert(1)",
        },
      },
      [HITL_EXTENSION_URI],
    );
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <AskUserPrompt
          request={request!}
          isBusy={false}
          onAnswer={vi.fn()}
          onToolApproval={vi.fn()}
          onUrlElicitation={vi.fn()}
          onDismiss={vi.fn()}
        />
      </ThemeProvider>,
    );

    expect(request?.kind).toBe("unknown");
    expect(screen.queryByRole("link")).toBeNull();
    expect(document.body.innerHTML).not.toContain("javascript:");
  });
});
