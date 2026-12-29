import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { ConfigProvider } from "antd";
import { RouterProvider, createMemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { pauseTyping, useTypingTimers } from "@/components/form/typingPause.testing";
import { themeFor } from "@/theme/theme";
import { AgentFormPage } from "./AgentFormPage";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  success: vi.fn(),
  egressPolicies: [] as { name: string }[],
  agent: {
    namespace: "kagent",
    name: "helper",
    resource: {
      metadata: { namespace: "kagent", name: "helper", resourceVersion: "3" },
      spec: {
        template: { ref: { name: "shared-brain" } },
        harnessRef: { name: "kagent-default" },
        egressPolicyRefs: undefined as { group?: string; kind?: string; name: string }[] | undefined,
      },
    },
  },
}));

const list = <T,>(data: T[]) => ({ data, isLoading: false, error: undefined });

vi.mock("react-hot-toast", () => ({ default: { success: mocks.success } }));
vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  apiClient: { agentBuildingBlocks: { createAgent: mocks.create, updateAgent: mocks.update } },
  useAgent: (namespace?: string, name?: string) =>
    namespace && name ? { data: mocks.agent, error: undefined } : { data: undefined, error: undefined },
  useAgentTemplates: () => list([
    { name: "shared-brain", resource: { spec: { modelConfig: { name: "default-model-config" } } } },
    { name: "catalog-brain", resource: { spec: { modelConfig: { kind: "Model", name: "gpt-5" } } } },
    { name: "other", resource: { spec: {} } },
  ]),
  useHarnesses: () => list([{ name: "kagent-default", runtime: "kagent" }, { name: "fast-lane", runtime: "codex" }]),
  useNamespaceEgressPolicies: () => list(mocks.egressPolicies),
  useInvalidateAgents: () => () => Promise.resolve(),
  useModel: () => ({ data: undefined, error: undefined }),
  useModels: () => list([]),
  useCatalogModels: () => ({ data: { configured: false, entries: [] }, isLoading: false, error: undefined }),
  useCatalogMcpServers: () => ({ data: { configured: false, entries: [] }, isLoading: false, error: undefined }),
  useMcpServers: () => list([]),
  useTools: () => list([]),
  useNamespaces: () => list([{ name: "kagent" }, { name: "team-a" }]),
}));

function renderAt(path: string) {
  const router = createMemoryRouter(
    [
      { path: "/agents", element: <p>Agent list</p> },
      { path: "/agents/new", element: <AgentFormPage /> },
      { path: "/agents/:namespace/:name/edit", element: <AgentFormPage /> },
    ],
    { initialEntries: [path] },
  );
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <RouterProvider router={router} />
      </ConfigProvider>
    </ThemeProvider>,
  );
  return router;
}

// An input event, as typing sends: it also marks the field touched.
const type = (testId: string, value: string) =>
  fireEvent.input(screen.getByTestId(testId), { target: { value } });

function choose(testId: string, option: string) {
  fireEvent.mouseDown(within(screen.getByTestId(testId)).getByRole("combobox"));
  fireEvent.click(screen.getByTitle(option));
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.agent.resource.spec.egressPolicyRefs = undefined;
  mocks.egressPolicies = [];
});

afterEach(() => vi.useRealTimers());

