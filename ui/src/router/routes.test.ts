import { describe, expect, it } from "vitest";
import { MOCK_SCENARIO_PARAM } from "@/mocks/scenario";
import { conversationDetailsTo, STICKY_QUERY_PARAMS } from "./routes";

describe("conversationDetailsTo", () => {
  it.each([
    { name: "adds details to an empty query", search: undefined, want: "?details=" },
    { name: "keeps the mock scenario", search: "?mock=ok", want: "?mock=ok&details=" },
    { name: "accepts a query without its leading ?", search: "mock=slow", want: "?mock=slow&details=" },
    { name: "does not repeat details already there", search: "?details=&mock=ok", want: "?details=&mock=ok" },
  ])("$name", ({ search, want }) => {
    // Given a conversation's path and the query it is reached with
    const path = "/agents/6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44/conversation";

    // When its details address is built
    const to = conversationDetailsTo(path, search);

    // Assert that the path is kept and details is set exactly once
    expect(to).toEqual({ pathname: path, search: want, hash: "" });
  });

  it("merges into a query the address already carries, rather than starting a second one", () => {
    // Given an own address with a query of its own
    // When its details address is built with more query
    const to = conversationDetailsTo("/chat?instance=42", "?mock=ok");

    // Assert that there is one query holding all three
    expect(to).toEqual({ pathname: "/chat", search: "?instance=42&mock=ok&details=", hash: "" });
  });

  it("carries only the kept parameters when asked to", () => {
    // Given a query from the page the reader is on
    // When only the sticky parameters are kept
    const to = conversationDetailsTo("/agents/x/conversation", "?tab=conversations&mock=ok", { keep: STICKY_QUERY_PARAMS });

    // Assert that the page's own parameter is dropped and the scenario kept
    expect(to.search).toBe("?mock=ok&details=");
  });

  it("returns a distribution's address unchanged, query and all", () => {
    // Given a conversation a distribution serves at its own address
    // When its details address is built
    const to = conversationDetailsTo("/agents/x/conversation", "?mock=ok", { served: "/product/chat?instance=x#top" });

    // Assert that nothing is added: its page does not read details, and its query is its own
    expect(to).toEqual({ pathname: "/product/chat", search: "?instance=x", hash: "#top" });
  });

  it("keeps the mock scenario sticky", () => {
    // The mock layer owns the name; routing must not import it, so this pins the copy.
    expect(STICKY_QUERY_PARAMS).toContain(MOCK_SCENARIO_PARAM);
  });
});
