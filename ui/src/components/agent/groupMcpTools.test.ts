import { describe, expect, it } from "vitest";
import { groupMcpTools } from "./groupMcpTools";
import type { McpToolBinding } from "@/api";

const server = { kind: "RemoteMCPServer", name: "tools" };
const binding = (tools?: string[], requireApproval?: boolean): McpToolBinding => ({
  server,
  tools,
  requireApproval,
});

describe("groupMcpTools", () => {
  it("lists one binding's tools with no approval", () => {
    const [group] = groupMcpTools([binding(["a", "b"])], "ns");
    expect(group.server).toBe("ns/tools");
    expect(group.rows.map((row) => row.name)).toEqual(["a", "b"]);
    expect(group.approval).toBe("none");
  });

  it("merges two bindings on one server and keeps each tool's own approval", () => {
    const groups = groupMcpTools([binding(["a", "b"]), binding(["c"], true)], "ns");
    expect(groups).toHaveLength(1);
    expect(groups[0].rows.map((row) => [row.name, row.requiresApproval])).toEqual([
      ["a", false],
      ["b", false],
      ["c", true],
    ]);
    expect(groups[0]).toMatchObject({ askCount: 1, freeCount: 2, approval: "some" });
  });

  it("shows an all-tools binding as one row, for an empty or omitted list", () => {
    for (const tools of [undefined, []]) {
      const [group] = groupMcpTools([binding(tools, true)], "ns");
      expect(group.rows).toEqual([{ kind: "all", name: "", requiresApproval: true }]);
      expect(group.approval).toBe("all");
    }
  });

  it("adds an 'all other tools' row beside named tools", () => {
    const [group] = groupMcpTools([binding(["a"]), binding(undefined, true)], "ns");
    expect(group.rows).toEqual([
      { kind: "tool", name: "a", requiresApproval: false },
      { kind: "allOther", name: "", requiresApproval: true },
    ]);
    expect(group.namedCount).toBe(1);
    // The all-other row is not one tool: counts cover named tools, and it is reported apart.
    expect(group).toMatchObject({ askCount: 0, freeCount: 1, otherAsks: true, approval: "some" });
  });

  it("asks first for a duplicate tool if any binding requires approval", () => {
    const [group] = groupMcpTools([binding(["a"], true), binding(["a"], false)], "ns");
    expect(group.rows).toEqual([{ kind: "tool", name: "a", requiresApproval: true }]);
  });

  it("keeps same-named servers of different kinds apart", () => {
    const local: McpToolBinding = { server: { kind: "MCPServer", name: "tools" }, tools: ["z"] };
    const groups = groupMcpTools([binding(["a"]), local], "ns");
    expect(groups.map((g) => g.server)).toEqual(["ns/tools", "ns/tools"]);
    expect(new Set(groups.map((g) => g.key)).size).toBe(2);
  });

  it("groups an empty kind with an omitted kind, and splits refs that differ by group", () => {
    const empty: McpToolBinding = { server: { kind: "", name: "tools" }, tools: ["b"] };
    const omitted: McpToolBinding = { server: { name: "tools" }, tools: ["c"] };
    const otherGroup: McpToolBinding = { server: { ...server, group: "other.dev" }, tools: ["d"] };
    expect(groupMcpTools([binding(["a"]), empty, omitted], "ns")).toHaveLength(1);
    expect(groupMcpTools([binding(["a"]), otherGroup], "ns")).toHaveLength(2);
  });

  it("keeps servers apart", () => {
    const other: McpToolBinding = { server: { kind: "RemoteMCPServer", name: "x" }, tools: ["z"] };
    expect(groupMcpTools([binding(["a"]), other], "ns").map((g) => g.server)).toEqual([
      "ns/tools",
      "ns/x",
    ]);
  });
});
