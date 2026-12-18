import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { SWRConfig } from "swr";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useAgentTemplatesAcrossNamespaces } from "./useAgentBuildingBlocks";
import { useAgentsAcrossNamespaces } from "./useAgents";
import { useListAcrossNamespaces } from "./useListAcrossNamespaces";

const { agents, agentTemplates } = vi.hoisted(() => ({ agents: vi.fn(), agentTemplates: vi.fn() }));
vi.mock("../client", () => ({ apiClient: { agentBuildingBlocks: { agents, agentTemplates } } }));

const ITEMS = [
  { namespace: "team-a", name: "one" },
  { namespace: "team-b", name: "two" },
  { namespace: "team-c", name: "three" },
];

function setup() {
  const list = vi.fn(async (namespace: string) =>
    ITEMS.filter((item) => namespace === "" || item.namespace === namespace));
  const cache = new Map();
  function wrapper({ children }: { children: ReactNode }) {
    return <SWRConfig value={{ provider: () => cache, shouldRetryOnError: false }}>{children}</SWRConfig>;
  }
  return { list, wrapper };
}

describe("useListAcrossNamespaces", () => {
  it("reads many namespaces as one cluster-wide list, filtered to the ones asked for", async () => {
    const { list, wrapper } = setup();
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", ["team-c", "team-a"], list),
      { wrapper },
    );
    await waitFor(() => expect(result.current.data).toBeDefined());
    expect(list.mock.calls).toEqual([[""]]);
    expect(result.current.data?.map((item) => item.name)).toEqual(["one", "three"]);
  });

  it("shares that one read between callers asking for different namespace sets", async () => {
    const { list, wrapper } = setup();
    const { result } = renderHook(() => ({
      some: useListAcrossNamespaces("things.listAll", ["team-a", "team-b"], list),
      all: useListAcrossNamespaces("things.listAll", null, list),
    }), { wrapper });
    await waitFor(() => expect(result.current.all.data).toBeDefined());
    expect(list).toHaveBeenCalledTimes(1);
    expect(result.current.some.data).toHaveLength(2);
    expect(result.current.all.data).toHaveLength(3);
  });

  it("reads one namespace on its own", async () => {
    const { list, wrapper } = setup();
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", ["team-b"], list),
      { wrapper },
    );
    await waitFor(() => expect(result.current.data).toBeDefined());
    expect(list.mock.calls).toEqual([["team-b"]]);
    expect(result.current.data?.map((item) => item.name)).toEqual(["two"]);
  });

  it("answers no namespaces with an empty list and no request", async () => {
    const { list, wrapper } = setup();
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", [], list),
      { wrapper },
    );
    expect(result.current.data).toEqual([]);
    expect(result.current.isLoading).toBe(false);
    expect(result.current.isEmpty).toBe(true);
    expect(list).not.toHaveBeenCalled();
  });

  it("keeps no namespaces apart from a namespace named none", async () => {
    const { wrapper } = setup();
    const list = vi.fn(async (namespace: string) => [{ namespace, name: "in-none" }]);
    const { result } = renderHook(() => ({
      empty: useListAcrossNamespaces("things.listAll", [], list),
      named: useListAcrossNamespaces("things.listAll", ["none"], list),
    }), { wrapper });
    await waitFor(() => expect(result.current.named.data).toBeDefined());
    expect(result.current.named.data?.map((item) => item.name)).toEqual(["in-none"]);
    expect(result.current.empty.data).toEqual([]);
  });

  it("does not report empty over an error, even with cached rows that filter to nothing", async () => {
    const { wrapper } = setup();
    const list = vi.fn()
      .mockResolvedValueOnce([{ namespace: "team-z", name: "elsewhere" }])
      .mockRejectedValue(new Error("refused"));
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", ["team-a", "team-b"], list),
      { wrapper },
    );
    await waitFor(() => expect(result.current.isEmpty).toBe(true));
    await act(() => result.current.refresh().catch(() => undefined));
    await waitFor(() => expect(result.current.error).toBeDefined());
    expect(result.current.data).toEqual([]);
    expect(result.current.isEmpty).toBe(false);
  });

  it("holds the read while the namespaces are unknown", () => {
    const { list, wrapper } = setup();
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", undefined, list),
      { wrapper },
    );
    expect(result.current.isLoading).toBe(false);
    expect(list).not.toHaveBeenCalled();
  });

  it("fails as a whole when the cluster-wide read fails", async () => {
    const { wrapper } = setup();
    const list = vi.fn(async () => { throw new Error("refused"); });
    const { result } = renderHook(
      () => useListAcrossNamespaces("things.listAll", ["team-a", "team-b"], list),
      { wrapper },
    );
    await waitFor(() => expect(result.current.error).toBeDefined());
    expect(result.current.data).toBeUndefined();
  });
});

describe("the agent and template wrappers", () => {
  beforeEach(() => vi.resetAllMocks());

  it("read the agents cluster-wide and keep only the namespaces asked for", async () => {
    const { wrapper } = setup();
    agents.mockResolvedValue([
      { namespace: "team-a", name: "one" },
      { namespace: "team-b", name: "two" },
      { namespace: "team-c", name: "three" },
    ]);
    const { result, rerender } = renderHook(
      () => useAgentsAcrossNamespaces(["team-a", "team-b"]),
      { wrapper },
    );
    await waitFor(() => expect(result.current.data).toBeDefined());
    const first = result.current.data;
    rerender();
    expect(result.current.data).toBe(first);
    expect(agents.mock.calls).toEqual([[""]]);
    expect(first?.map((agent) => agent.name)).toEqual(["one", "two"]);
  });

  it("read every template cluster-wide in the server's order", async () => {
    const { wrapper } = setup();
    agentTemplates.mockResolvedValue([
      { namespace: "team-a", name: "b" },
      { namespace: "team-a", name: "z" },
      { namespace: "team-b", name: "a" },
    ]);
    const { result } = renderHook(() => useAgentTemplatesAcrossNamespaces(null), { wrapper });
    await waitFor(() => expect(result.current.data).toBeDefined());
    expect(agentTemplates.mock.calls).toEqual([[""]]);
    expect(result.current.data?.map((t) => `${t.namespace}/${t.name}`)).toEqual(["team-a/b", "team-a/z", "team-b/a"]);
  });
});
