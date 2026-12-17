import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { MemoryRouter } from "react-router-dom";
import { SWRConfig } from "swr";
import { afterEach, expect, it, vi } from "vitest";
import { Code, ConnectError, createRouterTransport, type ServiceImpl } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { AccessRequestSchema, AccessRequestService, type GrantForSessionRequest } from "@/generated/kagent/api/v1/access_requests_pb";
import { setApiTransport } from "@/api/transport";
import type { ConversationDataPart } from "@/api";
import { themeFor } from "@/theme/theme";
import { AccessRequestCard } from "./AccessRequestCard";
import { ReportBlockerContext } from "./reportBlocker";

const { copyText } = vi.hoisted(() => ({ copyText: vi.fn(() => Promise.resolve(true)) }));
vi.mock("@/components/common/copyText", () => ({ copyText }));

const ID = "e1f0c2a4-5b6d-4e7f-8a9b-000000000001";
const request = create(AccessRequestSchema, { id: ID, key: "https://api.github.com:443" });
const YAML = "apiVersion: api.kagent.dev/v1alpha3\nkind: EgressPolicy\n";
const RESUME = "You can reach https://api.github.com:443 now. Try again. If something else is blocked, call report_blocker.";
const pendingResult = () => resultPart({ result: { id: ID, status: "pending", message: "m" } });
/** A GetAccessRequest answer with one report from session s1. */
const detail = (sessionAccess: { unblocked?: boolean; canGrant?: boolean; droppedReason?: string }, extra: Record<string, unknown> = {}) =>
  ({ accessRequest: request, reports: [{ id: "r1", sessionId: "s1", sessionAccess }], agentPolicyYaml: YAML, ...extra });
const args = { target: "https://api.github.com/repos", reason: "I need the <b>releases</b>." };

afterEach(() => setApiTransport(undefined));

function resultPart(response: Record<string, unknown>): ConversationDataPart & { dataKind: "tool_result" } {
  return { kind: "data", dataKind: "tool_result", data: { id: "call-1", name: "report_blocker", response } };
}

function renderCard(part: ConversationDataPart & { dataKind: "tool_result" }, send?: (text: string) => Promise<void>,
  accessRequests: Partial<ServiceImpl<typeof AccessRequestService>> = {}, conversationId = "s1") {
  setApiTransport(createRouterTransport(({ service }) => service(AccessRequestService, accessRequests)));
  render(<ThemeProvider theme={themeFor("light")}>
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      <MemoryRouter>
        <ReportBlockerContext.Provider value={{ calls: new Map([["call-1", args]]), send }}>
          <AccessRequestCard part={part} role="agent" messageId="m1" conversationId={conversationId} />
        </ReportBlockerContext.Provider>
      </MemoryRouter>
    </SWRConfig>
  </ThemeProvider>);
}

it("allows for this session from the card, then resumes the agent with a message", async () => {
  let unblocked = false;
  const grants: GrantForSessionRequest[] = [];
  const send = vi.fn(() => Promise.resolve());
  renderCard(pendingResult(), send, {
    getAccessRequest: () => detail({ unblocked, canGrant: true }),
    grantForSession: (input) => {
      grants.push(input);
      unblocked = true;
      return {};
    },
  });
  expect(screen.getByTestId("access-request-card-reason").textContent).toBe(args.reason);

  fireEvent.click(await screen.findByRole("button", { name: "Allow for this session" }));
  await waitFor(() => expect(screen.getByTestId("access-request-card")).toHaveAttribute("data-state", "allowed"));
  expect(grants.map(({ accessRequestId, sessionId }) => ({ accessRequestId, sessionId }))).toEqual([{ accessRequestId: ID, sessionId: "s1" }]);
  expect(screen.getByTestId("access-request-card-heading")).toHaveTextContent("Access allowed");
  expect(screen.queryByRole("button", { name: "Allow for agent" })).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Resume" }));
  expect(send).toHaveBeenCalledWith(RESUME);
  expect(screen.getByRole("button", { name: "Resume" })).toBeDisabled();
});

it("reveals the agent YAML with its warning, and copies it", async () => {
  renderCard(pendingResult(), undefined, {
    getAccessRequest: () => detail({ canGrant: true }, { warning: "metrics.svc is inside the cluster." }),
  });
  const allowAgent = await screen.findByRole("button", { name: "Allow for agent" });
  expect(screen.getByTestId("access-request-card-warning")).toHaveTextContent("metrics.svc is inside the cluster.");
  expect(screen.queryByTestId("access-request-card-yaml")).not.toBeInTheDocument();

  fireEvent.click(allowAgent);
  expect(allowAgent).toHaveAttribute("aria-expanded", "true");
  expect(screen.getByTestId("access-request-card-yaml")).toHaveTextContent("kind: EgressPolicy");
  fireEvent.click(screen.getByRole("button", { name: "Copy" }));
  await waitFor(() => expect(copyText).toHaveBeenCalledWith(YAML));
});

