import { useEffect } from "react";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ThemeProvider } from "@emotion/react";
import { ConfigProvider } from "antd";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Agent, AgentInstance, ApiResource } from "@/api";
import { ApiError } from "@/api/ApiError";
import { AppExtensionsProvider, type AppExtensionConfig } from "@/appExtensions";
import { themeFor } from "@/theme/theme";
import { ConversationDetailsModal } from "./ConversationDetailsModal";

const { useAgent, useExtensionAgentLinks } = vi.hoisted(() => ({
  useAgent: vi.fn(),
  useExtensionAgentLinks: vi.fn(() => ({})),
}));

vi.mock("@/appExtensions/hooks", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/appExtensions/hooks")>()),
  useExtensionAgentLinks,
}));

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

function agentWith(egressPolicyRefs?: { name: string; group?: string; kind?: string }[], template = "k8s"): Agent {
  return {
    ref: "kagent/k8s",
    namespace: "kagent",
    name: "k8s",
    resource: {
      metadata: { name: "k8s" },
      spec: { template: { ref: { name: template } }, harnessRef: { name: "default" }, egressPolicyRefs },
    },
  } as Agent;
}

function resource<T>(data: T | undefined, error?: ApiError): ApiResource<T> {
  return { data, error, isLoading: false, isValidating: false, isEmpty: false, refresh: async () => {} };
}

/** Shows where a followed link landed and the way back it was handed. */
function Landed() {
  const location = useLocation();
  return <output data-testid="landed">{JSON.stringify({ path: location.pathname, from: (location.state as { from?: string } | null)?.from })}</output>;
}

function renderModal(
  instance: { data?: AgentInstance; error?: ApiError; refresh?: () => Promise<void> },
  at = "/",
  back?: { from: string; fromLabel: string },
) {
  return render(
    <ThemeProvider theme={themeFor("light")}>
      <MemoryRouter initialEntries={[at]}>
        <Routes>
          <Route path="/harnesses/:namespace/:name" element={<Landed />} />
          <Route path="*" element={<ConversationDetailsModal instance={instance} open onClose={() => {}} back={back} />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
}

afterEach(() => {
  vi.clearAllMocks();
  useExtensionAgentLinks.mockReturnValue({});
});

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
    { name: "names a reference of another kind without linking it", agent: resource(agentWith([{ name: "edge", group: "example.com", kind: "Gateway" }])), shows: "example.com/Gateway/edge" },
    { name: "names an EgressPolicy from another group by its group", agent: resource(agentWith([{ name: "edge", group: "example.com", kind: "EgressPolicy" }])), shows: "example.com/EgressPolicy/edge" },
    { name: "names a reference with a group and no kind by its group", agent: resource(agentWith([{ name: "edge", group: "example.com" }])), shows: "example.com/EgressPolicy/edge" },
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

  it("offers Try again on a failed read, and it reads again", async () => {
    // Given a failed read that can be retried
    useAgent.mockReturnValue(resource(agentWith()));
    const refresh = vi.fn(async () => {});
    renderModal({ data: INSTANCE, error: new ApiError("unavailable", { kind: "http", url: "x", status: 503 }), refresh });

    // When Try again is pressed
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));

    // Assert that the record is read once more
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("offers no Try again when there is no way to read again", () => {
    // Given a failed read with no refresh
    useAgent.mockReturnValue(resource(agentWith()));

    // When its details are opened
    renderModal({ data: INSTANCE, error: new ApiError("unavailable", { kind: "http", url: "x", status: 503 }) });

    // Assert that the error offers no retry
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
  });

  it.each([
    { name: "says the conversation was not found on a 404", status: 404, shows: "instance-not-found", hides: "conversation-details-error" },
    { name: "shows the error, not a skeleton, when the first read fails", status: 500, shows: "conversation-details-error", hides: "instance-loading" },
  ])("$name", ({ status, shows, hides }) => {
    // Given a first read that failed, so there is no record
    useAgent.mockReturnValue(resource<Agent>(undefined));

    // When its details are opened
    renderModal({ error: new ApiError("failed", { kind: "http", url: "x", status }) });

    // Assert that the dialog says which, rather than loading forever
    expect(screen.getByTestId(shows)).toBeInTheDocument();
    expect(screen.queryByTestId(hides)).not.toBeInTheDocument();
  });

  it("holds the Template and Harness rows with … while the Agent is read", () => {
    // Given an Agent still being read
    useAgent.mockReturnValue(resource<Agent>(undefined));

    // When its details are opened
    renderModal({ data: INSTANCE });

    // Assert that both rows are already there, so nothing below them moves when it arrives
    expect(screen.getByText("Agent template").closest("tr")).toHaveTextContent("…");
    expect(screen.getByText("Harness").closest("tr")).toHaveTextContent("…");
  });

  it("offers All agents when the conversation cannot be opened", () => {
    // Given a conversation the controller does not find
    useAgent.mockReturnValue(resource<Agent>(undefined));

    // When its details are opened
    renderModal({ error: new ApiError("missing", { kind: "http", url: "x", status: 404 }) });

    // Assert that there is somewhere to go other than Escape
    expect(screen.getByRole("link", { name: "All agents" })).toHaveAttribute("href", "/agents");
  });

  it("hands a linked resource the caller's way back, when it gives one", async () => {
    // Given a dialog whose caller cannot reopen it from the address
    useAgent.mockReturnValue(resource(agentWith()));
    renderModal({ data: INSTANCE }, "/", { from: "/agents/kagent/k8s", fromLabel: "Back" });

    // When the harness link is followed
    await userEvent.click(screen.getByTestId("instance-harness-link"));

    // Assert that Back returns to the caller rather than to a closed dialog
    expect(JSON.parse(screen.getByTestId("landed").textContent ?? "{}")).toEqual({
      path: "/harnesses/kagent/default",
      from: "/agents/kagent/k8s",
    });
  });

  it("keys references by kind as well as name, so two that share a name both show", () => {
    // Given an agent with an EgressPolicy and a Gateway both named web
    useAgent.mockReturnValue(resource(agentWith([{ name: "web" }, { name: "web", group: "example.com", kind: "Gateway" }])));
    const warn = vi.spyOn(console, "error").mockImplementation(() => {});

    // When its details are opened
    renderModal({ data: INSTANCE });

    // Assert that both render and React saw no duplicate key
    const row = screen.getByText("Egress policies").closest("tr");
    expect(row).toHaveTextContent("web");
    expect(row).toHaveTextContent("example.com/Gateway/web");
    expect(warn.mock.calls.flat().join(" ")).not.toMatch(/same key/);
    warn.mockRestore();
  });

  it.each([
    {
      name: "returns to the app's conversation, keeping only the mock scenario",
      links: {},
      at: "/agents/kagent/k8s?tab=conversations&mock=ok",
      from: `/agents/${INSTANCE.id}/conversation?mock=ok&details=`,
    },
    {
      name: "returns to the conversation where a distribution serves it, address unchanged",
      links: { conversation: (ref: { id: string }) => `/product/chat?instance=${ref.id}` },
      at: "/?mock=ok",
      from: `/product/chat?instance=${INSTANCE.id}`,
    },
  ])("the way back from a linked resource $name", async ({ links, at, from }) => {
    // Given the dialog open where a reader opened it
    useAgent.mockReturnValue(resource(agentWith()));
    useExtensionAgentLinks.mockReturnValue(links);
    renderModal({ data: INSTANCE }, at);

    // When the harness link is followed
    await userEvent.click(screen.getByTestId("instance-harness-link"));

    // Assert that the harness page is handed a way back to this record, open
    expect(JSON.parse(screen.getByTestId("landed").textContent ?? "{}")).toEqual({
      path: "/harnesses/kagent/default",
      from,
    });
  });
});