describe("agent create form", () => {
  it("shows a back link and marks every field required or optional", () => {
    renderAt("/agents/new");
    expect(screen.getByTestId("form-back-link")).toHaveTextContent("Agents");
    // Name, Namespace, Harness, Agent template.
    expect(screen.getAllByTestId("field-required")).toHaveLength(4);
    // Egress policies.
    expect(screen.getAllByTestId("field-optional")).toHaveLength(1);
    expect(screen.getByText("Use existing")).toBeInTheDocument();
    expect(screen.getByText("Define here")).toBeInTheDocument();
  });

  it("picks the namespace, harness and template from dropdowns", () => {
    renderAt("/agents/new");
    for (const id of ["agent-form-namespace", "agent-form-harness-ref", "agent-form-template-ref"]) {
      expect(screen.getByTestId(id)).toHaveClass("ant-select");
    }
    expect(screen.getByTestId("agent-form-harness-ref")).toHaveTextContent("kagent-default");
  });

  it("holds Create back until the form is valid, and flags a field once it is left", () => {
    renderAt("/agents/new");
    const submit = screen.getByTestId("agent-form-submit");
    expect(submit).toHaveAttribute("aria-disabled", "true");
    expect(submit).toHaveAccessibleDescription("A name is required. 1 more field needs a fix.");
    expect(screen.queryByText("A name is required.")).not.toBeInTheDocument();

    fireEvent.blur(screen.getByTestId("agent-form-name"));
    expect(screen.getByTestId("agent-form-name")).toHaveAccessibleDescription(/A name is required\.$/);
    expect(screen.queryByText("Choose an agent template.")).not.toBeInTheDocument();

    // A press on the held-back button shows every problem and moves to the first.
    fireEvent.click(submit);
    expect(mocks.create).not.toHaveBeenCalled();
    expect(screen.getByText("Choose an agent template.")).toBeInTheDocument();
    expect(screen.getByTestId("agent-form-name")).toHaveFocus();

    type("agent-form-name", "helper");
    choose("agent-form-template-ref", "shared-brain");
    expect(submit).not.toHaveAttribute("aria-disabled");
    expect(screen.queryByTestId("agent-form-blocked")).not.toBeInTheDocument();
  });

  it("takes a template whose model is in the catalog as one that has a model", () => {
    renderAt("/agents/new");
    type("agent-form-name", "helper");
    choose("agent-form-template-ref", "catalog-brain");
    expect(screen.getByTestId("agent-form-submit")).not.toHaveAttribute("aria-disabled");
  });

  it("holds Create back for a chosen template with no model on a built-in harness", () => {
    renderAt("/agents/new");
    type("agent-form-name", "helper");
    choose("agent-form-template-ref", "other");
    const template = within(screen.getByTestId("agent-form-template-ref")).getByRole("combobox");
    fireEvent.blur(template);
    expect(template).toHaveAccessibleDescription(/This template has no model\. Built-in harnesses need one\.$/);
    expect(screen.getByTestId("agent-form-submit")).toHaveAttribute("aria-disabled", "true");
  });

  it("requires a model under the template defined here, and flags it on that field", () => {
    renderAt("/agents/new");
    type("agent-form-name", "helper");
    fireEvent.click(screen.getByText("Define here"));
    expect(screen.getByTestId("agent-form-submit")).toHaveAttribute("aria-disabled", "true");

    const model = within(screen.getByTestId("template-form-model")).getByRole("combobox");
    fireEvent.blur(model);
    expect(model).toHaveAttribute("aria-invalid", "true");
    expect(model).toHaveAccessibleDescription(/Choose a model configuration\.$/);
    expect(mocks.create).not.toHaveBeenCalled();
  });

  it("creates the agent, shows the toast and lands on the list", async () => {
    mocks.create.mockImplementation(async (input: { name: string }) => ({ name: input.name }));
    renderAt("/agents/new");
    type("agent-form-name", "helper");
    choose("agent-form-template-ref", "shared-brain");
    fireEvent.click(screen.getByTestId("agent-form-submit"));

    expect(await screen.findByText("Agent list")).toBeInTheDocument();
    expect(mocks.create).toHaveBeenCalledWith({
      namespace: "kagent",
      name: "helper",
      resource: {
        metadata: { namespace: "kagent", name: "helper" },
        spec: { template: { ref: { name: "shared-brain" } }, harnessRef: { name: "kagent-default" } },
      },
    });
    expect(mocks.success).toHaveBeenCalledWith("Created agent helper");
  });

  it("accepts a dotted name, as the API does, and refuses capitals", async () => {
    useTypingTimers();
    mocks.create.mockImplementation(async (input: { name: string }) => ({ name: input.name }));
    renderAt("/agents/new");
    choose("agent-form-template-ref", "shared-brain");
    type("agent-form-name", "Team.Helper.");
    expect(screen.getByTestId("agent-form-name")).toHaveValue("team.helper.");
    pauseTyping();
    expect(screen.getByTestId("agent-form-name")).toHaveAccessibleDescription(/lowercase letters, numbers, hyphens and dots/);
    expect(screen.getByTestId("agent-form-submit")).toHaveAttribute("aria-disabled", "true");

    type("agent-form-name", "team.helper");
    fireEvent.click(screen.getByTestId("agent-form-submit"));
    expect(await screen.findByText("Agent list")).toBeInTheDocument();
    expect(mocks.create).toHaveBeenCalledWith(expect.objectContaining({ name: "team.helper" }));
  });

  it("explains a failed create above the buttons and keeps the form", async () => {
    mocks.create.mockRejectedValue(new Error("boom"));
    renderAt("/agents/new");
    type("agent-form-name", "helper");
    choose("agent-form-template-ref", "shared-brain");
    fireEvent.click(screen.getByTestId("agent-form-submit"));
    expect(await screen.findByText("boom")).toBeInTheDocument();
    expect(screen.getByTestId("agent-form-error")).toHaveTextContent("The agent was not created");
    expect(mocks.success).not.toHaveBeenCalled();
  });

  it("leaves a clean form without asking", async () => {
    renderAt("/agents/new");
    fireEvent.click(screen.getByTestId("agent-form-cancel"));
    expect(await screen.findByText("Agent list")).toBeInTheDocument();
  });

  it("asks before a dirty form is left, and Discard leaves", async () => {
    const router = renderAt("/agents/new");
    type("agent-form-name", "helper");
    fireEvent.click(screen.getByTestId("form-back-link"));
    expect(await screen.findByTestId("agent-form-discard-body")).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/agents/new");
    fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(await screen.findByText("Agent list")).toBeInTheDocument();
  });
});

