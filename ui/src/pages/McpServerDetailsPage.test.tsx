import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { ConfigProvider } from "antd";
import { RouterProvider, createMemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import type { AgentTemplate } from "@/api";
import { mockAgentTemplates, mockMcpServers } from "@/mocks/fixtures";
import { paths } from "@/router/routes";
import { themeFor } from "@/theme/theme";
import { McpServerDetailsPage } from "./McpServerDetailsPage";

const loaded = <T,>(data: T) => ({ data, isLoading: false, isValidating: false, error: undefined, isEmpty: false, refresh: () => Promise.resolve() });

// Takes tools from this server, another server and another template.
const template: AgentTemplate = {
  ...mockAgentTemplates[0],
  resource: {
    ...mockAgentTemplates[0].resource,
    spec: {
      ...mockAgentTemplates[0].resource.spec,
      tools: [
        { mcp: { server: { kind: "RemoteMCPServer", name: "kagent-tool-server" }, tools: ["k8s_get_pods"] } },
        { mcp: { server: { kind: "RemoteMCPServer", name: "grafana-mcp", namespace: "platform" }, tools: ["grafana_query"] } },
        { subAgent: { name: "ask_helper", description: "Asks the helper.", templateRef: { name: "helper-template" } } },
      ],
    },
  },
};

vi.mock("@/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api")>()),
  useMcpServers: () => loaded(mockMcpServers),
  useAgentTemplatesAcrossNamespaces: () => loaded({ templates: [template], refused: [] }),
}));

function renderPage(search = "?kind=RemoteMCPServer.api.kagent.dev&tab=referenced-by") {
  const router = createMemoryRouter([{ path: paths.mcpServer, element: <McpServerDetailsPage /> }], {
    initialEntries: [`/mcp-servers/kagent/kagent-tool-server${search}`],
  });
  render(
    <ThemeProvider theme={themeFor("dark")}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <RouterProvider router={router} />
      </ConfigProvider>
    </ThemeProvider>,
  );
  return router;
}

describe("MCP server details, Referenced by", () => {
  it("links tools from other sources to their own pages, and keeps this server's tools as searches", () => {
    renderPage();
    // Off by default: only this server's tools.
    expect(screen.getAllByTestId("tool-list-link").map((link) => link.textContent)).toEqual(["k8s_get_pods"]);
    fireEvent.click(screen.getByRole("switch", { name: "Show all MCP servers" }));
    const links = within(screen.getByTestId("mcp-server-users")).getAllByTestId("tool-list-link");
    const hrefs = Object.fromEntries(links.map((link) => [link.textContent, link.getAttribute("href")]));

    expect(hrefs).toEqual({
      k8s_get_pods: "/mcp-servers/kagent/kagent-tool-server?kind=RemoteMCPServer.api.kagent.dev&tab=referenced-by&q=k8s_get_pods&exact=1",
      grafana_query: "/mcp-servers/platform/grafana-mcp?kind=RemoteMCPServer.api.kagent.dev&q=grafana_query&exact=1",
      ask_helper: "/agent-templates/kagent/helper-template",
    });
  });
});
