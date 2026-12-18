import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { ConfigProvider } from "antd";
import { themeFor } from "@/theme/theme";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import { AppExtensionsProvider, type AppExtensionConfig, type ExtensionRowAction } from "@/appExtensions";
import { RowActionsMenu } from "./RowActionsMenu";
import { copyPath } from "./copyFrom";

function Where() {
  const { pathname, search } = useLocation();
  return <div data-testid="where">{pathname + search}</div>;
}

function renderMenu(onDelete = vi.fn().mockResolvedValue(undefined), extensions: AppExtensionConfig[] = []) {
  render(
    <ThemeProvider theme={themeFor("light")}>
    <ConfigProvider theme={{ token: { motion: false } }}>
      <AppExtensionsProvider extensions={extensions}>
        <MemoryRouter>
          <RowActionsMenu
            kind="agent"
            namespace="ns"
            name="web"
            editTo="/agents/ns/web/edit"
            copyTo={copyPath("/agents/new", { namespace: "ns", name: "web" })}
            remove={{ onDelete, onDeleted: () => {} }}
          />
          <Routes>
            <Route path="*" element={<Where />} />
          </Routes>
        </MemoryRouter>
      </AppExtensionsProvider>
    </ConfigProvider>
    </ThemeProvider>,
  );
  fireEvent.click(screen.getByTestId("row-actions-ns/web"));
  return onDelete;
}

