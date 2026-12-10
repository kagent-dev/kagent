import { render, screen } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Agent, AgentInstance, ApiResource } from "@/api";
import { ApiError } from "@/api/ApiError";
import { themeFor } from "@/theme/theme";
import { ConversationDetailsModal } from "./ConversationDetailsModal";

const { useAgent } = vi.hoisted(() => ({ useAgent: vi.fn() }));

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  useAgent,
}));

const INSTANCE: AgentInstance = {
  id: "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44",
  name: "Triage",
  creator: "",
  agent: "kagent/k8s",
  state: "ready",
  operation: "unspecified",
  createdAt: "",
  updatedAt: "",
};

function agentWith(egressPolicyRefs?: { name: string; group?: string; kind?: string }[]): Agent {
  return {
    ref: "kagent/k8s",
    namespace: "kagent",
    name: "k8s",
    resource: {
      metadata: { name: "k8s" },
      spec: { template: { ref: { name: "k8s" } }, harnessRef: { name: "default" }, egressPolicyRefs },
    },
  } as Agent;
}

function resource<T>(data: T | undefined, error?: ApiError): ApiResource<T> {
  return { data, error, isLoading: false, isValidating: false, isEmpty: false, refresh: async () => {} };
}

function renderModal(instance: { data?: AgentInstance; error?: ApiError }) {
  return render(
    <ThemeProvider theme={themeFor("light")}>
      <MemoryRouter>
        <ConversationDetailsModal instance={instance} open onClose={() => {}} />
      </MemoryRouter>
    </ThemeProvider>,
  );
}

afterEach(() => vi.clearAllMocks());

describe("ConversationDetailsModal", () => {
  it("says a failure with neither a reason nor a message is empty, rather than rendering a blank alert", () => {
    // Given a record whose failure carries nothing
    useAgent.mockReturnValue(resource(agentWith()));

    // When its details are opened
    renderModal({ data: { ...INSTANCE, state: "failed", failure: {} } });

    // Assert that the alert says so
    const failure = screen.getByTestId("instance-failure");
    expect(failure).toHaveTextContent("The controller reported a failure");
    expect(failure).toHaveTextContent("no reason or message");
  });

  it.each([
    { name: "lists the agent's egress policies", agent: resource(agentWith([{ name: "web" }])), shows: "web" },
    { name: "names a reference of another kind without linking it", agent: resource(agentWith([{ name: "edge", group: "example.com", kind: "Gateway" }])), shows: "Gateway/edge" },
    { name: "says None when the agent has none", agent: resource(agentWith([])), shows: "None" },
    { name: "says Not reported when the agent cannot be read", agent: resource<Agent>(undefined, new ApiError("boom", { kind: "http", url: "x", status: 500 })), shows: "Not reported" },
  ])("$name", ({ agent, shows }) => {
    // Given the agent this conversation belongs to
    useAgent.mockReturnValue(agent);

    // When its details are opened
    renderModal({ data: INSTANCE });

    // Assert that the egress row reports it
    const row = screen.getByText("Egress policies").closest("tr");
    expect(row).toHaveTextContent(shows);
  });

  it("keeps the record on screen when a re-read fails", () => {
    // Given a record already read, then a failed refresh
    useAgent.mockReturnValue(resource(agentWith()));

    // When its details are opened
    renderModal({ data: INSTANCE, error: new ApiError("unavailable", { kind: "http", url: "x", status: 503 }) });

    // Assert that the error sits above the fields rather than replacing them
    expect(screen.getByTestId("conversation-details-error")).toHaveTextContent("unavailable");
    expect(screen.getByTestId("conversation-details-fields")).toHaveTextContent(INSTANCE.id);
  });
});
