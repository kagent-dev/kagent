import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConversationDetailsRedirect } from "./AgentPageOrChatRedirect";

const { useExtensionAgentLinks } = vi.hoisted(() => ({ useExtensionAgentLinks: vi.fn(() => ({})) }));

vi.mock("@/appExtensions/hooks", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/appExtensions/hooks")>()),
  useExtensionAgentLinks,
}));

const ID = "6f1c9d20-1b7a-4a1e-9a3f-2c0d8e5b1a44";

function Landed() {
  const { pathname, search, hash } = useLocation();
  return <output data-testid="landed">{pathname + search + hash}</output>;
}

function landAfter(at: string) {
  render(
    <MemoryRouter initialEntries={[at]}>
      <Routes>
        <Route path="/agents/:id" element={<ConversationDetailsRedirect />} />
        <Route path="*" element={<Landed />} />
      </Routes>
    </MemoryRouter>,
  );
  return screen.getByTestId("landed").textContent;
}

afterEach(() => useExtensionAgentLinks.mockReturnValue({}));

describe("ConversationDetailsRedirect", () => {
  it("opens the conversation with its details, keeping the old link's query and hash", () => {
    // Given an old record link
    // When it is followed
    const landed = landAfter(`/agents/${ID}?mock=ok#x`);

    // Assert that it lands on the conversation with the dialog open
    expect(landed).toBe(`/agents/${ID}/conversation?mock=ok&details=#x`);
  });

  it("goes to a distribution's own address for the conversation, unchanged", () => {
    // Given a distribution that serves conversations itself
    useExtensionAgentLinks.mockReturnValue({ conversation: (ref: { id: string }) => `/product/chat?instance=${ref.id}` });

    // When an old record link, hash and all, is followed
    const landed = landAfter(`/agents/${ID}#x`);

    // Assert that it lands there with only the distribution's own query, and no hash
    expect(landed).toBe(`/product/chat?instance=${ID}`);
  });
});