describe("ConversationDetailsModal sections and reopening", () => {
  const slotTestId = "extension-slot-app_agents_agentConversation_conversationDetails_sections";

  function dialog(open: boolean, extensions: readonly AppExtensionConfig[]) {
    return (
      <AppExtensionsProvider extensions={extensions}>
        <ThemeProvider theme={themeFor("light")}>
          {/* jsdom never ends the closing fade, so the dialog would never finish closing. */}
          <ConfigProvider theme={{ token: { motion: false } }}>
            <MemoryRouter>
              <ConversationDetailsModal
                instance={{ data: { ...INSTANCE, preparedRevision: "sha256:abc" } }}
                open={open}
                onClose={() => {}}
              />
            </MemoryRouter>
          </ConfigProvider>
        </ThemeProvider>
      </AppExtensionsProvider>
    );
  }

  it("shows a section below the fields, told which conversation it is about", () => {
    // Given an extension with a section that prints its context
    useAgent.mockReturnValue(resource(agentWith()));
    const extension: AppExtensionConfig = {
      id: "example",
      name: "Example",
      slots: {
        app_agents_agentConversation_conversationDetails_sections: (context) => <output>{JSON.stringify(context)}</output>,
      },
    };

    // When the details are opened
    render(dialog(true, [extension]));

    // Assert that it has the conversation's context and follows the fields
    const slot = screen.getByTestId(slotTestId);
    expect(JSON.parse(slot.textContent ?? "")).toEqual({
      instanceId: INSTANCE.id,
      agent: "kagent/k8s",
      preparedRevision: "sha256:abc",
    });
    const fields = screen.getByTestId("conversation-details-fields");
    expect(fields.compareDocumentPosition(slot) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("mounts a section again each time the dialog opens", async () => {
    // Given an open dialog with a section that counts its mounts
    useAgent.mockReturnValue(resource(agentWith()));
    const mounted = vi.fn();
    const extension: AppExtensionConfig = {
      id: "example",
      name: "Example",
      slots: {
        app_agents_agentConversation_conversationDetails_sections: function Section() {
          useEffect(() => mounted(), []);
          return <span>section</span>;
        },
      },
    };
    const { rerender } = render(dialog(true, [extension]));
    expect(mounted).toHaveBeenCalledTimes(1);

    // When it is closed and opened again
    rerender(dialog(false, [extension]));
    await waitFor(() => expect(screen.queryByText("section")).not.toBeInTheDocument());
    rerender(dialog(true, [extension]));

    // Assert that the section started afresh
    expect(mounted).toHaveBeenCalledTimes(2);
  });

  it("does not bring back a rename left open when the dialog closed", async () => {
    // Given a rename open over the details
    useAgent.mockReturnValue(resource(agentWith()));
    const { rerender } = render(dialog(true, []));
    await userEvent.click(screen.getByRole("button", { name: /rename/i }));
    expect(screen.getAllByRole("dialog")).toHaveLength(2);

    // When the details are closed and opened again
    rerender(dialog(false, []));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    rerender(dialog(true, []));

    // Assert that only the details are open
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
  });

  it("adds nothing when no extension contributes a section", () => {
    // Given no extensions
    useAgent.mockReturnValue(resource(agentWith()));

    // When the details are opened
    render(dialog(true, []));

    // Assert that nothing shows after the fields, not even the gap for an empty item
    expect(screen.queryByTestId(slotTestId)).not.toBeInTheDocument();
    const fields = screen.getByTestId("conversation-details-fields");
    const after = fields.closest(".ant-space-item")?.nextElementSibling;
    expect(after).toBeEmptyDOMElement();
    expect(after).not.toBeVisible();
  });
});
