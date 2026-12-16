import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { RouterProvider, createMemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { KAGENT_API_VERSION } from "@/api/grpc/wire";
import { themeFor } from "@/theme/theme";
import { EgressPolicyEditPage, EgressPolicyNewPage } from "./EgressPolicyFormPages";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  toastSaved: vi.fn(),
  policy: undefined as unknown,
}));

vi.mock("@/components/form/saveToast", () => ({ toastSaved: mocks.toastSaved }));
vi.mock("@/api", async (original) => ({
  ...(await original<typeof import("@/api")>()),
  apiClient: { egressPolicies: { create: mocks.create, update: mocks.update } },
  useNamespaces: () => ({ data: [{ name: "kagent" }], isLoading: false, error: undefined }),
  useInvalidateEgressPolicies: () => async () => {},
  useEgressPolicy: () => ({ data: mocks.policy, error: undefined, refresh: async () => {} }),
}));

const existing = {
  ref: "kagent/github",
  namespace: "kagent",
  name: "github",
  resource: {
    apiVersion: KAGENT_API_VERSION,
    kind: "EgressPolicy",
    metadata: { name: "github", namespace: "kagent", resourceVersion: "7" },
    spec: { destinations: [{ origin: "https://api.github.com" }, { origin: "https://uploads.github.com" }] },
  },
};

function renderAt(entry: string) {
  const router = createMemoryRouter(
    [
      { path: "/policies", element: <p>Policies list</p> },
      { path: "/policies/egress/new", element: <EgressPolicyNewPage /> },
      { path: "/policies/egress/:namespace/:name", element: <p>Policy detail</p> },
      { path: "/policies/egress/:namespace/:name/edit", element: <EgressPolicyEditPage /> },
    ],
    { initialEntries: [entry] },
  );
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <RouterProvider router={router} />
    </ThemeProvider>,
  );
  return router;
}

// An input event, as typing sends: it also marks the field touched.
const type = (testId: string, value: string) => fireEvent.input(screen.getByTestId(testId), { target: { value } });

beforeEach(() => {
  vi.clearAllMocks();
  mocks.policy = existing;
  mocks.create.mockImplementation(async ({ namespace, name }) => ({ namespace, name }));
  mocks.update.mockResolvedValue(existing);
});

