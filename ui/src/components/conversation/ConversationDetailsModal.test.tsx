import { render, screen } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { themeFor } from "@/theme/theme";
import { AppExtensionsProvider, type AppExtensionConfig } from "@/appExtensions";
import { mockAgentInstances } from "@/mocks/fixtures";
import { ConversationDetailsModal } from "./ConversationDetailsModal";

const instance = mockAgentInstances[0];

function renderAt(path: string, extensions: AppExtensionConfig[] = [], basename?: string) {
  render(
    <ThemeProvider theme={themeFor("light")}>
      <AppExtensionsProvider extensions={extensions}>
        <MemoryRouter initialEntries={[path]} basename={basename}>
          <ConversationDetailsModal instance={{ data: instance }} open onClose={() => {}} />
        </MemoryRouter>
      </AppExtensionsProvider>
    </ThemeProvider>,
  );
}

const detailsOverride: AppExtensionConfig = {
  id: "product",
  name: "Product",
  agentLinks: { details: (ref) => `/product/conversation?instance=${ref.id}` },
};

describe("ConversationDetailsModal", () => {
  it("links to the conversation's details page from the conversation", () => {
    renderAt(`/agents/${instance.id}/conversation`);
    expect(screen.getByTestId("conversation-details-open-page")).toHaveAttribute(
      "href",
      `/agents/${instance.id}`,
    );
  });

  it("prefixes the link with the router's base path", () => {
    renderAt(`/ui/agents/${instance.id}/conversation`, [], "/ui");
    expect(screen.getByTestId("conversation-details-open-page")).toHaveAttribute(
      "href",
      `/ui/agents/${instance.id}`,
    );
  });

  it("does not offer the details page while already on it, under a base path too", () => {
    renderAt(`/ui/agents/${instance.id}`, [], "/ui");
    expect(screen.getByTestId("conversation-details-fields")).toBeInTheDocument();
    expect(screen.queryByTestId("conversation-details-open-page")).toBeNull();
  });

  it("does not offer the details page while already on it", () => {
    renderAt(`/agents/${instance.id}`);
    expect(screen.getByTestId("conversation-details-fields")).toBeInTheDocument();
    expect(screen.queryByTestId("conversation-details-open-page")).toBeNull();
  });

  it("links where an extension's agentLinks.details says", () => {
    renderAt(`/agents/${instance.id}/conversation`, [detailsOverride]);
    expect(screen.getByTestId("conversation-details-open-page")).toHaveAttribute(
      "href",
      `/product/conversation?instance=${instance.id}`,
    );
  });

  it("does not offer an overridden details page while already on it, query included", () => {
    renderAt(`/product/conversation?instance=${instance.id}`, [detailsOverride]);
    expect(screen.getByTestId("conversation-details-fields")).toBeInTheDocument();
    expect(screen.queryByTestId("conversation-details-open-page")).toBeNull();
  });
});