it("asks for someone who can update the agent when the caller cannot grant", async () => {
  renderCard(pendingResult(), undefined, { getAccessRequest: () => detail({ canGrant: false }) });
  expect(await screen.findByTestId("access-request-card-cannot-grant"))
    .toHaveTextContent("Ask someone who can update this agent to apply the YAML.");
  expect(screen.queryByRole("button", { name: "Allow for this session" })).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Allow for agent" })).toBeInTheDocument();
});

it("says so when nothing can allow the target", async () => {
  renderCard(pendingResult(), undefined, { getAccessRequest: () => detail({ canGrant: false }, { agentPolicyYaml: "" }) });
  expect(await screen.findByTestId("access-request-card-cannot-grant")).toHaveTextContent("This target can't be allowed.");
  expect(screen.getByTestId("access-request-card")).toHaveAttribute("data-state", "pending");
  expect(screen.queryAllByRole("button")).toHaveLength(0);
});

it("retries a failed session grant from the card", async () => {
  let unblocked = false;
  const grants: GrantForSessionRequest[] = [];
  renderCard(pendingResult(), undefined, {
    getAccessRequest: () => detail({ unblocked, canGrant: true }),
    grantForSession: (input) => {
      grants.push(input);
      unblocked = true;
      if (grants.length === 1) throw new ConnectError("The session grant is stored, but its runtime did not take it yet.", Code.Unavailable);
      return {};
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Allow for this session" }));
  expect(await screen.findByTestId("access-request-card-action-error")).toHaveTextContent("its runtime did not take it yet");

  // The button's loading icon never finishes leaving in jsdom, so it is found by test id.
  expect(screen.getByTestId("access-request-card-retry")).toHaveTextContent("Try again");
  // Antd ignores clicks until its loading state clears, which lags the prop.
  await waitFor(() => expect(screen.getByTestId("access-request-card-retry")).not.toHaveClass("ant-btn-loading"));
  fireEvent.click(screen.getByTestId("access-request-card-retry"));
  await waitFor(() => expect(grants).toHaveLength(2));
  await waitFor(() => expect(screen.queryByTestId("access-request-card-action-error")).not.toBeInTheDocument());
  expect(grants.map(({ sessionId }) => sessionId)).toEqual(["s1", "s1"]);
  expect(screen.getByTestId("access-request-card")).toHaveAttribute("data-state", "allowed");
});

it("stays pending when only another session is unblocked", async () => {
  renderCard(pendingResult(), undefined, {
    getAccessRequest: () => ({ accessRequest: request, agentPolicyYaml: YAML,
      reports: [{ id: "r1", sessionId: "s1", sessionAccess: { canGrant: true } }, { id: "r2", sessionId: "s2", sessionAccess: { unblocked: true } }] }),
  });
  expect(await screen.findByRole("button", { name: "Allow for this session" })).toBeInTheDocument();
  expect(screen.getByTestId("access-request-card")).toHaveAttribute("data-state", "pending");
});

it("cannot resume while the conversation cannot take a message", async () => {
  renderCard(pendingResult(), undefined, { getAccessRequest: () => detail({ unblocked: true }) });
  expect(await screen.findByRole("button", { name: "Resume" })).toBeDisabled();
});

it("shows this session's stored report when the transcript lacks the call", async () => {
  const part = resultPart({ result: { id: ID, status: "pending", message: "m" } });
  part.data.id = "call-from-an-older-transcript";
  renderCard(part, undefined, {
    getAccessRequest: () => ({ accessRequest: request, reports: [
      { sessionId: "s0", target: "https://api.github.com/other", reason: "Another session's reason." },
      { sessionId: "s1", target: "https://api.github.com/mine", reason: "This session's reason." },
    ] }),
  });
  expect(await screen.findByTestId("access-request-card-reason")).toHaveTextContent("This session's reason.");
  expect(screen.getByTestId("access-request-card-target")).toHaveTextContent("https://api.github.com/mine");
});

it("shows a report with no request as text only, without asking the API", () => {
  const getAccessRequest = vi.fn();
  renderCard(resultPart({ result: { kind: "egress", status: "not_grantable", message: "No grant can allow this target." } }), undefined, { getAccessRequest });
  expect(screen.getByTestId("access-request-card-heading")).toHaveTextContent("Can't be granted");
  expect(screen.getByTestId("access-request-card-target")).toHaveTextContent(args.target);
  expect(screen.getByTestId("access-request-card-message")).toHaveTextContent("No grant can allow this target.");
  expect(screen.queryAllByRole("button")).toHaveLength(0);
  expect(getAccessRequest).not.toHaveBeenCalled();
});

it("falls back to the tool card for a result that is not the tool's JSON", () => {
  renderCard(resultPart({ result: "session report limit reached", isError: true }));
  expect(screen.queryByTestId("access-request-card")).not.toBeInTheDocument();
  expect(screen.getByTestId("conversation-tool-call")).toHaveAttribute("data-status", "failed");
  expect(screen.getByTestId("conversation-tool-error")).toHaveTextContent("session report limit reached");
});