describe("new egress policy page", () => {
  it("marks every field required or optional and links back to the list", () => {
    renderAt("/policies/egress/new");
    expect(screen.getByTestId("form-back-link")).toHaveTextContent("Policies");
    fireEvent.click(screen.getByTestId("egress-destination-0-rule-0-auth").querySelectorAll("input")[2]);
    const required = screen.getAllByTestId("field-required").length;
    const optional = screen.getAllByTestId("field-optional").length;
    // Name, namespace, origin, header, audiences are required; rules, prefix, lifetime are optional.
    expect([required, optional]).toEqual([5, 3]);
  });

  it("holds Create back beside a note, and flags a field once it is left", () => {
    renderAt("/policies/egress/new");
    const submit = screen.getByTestId("egress-form-submit");
    expect(submit).toHaveAttribute("aria-disabled", "true");
    const note = screen.getByTestId("egress-form-blocked");
    expect(note).toHaveTextContent(/^Enter a name\. \d+ more fields? needs? a fix\.$/);
    expect(submit).toHaveAccessibleDescription(note.textContent ?? "");
    expect(screen.queryByText("Enter a name.")).not.toBeInTheDocument();

    fireEvent.blur(screen.getByTestId("egress-destination-0-origin"));
    expect(screen.getByText("Enter an origin.")).toBeInTheDocument();
    expect(screen.queryByText("Enter a name.")).not.toBeInTheDocument();

    // A press shows every problem instead of sending.
    fireEvent.click(submit);
    expect(mocks.create).not.toHaveBeenCalled();
    expect(screen.getByText("Enter a name.")).toBeInTheDocument();
  });

  it("files credential problems under their own fields", () => {
    renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.example.com");
    fireEvent.click(screen.getByTestId("egress-destination-0-rule-0-auth").querySelectorAll("input")[1]);
    expect(screen.getByTestId("egress-form-submit")).toHaveAttribute("aria-disabled", "true");
    for (const label of [/^Header/, /^Secret name/, /^Key in secret/]) fireEvent.blur(screen.getByLabelText(label));
    expect(screen.getByText("Enter a header name.")).toBeInTheDocument();
    expect(screen.getByText("Enter the Secret name.")).toBeInTheDocument();
    expect(screen.getByText("Enter the key in the Secret.")).toBeInTheDocument();
    expect(screen.getByLabelText(/Key in secret/)).toBeInTheDocument();
  });

  it("creates the policy, shows the save toast and lands on the detail page", async () => {
    renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.github.com");
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
    expect(mocks.create).toHaveBeenCalledWith(
      expect.objectContaining({
        namespace: "kagent",
        name: "github",
        resource: expect.objectContaining({ spec: { destinations: [{ origin: "https://api.github.com" }] } }),
      }),
    );
    expect(mocks.toastSaved).toHaveBeenCalledWith("created", "egress policy", "github");
  });

  it("guards the form while the create is pending, then lands on the detail page", async () => {
    let finish!: (value?: unknown) => void;
    mocks.create.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const router = renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.github.com");
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    await waitFor(() => expect(mocks.create).toHaveBeenCalled());

    fireEvent.click(screen.getByTestId("form-back-link"));
    expect(await screen.findByTestId("egress-form-discard-body")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
    expect(router.state.location.pathname).toBe("/policies/egress/new");

    finish({ namespace: "kagent", name: "github" });
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
  });

  it("keeps the form and explains a failed create", async () => {
    mocks.create.mockRejectedValue(new Error("boom"));
    renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.github.com");
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByTestId("egress-form-submit-error")).toHaveTextContent("boom");
    expect(mocks.toastSaved).not.toHaveBeenCalled();
  });

  it("goes back to the list on Cancel when nothing changed", async () => {
    renderAt("/policies/egress/new");
    fireEvent.click(screen.getByTestId("egress-form-cancel"));
    expect(await screen.findByText("Policies list")).toBeInTheDocument();
  });

  it("asks before leaving a dirty form and stays on Keep editing", async () => {
    const router = renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    fireEvent.click(screen.getByTestId("egress-form-cancel"));
    expect(await screen.findByTestId("egress-form-discard-body")).toHaveTextContent("This form has edits that have not been saved.");
    fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
    expect(router.state.location.pathname).toBe("/policies/egress/new");
    fireEvent.click(screen.getByTestId("egress-form-cancel"));
    fireEvent.click(await screen.findByRole("button", { name: "Discard" }));
    expect(await screen.findByText("Policies list")).toBeInTheDocument();
  });

  it("adds and removes destinations in the row list, and adds audiences as pills", () => {
    renderAt("/policies/egress/new");
    const list = screen.getByTestId("egress-destinations");
    expect(within(list).getAllByRole("listitem").length).toBeGreaterThanOrEqual(1);
    expect(screen.queryByRole("button", { name: "Remove destination 1" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByTestId("egress-destinations-add"));
    expect(screen.getByTestId("egress-destination-1")).toBeInTheDocument();
    expect(screen.getByTestId("egress-destination-1-origin")).toHaveFocus();
    type("egress-destination-1-origin", "https://two.example.com");
    fireEvent.click(screen.getByRole("button", { name: "Remove destination 1" }));
    expect(screen.queryByTestId("egress-destination-1")).not.toBeInTheDocument();
    expect(screen.getByTestId("egress-destinations-add")).toHaveFocus();

    fireEvent.click(screen.getByTestId("egress-destination-0-rule-0-auth").querySelectorAll("input")[2]);
    const audiences = screen.getByTestId("egress-destination-0-rule-0-audiences-input");
    fireEvent.change(audiences, { target: { value: "tools, billing" } });
    fireEvent.keyDown(audiences, { key: "Enter", code: "Enter", keyCode: 13, charCode: 13 });
    const pills = screen.getByTestId("egress-destination-0-rule-0-audiences-list");
    expect(within(pills).getByText("tools")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Remove tools" }));
    expect(within(pills).queryByText("tools")).not.toBeInTheDocument();
    expect(within(pills).getByText("billing")).toBeInTheDocument();
  });
});

describe("egress policy rules", () => {
  const credential = (rule: number, option: "None" | "Secret key" | "Actor JWT") =>
    fireEvent.click(within(screen.getByTestId(`egress-destination-0-rule-${rule}-auth`)).getByLabelText(option));
  const secretRule = (rule: number, header: string, name: string) => {
    credential(rule, "Secret key");
    type(`egress-destination-0-rule-${rule}-header`, header);
    type(`egress-destination-0-rule-${rule}-secret-name`, name);
    type(`egress-destination-0-rule-${rule}-secret-key`, "token");
  };

  it("offers another rule only once every card has a credential", () => {
    renderAt("/policies/egress/new");
    expect(screen.queryByTestId("egress-destination-0-rules-add")).not.toBeInTheDocument();
    credential(0, "Secret key");
    fireEvent.click(screen.getByTestId("egress-destination-0-rules-add"));
    expect(screen.getByTestId("egress-destination-0-rule-1")).toHaveTextContent("Rule 2");
    // The new card starts on None, so the button waits for it.
    expect(screen.queryByTestId("egress-destination-0-rules-add")).not.toBeInTheDocument();
  });

  it("offers no rules on a wildcard origin", () => {
    renderAt("/policies/egress/new");
    credential(0, "Secret key");
    type("egress-destination-0-origin", "https://*.example.com");
    expect(screen.queryByTestId("egress-destination-0-rules-add")).not.toBeInTheDocument();
    expect(screen.getByText("A wildcard origin can't have rules.")).toBeInTheDocument();
  });

  it("creates a policy with two rules on one destination, in card order", async () => {
    renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.github.com");
    secretRule(0, "Authorization", "first");
    fireEvent.click(screen.getByTestId("egress-destination-0-rules-add"));
    secretRule(1, "X-API-Key", "second");
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
    expect(mocks.create.mock.calls[0][0].resource.spec.destinations).toEqual([
      {
        origin: "https://api.github.com",
        rules: [
          { header: "Authorization", secretKeyRef: { name: "first", key: "token" } },
          { header: "X-API-Key", secretKeyRef: { name: "second", key: "token" } },
        ],
      },
    ]);
  });

  it("holds Create back while two rules set the same header", () => {
    renderAt("/policies/egress/new");
    type("egress-form-name", "github");
    type("egress-destination-0-origin", "https://api.github.com");
    secretRule(0, "Authorization", "first");
    fireEvent.click(screen.getByTestId("egress-destination-0-rules-add"));
    secretRule(1, "authorization", "second");
    // Leaving the field shows its message at once; while typing it waits for a pause.
    fireEvent.blur(screen.getByTestId("egress-destination-0-rule-1-header"));
    // Once on the field and once in the footer.
    expect(screen.getAllByText("Another rule already sets the authorization header.")).toHaveLength(2);
    expect(screen.getByTestId("egress-form-submit")).toHaveAttribute("aria-disabled", "true");
  });

  it("removes a rule, and keeps the last one", () => {
    renderAt("/policies/egress/new");
    expect(screen.queryByRole("button", { name: "Remove rule 1" })).not.toBeInTheDocument();
    secretRule(0, "Authorization", "first");
    fireEvent.click(screen.getByTestId("egress-destination-0-rules-add"));
    secretRule(1, "X-API-Key", "second");
    fireEvent.click(screen.getByRole("button", { name: "Remove rule 1" }));
    expect(screen.queryByTestId("egress-destination-0-rule-1")).not.toBeInTheDocument();
    expect(screen.getByTestId("egress-destination-0-rule-0-header")).toHaveValue("X-API-Key");
    expect(screen.queryByRole("button", { name: "Remove rule 1" })).not.toBeInTheDocument();
  });
});

describe("edit egress policy page", () => {
  it("opens on the saved policy with name and namespace locked", async () => {
    renderAt("/policies/egress/kagent/github/edit");
    expect(screen.getByTestId("egress-form-name")).toHaveAttribute("readonly");
    expect(screen.getByTestId("egress-destination-1-origin")).toHaveValue("https://uploads.github.com");
    expect(screen.getByText("You can't change the name.")).toBeInTheDocument();
    expect(screen.getByText("Fixed once the policy exists.")).toBeInTheDocument();
  });

  it("saves, shows the toast and returns to the detail page", async () => {
    renderAt("/policies/egress/kagent/github/edit");
    fireEvent.click(screen.getByRole("button", { name: "Remove destination 2" }));
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
    expect(mocks.update).toHaveBeenCalledWith(
      expect.objectContaining({
        resource: expect.objectContaining({
          metadata: expect.objectContaining({ resourceVersion: "7" }),
          spec: { destinations: [{ origin: "https://api.github.com" }] },
        }),
      }),
    );
    expect(mocks.toastSaved).toHaveBeenCalledWith("saved", "egress policy", "github");
  });

  it("saves a policy that used the deprecated authentication as rules", async () => {
    mocks.policy = {
      ...existing,
      resource: {
        ...existing.resource,
        spec: { destinations: [{ origin: "https://api.github.com", authentication: { header: "Authorization", secretKeyRef: { name: "gh", key: "token" } } }] },
      },
    };
    renderAt("/policies/egress/kagent/github/edit");
    expect(screen.getByTestId("egress-destination-0-rule-0-secret-name")).toHaveValue("gh");
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
    expect(mocks.update.mock.calls[0][0].resource.spec).toEqual({
      destinations: [{ origin: "https://api.github.com", rules: [{ header: "Authorization", secretKeyRef: { name: "gh", key: "token" } }] }],
    });
  });

  it("shows TLS passthrough read-only and keeps it when the last destination is removed", async () => {
    const tlsPassthrough = [{ hostnames: ["cache.example.com"], ports: { numbers: [443, 8443] } }];
    mocks.policy = {
      ...existing,
      resource: { ...existing.resource, spec: { destinations: [{ origin: "https://api.github.com" }], tlsPassthrough } },
    };
    renderAt("/policies/egress/kagent/github/edit");
    const kept = within(screen.getByTestId("egress-tls-passthrough"));
    expect(kept.getByText("cache.example.com")).toBeInTheDocument();
    expect(kept.getByText("443, 8443")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Remove destination 1" }));
    fireEvent.click(screen.getByTestId("egress-form-submit"));
    expect(await screen.findByText("Policy detail")).toBeInTheDocument();
    expect(mocks.update.mock.calls[0][0].resource.spec).toEqual({ destinations: [], tlsPassthrough });
  });

  it("guards unsaved edits", async () => {
    renderAt("/policies/egress/kagent/github/edit");
    type("egress-destination-0-origin", "https://changed.example.com");
    fireEvent.click(screen.getByTestId("egress-form-cancel"));
    await waitFor(() => expect(screen.getByTestId("egress-form-discard-body")).toBeInTheDocument());
  });
});