describe("agent edit form", () => {
  it("keeps the name fixed, saves the change and shows the toast", async () => {
    mocks.update.mockImplementation(async (input: { name: string }) => ({ name: input.name }));
    renderAt("/agents/kagent/helper/edit");
    expect(screen.getByTestId("agent-form-name")).toBeDisabled();
    choose("agent-form-harness-ref", "fast-lane");
    fireEvent.click(screen.getByTestId("agent-form-submit"));

    expect(await screen.findByText("Agent list")).toBeInTheDocument();
    expect(mocks.update).toHaveBeenCalledWith({
      namespace: "kagent",
      name: "helper",
      resource: {
        metadata: { namespace: "kagent", name: "helper", resourceVersion: "3" },
        spec: { template: { ref: { name: "shared-brain" } }, harnessRef: { name: "fast-lane" } },
      },
    });
    expect(mocks.success).toHaveBeenCalledWith("Saved agent helper");
  });

  // A ref to another kind must not show as, or turn into, a same-named EgressPolicy.
  it("keeps a reference to another kind out of the policy picker and saves it unchanged", async () => {
    const grant = { group: "example.com", kind: "Grant", name: "search" };
    const registries = { group: "api.kagent.dev", kind: "EgressPolicy", name: "registries" };
    mocks.agent.resource.spec.egressPolicyRefs = [grant, registries];
    mocks.egressPolicies = [{ name: "search" }, { name: "registries" }, { name: "tickets" }];
    mocks.update.mockImplementation(async (input: { name: string }) => ({ name: input.name }));
    renderAt("/agents/kagent/helper/edit");
    const picker = screen.getByTestId("agent-form-egress-refs");
    expect(within(picker).getByTitle("registries")).toBeInTheDocument();
    expect(within(picker).queryByTitle("search")).not.toBeInTheDocument();

    choose("agent-form-egress-refs", "tickets");
    // Names are unique across kinds, so the same-named EgressPolicy cannot be picked.
    expect(screen.getByTitle("search")).toHaveClass("ant-select-item-option-disabled");
    fireEvent.click(screen.getByTestId("agent-form-submit"));

    expect(await screen.findByText("Agent list")).toBeInTheDocument();
    expect(mocks.update.mock.calls[0][0].resource.spec.egressPolicyRefs).toEqual([
      registries,
      { name: "tickets" },
      grant,
    ]);
  });
});
