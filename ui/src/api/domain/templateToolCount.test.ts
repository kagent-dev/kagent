import { describe, expect, it } from "vitest";
import type { ToolBinding } from "./agentTemplates";
import type { ToolServerResponse, ToolsResponse } from "./mcpServers";
import { agentToolServerKeys, countTemplateTools, findToolServer, groupToolsByServer, indexToolServers, toolsByName } from "./templateToolCount";

const server = (ref: string, names: string[]): ToolServerResponse => ({
  ref,
  groupKind: "RemoteMCPServer.api.kagent.dev",
  discoveredTools: names.map((name) => ({ name, description: "" })),
});
const serverList = [
  server("team/docs", ["a", "b", "c"]),
  server("ops/k8s", ["x", "y"]),
  server("team/quiet", []),
  { ...server("team/docs", ["s1", "s2", "s3", "s4", "s5"]), groupKind: "Service" },
];
const servers = indexToolServers(serverList);

describe("countTemplateTools", () => {
  it("counts named tools, an unrestricted server's discovered tools and sub-agents", () => {
    const bindings: ToolBinding[] = [
      { mcp: { server: { name: "docs" }, tools: ["a"] } },
      { mcp: { server: { name: "k8s", namespace: "ops" } } },
      { subAgent: { name: "helper", description: "", templateRef: { name: "helper" } } },
    ];
    expect(countTemplateTools(bindings, servers, "team")).toEqual({ total: 4, unknownServers: [] });
  });

  it("treats an empty tools list as every tool", () => {
    const bindings: ToolBinding[] = [{ mcp: { server: { name: "docs" }, tools: [] } }];
    expect(countTemplateTools(bindings, servers, "team").total).toBe(3);
  });

  it("names an unrestricted server it has no tools for instead of guessing", () => {
    const bindings: ToolBinding[] = [
      { mcp: { server: { name: "gone" } } },
      { mcp: { server: { name: "docs" }, tools: ["a", "b"] } },
    ];
    expect(countTemplateTools(bindings, servers, "team")).toEqual({ total: 2, unknownServers: ["team/gone"] });
  });

  it("does not count a server twice when two bindings point at it", () => {
    const bindings: ToolBinding[] = [
      { mcp: { server: { name: "docs" } } },
      { mcp: { server: { name: "docs" }, tools: ["a"], requireApproval: true } },
    ];
    expect(countTemplateTools(bindings, servers, "team").total).toBe(3);
  });

  it("matches a server by kind as well as name", () => {
    const service: ToolBinding[] = [{ mcp: { server: { group: "", kind: "Service", name: "docs" } } }];
    expect(countTemplateTools(service, servers, "team").total).toBe(5);
    const noGroup: ToolBinding[] = [{ mcp: { server: { kind: "Service", name: "docs" } } }];
    expect(countTemplateTools(noGroup, servers, "team").unknownServers).toEqual(["team/docs"]);
    const other: ToolBinding[] = [{ mcp: { server: { group: "example.com", kind: "Foo", name: "docs" } } }];
    expect(countTemplateTools(other, servers, "team")).toEqual({ total: 0, unknownServers: ["team/docs"] });
  });

  it("treats a server with no discovered tools as uncountable, not as zero", () => {
    const bindings: ToolBinding[] = [{ mcp: { server: { name: "quiet" } } }];
    expect(countTemplateTools(bindings, servers, "team")).toEqual({ total: 0, unknownServers: ["team/quiet"] });
  });
});

describe("findToolServer", () => {
  it("opens the server of the given kind when two kinds share a name", () => {
    expect(findToolServer(serverList, "team/docs", "Service")?.discoveredTools).toHaveLength(5);
    expect(findToolServer(serverList, "team/docs", "RemoteMCPServer.api.kagent.dev")?.discoveredTools).toHaveLength(3);
    expect(findToolServer(serverList, "team/docs", "Foo.example.com")).toBeUndefined();
  });

  it("matches by name alone when no kind is given", () => {
    expect(findToolServer(serverList, "ops/k8s", null)?.ref).toBe("ops/k8s");
  });
});

describe("groupToolsByServer", () => {
  it("merges each server's bindings, and an unnamed binding grants every tool", () => {
    const bindings: ToolBinding[] = [
      { mcp: { server: { name: "docs" }, tools: ["a", "b"] } },
      { mcp: { server: { name: "k8s", namespace: "ops" }, tools: ["x"] } },
      { mcp: { server: { name: "docs" }, tools: ["b", "c"] } },
      { mcp: { server: { name: "k8s", namespace: "ops" } } },
      { mcp: { server: { name: "gone" }, tools: ["z"] } },
    ];
    const groups = groupToolsByServer(bindings, servers, "team");
    expect(groups.map(({ ref, allTools, selected, discovered }) => ({ ref, allTools, selected, total: discovered?.length })))
      .toEqual([
        { ref: "team/docs", allTools: false, selected: ["a", "b", "c"], total: 3 },
        { ref: "ops/k8s", allTools: true, selected: [], total: 2 },
        { ref: "team/gone", allTools: false, selected: ["z"], total: undefined },
      ]);
  });
});

describe("toolsByName", () => {
  const tool = (id: string, server_name: string, extra: Partial<ToolsResponse> = {}): ToolsResponse => ({
    id,
    server_name,
    group_kind: "RemoteMCPServer.api.kagent.dev",
    created_at: "",
    updated_at: "",
    description: "",
    ...extra,
  });
  const catalog = [
    tool("get", "team/docs"),
    tool("get", "ops/k8s"),
    tool("get", "other/copy"),
    tool("scale", "ops/k8s"),
    tool("search", "team/docs"),
    tool("search", "team/mirror"),
    tool("old", "team/docs", { deleted_at: "2026-01-01" }),
  ];

  it("keeps only the agent's servers, so copies on other servers do not hide a tool", () => {
    const keys = agentToolServerKeys([{ mcp: { server: { name: "k8s", namespace: "ops" }, tools: ["get"] } }], "team");
    expect([...toolsByName(catalog, keys).keys()]).toEqual(["get", "scale"]);
  });

  it("drops a name two of the agent's servers list, and deleted tools", () => {
    const keys = agentToolServerKeys(
      [{ mcp: { server: { name: "docs" } } }, { mcp: { server: { name: "mirror" } } }, { mcp: { server: { name: "k8s", namespace: "ops" } } }],
      "team",
    );
    const byName = toolsByName(catalog, keys);
    expect([...byName.keys()].sort()).toEqual(["scale"]);
  });
});
