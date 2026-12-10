import { describe, expect, it } from "vitest";
import { conversationDetailsTo } from "./routes";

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
    expect(to).toEqual({ pathname: path, search: want });
  });
});
