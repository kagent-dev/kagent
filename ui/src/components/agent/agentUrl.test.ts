import { describe, expect, it } from "vitest";
import { openConversationDetailsTo } from "./agentUrl";

const ID = "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44";
const OWN = `/agents/${ID}/conversation`;

describe("openConversationDetailsTo", () => {
  it.each([
    { name: "opens the page's dialog for the open conversation", href: OWN, isActive: true, want: { pathname: OWN, search: "?mock=ok&details=", hash: "" } },
    { name: "leaves another row to open its own", href: OWN, isActive: false, want: undefined },
    { name: "leaves a row a distribution serves to open its own", href: `/product/chat/${ID}`, isActive: true, want: undefined },
  ])("$name", ({ href, isActive, want }) => {
    // Given a rail row, and whether it is the page the reader is on
    // When its Conversation details is chosen
    const to = openConversationDetailsTo({ id: ID, href, isActive }, "?mock=ok");

    // Assert that only the app's own open conversation goes through the address
    expect(to).toEqual(want);
  });
});
