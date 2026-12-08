import { render, screen } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { themeFor } from "@/theme/theme";
import { mockAgentInstances } from "@/mocks/fixtures";
import { ConversationDetailsModal } from "./ConversationDetailsModal";

const instance = mockAgentInstances[0];

function renderAt(path: string) {
  render(
    <ThemeProvider theme={themeFor("light")}>
      <MemoryRouter initialEntries={[path]}>
        <ConversationDetailsModal instance={{ data: instance }} open onClose={() => {}} />
      </MemoryRouter>
    </ThemeProvider>,
  );
}

describe("ConversationDetailsModal", () => {
  it("links to the conversation's details page from the conversation", () => {
    renderAt(`/agents/${instance.id}/conversation`);
    expect(screen.getByTestId("conversation-details-open-page")).toHaveAttribute(
      "href",
      `/agents/${instance.id}`,
    );
  });

  it("does not offer the details page while already on it", () => {
    renderAt(`/agents/${instance.id}`);
    expect(screen.getByTestId("conversation-details-fields")).toBeInTheDocument();
    expect(screen.queryByTestId("conversation-details-open-page")).toBeNull();
  });
});