describe("RowActionsMenu", () => {
  it("opens the edit form", async () => {
    renderMenu();
    fireEvent.click(await screen.findByTestId("row-edit-ns/web"));
    expect(screen.getByTestId("where")).toHaveTextContent("/agents/ns/web/edit");
  });

  it("opens the new form prefilled from this row", async () => {
    renderMenu();
    fireEvent.click(await screen.findByTestId("row-copy-ns/web"));
    expect(screen.getByTestId("where")).toHaveTextContent("/agents/new?from=ns%2Fweb");
  });

  const action = (over: Partial<ExtensionRowAction> = {}): AppExtensionConfig => ({
    id: "ext",
    name: "Ext",
    rowActions: [{ id: "trace", menuId: "app_agents_agentsList_rowMenu", label: "Trace", onClick: vi.fn(), ...over } as ExtensionRowAction],
  });

  it("renders a link action as a real link to the row's route", async () => {
    renderMenu(undefined, [action({ link: ({ name }) => `/traces/${name}`, onClick: undefined })]);
    const link = await screen.findByTestId("row-extension-trace-ns/web");
    expect(link).toHaveAttribute("href", "/traces/web");
    fireEvent.click(link);
    expect(screen.getByTestId("where")).toHaveTextContent("/traces/web");
  });

  it("renders edit as a link, so it can open in a new tab", async () => {
    renderMenu();
    expect(await screen.findByTestId("row-edit-ns/web")).toHaveAttribute("href", "/agents/ns/web/edit");
  });

  it("navigates for a keypress on a link item, which never touches the anchor", async () => {
    renderMenu();
    const link = await screen.findByTestId("row-edit-ns/web");
    fireEvent.keyDown(link.closest("li")!, { key: "Enter", keyCode: 13 });
    await waitFor(() => expect(screen.getByTestId("where")).toHaveTextContent("/agents/ns/web/edit"));
  });

  it("navigates for a click on the item outside the anchor", async () => {
    renderMenu();
    const item = (await screen.findByTestId("row-edit-ns/web")).closest("li")!;
    fireEvent.click(item);
    expect(screen.getByTestId("where")).toHaveTextContent("/agents/ns/web/edit");
  });

  it("leaves out a link action whose link throws or returns nothing, keeping the rest", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const throws = { id: "bad", menuId: "app_agents_agentsList_rowMenu", label: "Bad", link: () => { throw new Error("x"); } };
    const empty = { id: "none", menuId: "app_agents_agentsList_rowMenu", label: "None", link: () => undefined };
    renderMenu(undefined, [{ id: "ext", name: "Ext", rowActions: [throws, empty] as unknown as ExtensionRowAction[] }]);
    expect(await screen.findByTestId("row-edit-ns/web")).toBeInTheDocument();
    expect(screen.queryByText("Bad")).toBeNull();
    expect(screen.queryByText("None")).toBeNull();
  });

  it("runs an installed extension's action, told which row it is for", async () => {
    const onClick = vi.fn();
    renderMenu(undefined, [action({ onClick })]);
    fireEvent.click(await screen.findByText("Trace"));
    expect(onClick).toHaveBeenCalledExactlyOnceWith({ kind: "agent", namespace: "ns", name: "web" });
    expect(screen.getByTestId("where")).toHaveTextContent("/");
  });

  it("contains an extension action that fails, whether it throws, rejects or cannot be placed", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    const menu = "app_agents_agentsList_rowMenu" as const;
    renderMenu(undefined, [{
      id: "ext",
      name: "Ext",
      rowActions: [
        { id: "bad", menuId: menu, label: "Bad", visible: () => { throw new Error("no visibility"); }, onClick: vi.fn() },
        { id: "boom", menuId: menu, label: "Boom", onClick: () => { throw new Error("boom"); } },
        { id: "reject", menuId: menu, label: "Reject", onClick: () => Promise.reject(new Error("rejected")) },
      ],
    }]);
    expect(screen.queryByText("Bad")).not.toBeInTheDocument();
    fireEvent.click(await screen.findByText("Boom"));
    fireEvent.click(await screen.findByText("Reject"));
    await waitFor(() => expect(error).toHaveBeenCalledWith(expect.stringContaining('"reject" failed'), expect.objectContaining({ message: "rejected" })));
    expect(error).toHaveBeenCalledWith(expect.stringContaining('"bad" crashed'), expect.objectContaining({ message: "no visibility" }));
    expect(error).toHaveBeenCalledWith(expect.stringContaining('"boom" failed'), expect.objectContaining({ message: "boom" }));
    error.mockRestore();
  });

  it("leaves an action out of a row it is not visible for", async () => {
    renderMenu(undefined, [action({ visible: ({ name }) => name !== "web" })]);
    await screen.findByTestId("row-edit-ns/web");
    expect(screen.queryByText("Trace")).not.toBeInTheDocument();
  });

  it("serves a kind with no extension menu, no edit and extra link items", async () => {
    render(
      <ThemeProvider theme={themeFor("light")}>
    <ConfigProvider theme={{ token: { motion: false } }}>
        <AppExtensionsProvider extensions={[action()]}>
          <MemoryRouter>
            <RowActionsMenu
              kind="MCP server"
              namespace="ns"
              name="tools"
              copyTo={copyPath("/mcp-servers/new", { namespace: "ns", name: "tools" })}
              links={[{ key: "tools", label: "View tools", icon: null, to: { pathname: "/mcp-servers/ns/tools", search: "?kind=K" }, testId: "row-tools" }]}
              remove={{ onDelete: vi.fn(), onDeleted: () => {} }}
            />
            <Routes>
              <Route path="*" element={<Where />} />
            </Routes>
          </MemoryRouter>
        </AppExtensionsProvider>
      </ConfigProvider>
    </ThemeProvider>,
    );
    fireEvent.click(screen.getByTestId("row-actions-ns/tools"));
    fireEvent.click(await screen.findByTestId("row-tools-ns/tools"));
    expect(screen.getByTestId("where")).toHaveTextContent("/mcp-servers/ns/tools?kind=K");
    fireEvent.click(screen.getByTestId("row-actions-ns/tools"));
    expect(screen.queryByTestId("row-edit-ns/tools")).not.toBeInTheDocument();
    expect(screen.queryByText("Trace")).not.toBeInTheDocument();
  });

  it("asks before deleting, and deletes only once confirmed", async () => {
    const onDelete = renderMenu();
    fireEvent.click(await screen.findByTestId("row-delete-ns/web"));
    expect(onDelete).not.toHaveBeenCalled();
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    await waitFor(() => expect(onDelete).toHaveBeenCalledWith(false));
  });

  it("deletes nothing when the confirmation is dismissed", async () => {
    const onDelete = renderMenu();
    fireEvent.click(await screen.findByTestId("row-delete-ns/web"));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Cancel" })).not.toBeInTheDocument());
    expect(onDelete).not.toHaveBeenCalled();
  });
});
