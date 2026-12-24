import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { RouterProvider, createMemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type CatalogEntry } from "@/api";
import type { CatalogYamlMonacoProps } from "@/components/catalog/CatalogYamlMonaco";
import { paths } from "@/router/routes";
import { themeFor } from "@/theme/theme";
import { CatalogEntryEditPage, CatalogEntryNewPage } from "./CatalogEntryFormPages";

const mocks = vi.hoisted(() => ({ apply: vi.fn(), list: vi.fn(), entries: [] as unknown[] }));

// jsdom cannot lay Monaco out; the browser tests cover it.
vi.mock("@/components/catalog/CatalogYamlMonaco", () => ({
  default: ({ value, onChange, onHints, label }: CatalogYamlMonacoProps) => (
    <>
      <textarea aria-label={label} value={value} onChange={(event) => onChange(event.target.value)} />
      <button onClick={() => onHints(["Line 1: Property x is not allowed."])}>hint</button>
    </>
  ),
}));
vi.mock("@/api", async (original) => {
  const catalog = () => ({ data: { configured: true, entries: mocks.entries }, error: undefined, isLoading: false, refresh: async () => {} });
  return {
    ...(await original<typeof import("@/api")>()),
    apiClient: { catalog: { apply: mocks.apply, list: mocks.list } },
    useCatalogModels: catalog,
    useCatalogMcpServers: catalog,
    useInvalidateCatalog: () => async () => {},
  };
});

const model = (spec: object, revision: string | undefined, source = "database"): CatalogEntry => ({ kind: "Model", name: "gpt-5", spec, revision, source });

const changed = () => Promise.reject(new ApiError("changed", { kind: "http", status: 409, code: "Aborted", url: "x" }));

async function renderAt(address: string) {
  const router = createMemoryRouter(
    [
      { path: paths.catalogModelNew, element: <CatalogEntryNewPage kind="Model" /> },
      { path: paths.catalogModelEdit, element: <CatalogEntryEditPage list="models" /> },
      { path: paths.catalogModel, element: <p>Entry page</p> },
    ],
    { initialEntries: [address] },
  );
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <RouterProvider router={router} />
    </ThemeProvider>,
  );
  return router;
}

const editor = () => screen.findByRole<HTMLTextAreaElement>("textbox", { name: /^Configuration of/ });
const write = async (text: string) => fireEvent.change(await editor(), { target: { value: text } });
const submit = () => fireEvent.click(screen.getByTestId("catalog-form-submit"));

beforeEach(() => {
  vi.clearAllMocks();
  mocks.entries = [model({ provider: "openAI", params: { apiKey: "<redacted>" } }, "3")];
  mocks.apply.mockResolvedValue({});
});

describe("editing a catalog entry", () => {
  it("sends the whole spec with the revision it was read at, and opens the entry", async () => {
    const router = await renderAt("/catalog/models/gpt-5/edit");
    await write("provider: gemini\nparams:\n  apiKey: <redacted>\n");
    submit();
    await screen.findByText("Entry page");
    expect(router.state.location.pathname).toBe("/catalog/models/gpt-5");
    expect(mocks.apply).toHaveBeenCalledExactlyOnceWith({
      kind: "Model", name: "gpt-5", spec: { provider: "gemini", params: { apiKey: "<redacted>" } }, expectedRevision: "3",
    });
  });

  it("keeps the text when someone else changed the entry, and overwrites theirs only when told to", async () => {
    mocks.apply.mockImplementationOnce(changed);
    mocks.list.mockResolvedValue({ configured: true, entries: [model({ provider: "anthropic" }, "4")] });
    await renderAt("/catalog/models/gpt-5/edit");
    await write("provider: gemini");
    submit();

    expect(await screen.findByTestId("catalog-form-conflict")).toHaveTextContent("changed since you opened it");
    expect(await editor()).toHaveValue("provider: gemini");
    submit();
    expect(mocks.apply).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("catalog-form-keep-mine"));
    submit();
    await screen.findByText("Entry page");
    expect(mocks.apply).toHaveBeenLastCalledWith(expect.objectContaining({ spec: { provider: "gemini" }, expectedRevision: "4" }));
  });

  it("can start over from the newer entry", async () => {
    mocks.apply.mockImplementationOnce(changed);
    mocks.list.mockResolvedValue({ configured: true, entries: [model({ provider: "anthropic" }, "4")] });
    await renderAt("/catalog/models/gpt-5/edit");
    await write("provider: gemini");
    submit();
    fireEvent.click(await screen.findByTestId("catalog-form-use-latest"));
    expect(await editor()).toHaveValue("provider: anthropic\n");
  });

  it("creates the entry again when it was deleted meanwhile and the text is kept", async () => {
    mocks.apply.mockImplementationOnce(changed);
    mocks.list.mockResolvedValue({ configured: true, entries: [] });
    await renderAt("/catalog/models/gpt-5/edit");
    await write("provider: gemini");
    submit();
    expect(await screen.findByTestId("catalog-form-conflict")).toHaveTextContent("was deleted since you opened it");
    fireEvent.click(screen.getByTestId("catalog-form-keep-mine"));
    submit();
    await screen.findByText("Entry page");
    expect(mocks.apply).toHaveBeenLastCalledWith(expect.objectContaining({ expectedRevision: "" }));
  });

  it("does not open an entry of the gateway's file", async () => {
    mocks.entries = [model({ provider: "openAI" }, undefined, "file")];
    await renderAt("/catalog/models/gpt-5/edit");
    expect(screen.getByTestId("catalog-form-locked")).toHaveTextContent("config file");
    expect(screen.queryByTestId("catalog-form-submit")).not.toBeInTheDocument();
  });
});

describe("a new catalog entry", () => {
  it("must not exist yet", async () => {
    await renderAt("/catalog/new/model");
    fireEvent.input(screen.getByTestId("catalog-form-name"), { target: { value: "gpt-5" } });
    submit();
    expect(screen.getAllByText('The catalog already has "gpt-5".')).not.toHaveLength(0);
    fireEvent.input(screen.getByTestId("catalog-form-name"), { target: { value: "gemini-3" } });
    await write("provider: gemini");
    submit();
    await screen.findByText("Entry page");
    expect(mocks.apply).toHaveBeenCalledExactlyOnceWith({ kind: "Model", name: "gemini-3", spec: { provider: "gemini" }, expectedRevision: "" });
  });

  it("needs the secrets that a copy cannot carry over", async () => {
    await renderAt("/catalog/new/model?from=gpt-5");
    expect(screen.getByTestId("catalog-form-name")).toHaveValue("gpt-5-copy");
    expect(await editor()).toHaveValue("params:\n  apiKey: <redacted>\nprovider: openAI\n");
    submit();
    expect(screen.getAllByText("Replace each <redacted> with a secret.")).not.toHaveLength(0);
    expect(mocks.apply).not.toHaveBeenCalled();
  });

  it("shows what the schema finds and what the gateway refuses, and only the second stops the save", async () => {
    mocks.apply.mockRejectedValue(new ApiError("unknown provider", { kind: "http", status: 400, code: "InvalidArgument", url: "x" }));
    await renderAt("/catalog/new/model");
    fireEvent.input(screen.getByTestId("catalog-form-name"), { target: { value: "gemini-3" } });
    fireEvent.click(await screen.findByText("hint"));
    expect(screen.getByTestId("catalog-form-hints")).toHaveTextContent("Property x is not allowed");
    submit();
    expect(await screen.findByTestId("catalog-form-error")).toHaveTextContent("unknown provider");
    await waitFor(() => expect(screen.getByTestId("catalog-form-submit")).toBeEnabled());
  });
});
