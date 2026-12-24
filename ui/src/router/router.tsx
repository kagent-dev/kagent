import { ScheduledRunsPage, ScheduledRunPage } from "@/pages/ScheduledRunsPage";
import { ScheduledRunNewPage } from "@/pages/ScheduledRunNewPage";
import { ScheduledRunEditPage } from "@/pages/ScheduledRunEditPage";
import { createBrowserRouter, Navigate } from "react-router-dom";
import type { RouteObject } from "react-router-dom";
import { AppLayout } from "@/components/Structure/AppLayout";
import { coreNavItems } from "@/components/Structure/navItems";
import { env } from "@/env";
import { paths } from "./routes";
import { RouteErrorBoundary } from "./RouteErrorBoundary";
import { AgentPageOrChatRedirect, ConversationDetailsRedirect } from "./AgentPageOrChatRedirect";
import type { AppExtensionConfig } from "@/appExtensions";
import {
  applyNavOverrides,
  extensionNavItems,
  extensionNavOverrides,
  extensionRouteHandles,
  extensionRoutes,
  extensionShell,
} from "@/appExtensions";
import { DashboardPage } from "@/pages/DashboardPage";
import { AgentsLandingPage } from "@/pages/agents/AgentsLandingPage";
import { HarnessEditPage, HarnessNewPage } from "@/pages/agents/HarnessNewPage";
import { QuickstartPage } from "@/pages/agents/QuickstartPage";
import { HarnessDetailsPage } from "@/pages/agents/HarnessDetailsPage";
import { AgentNewConversationPage } from "@/pages/AgentNewConversationPage";
import { UnmappedConversationsPage } from "@/pages/UnmappedConversationsPage";
import { AgentFormPage } from "@/pages/agents/AgentFormPage";
import { AgentConversationPage } from "@/pages/AgentConversationPage";

import { AgentTemplateNewPage } from "@/pages/AgentTemplateNewPage";
import { AgentTemplateDetailsPage } from "@/pages/AgentTemplateDetailsPage";
import { ModelsPage } from "@/pages/ModelsPage";
import { ModelNewPage } from "@/pages/ModelNewPage";
import { ModelDetailsPage } from "@/pages/ModelDetailsPage";
import { ModelEditPage } from "@/pages/ModelEditPage";
import { McpServersPage } from "@/pages/McpServersPage";
import { McpServerNewPage } from "@/pages/McpServerNewPage";
import { McpServerDetailsPage } from "@/pages/McpServerDetailsPage";
import { PromptsPage } from "@/pages/PromptsPage";
import { CatalogMcpServerPage, CatalogModelPage } from "@/pages/catalog/CatalogEntryPage";
import { CatalogEntryEditPage, CatalogEntryNewPage } from "@/pages/catalog/CatalogEntryFormPages";
import { PoliciesPage } from "@/pages/policies/PoliciesPage";
import { EgressPolicyDetailsPage } from "@/pages/policies/EgressPolicyDetailsPage";
import { EgressPolicyNewPage, EgressPolicyEditPage } from "@/pages/policies/EgressPolicyFormPages";
import { PromptNewPage } from "@/pages/PromptNewPage";
import { PromptDetailPage } from "@/pages/PromptDetailPage";
import { PromptEditPage } from "@/pages/PromptEditPage";
import { SubstratePage } from "@/pages/SubstratePage";
import { SettingsPage } from "@/pages/settings/SettingsPage";
import { AppDetailPage } from "@/pages/AppDetailPage";
import { SharedAgentPage } from "@/pages/SharedAgentPage";
import { LoginPage } from "@/pages/LoginPage";
import { NotFoundPage } from "@/pages/NotFoundPage";

/**
 * Routes inside the app shell, each under a stable key.
 *
 * The keys exist so an extension can say which route it is replacing. Naming
 * the route rather than matching on its path means a replacement keeps working
 * when a path changes, and — more importantly — that a *collision* is still an
 * error: only a contribution that declares what it replaces is allowed to take
 * a path this application already claims.
 */
const coreLayoutRoutes: (RouteObject & { key: string })[] = [
  { key: "dashboard", path: paths.dashboard, element: <DashboardPage /> },
  { key: "agents", path: paths.agents, element: <AgentsLandingPage /> },
  /* One agent, listing its conversations. Four segments, so it cannot collide
     with the two conversation routes below. */
  // Before the two-segment agent routes: `unmapped` is a literal where they expect a
  // namespace, and the router takes the first match.
  { key: "agentsUnmapped", path: paths.agentsUnmapped, element: <UnmappedConversationsPage /> },
  { key: "agentNew", path: paths.agentNew, element: <AgentFormPage /> },
  { key: "agent", path: paths.agent, element: <AgentPageOrChatRedirect /> },
  { key: "agentEdit", path: paths.agentEdit, element: <AgentFormPage /> },
  { key: "agentNewConversation", path: paths.agentNewConversation, element: <AgentNewConversationPage /> },
  /* After the static `/agents/...` segments, which must win over this pattern. */
  { key: "agentDetail", path: paths.agentDetail, element: <ConversationDetailsRedirect /> },
  { key: "agentConversation", path: paths.agentConversation, element: <AgentConversationPage /> },
  { key: "harnessNew", path: paths.harnessNew, element: <HarnessNewPage /> },
  { key: "harnessEdit", path: paths.harnessEdit, element: <HarnessEditPage /> },
  { key: "quickstart", path: paths.quickstart, element: <QuickstartPage /> },
  { key: "harness", path: paths.harness, element: <HarnessDetailsPage /> },
  { key: "agentTemplates", path: paths.agentTemplates, element: <Navigate to={`${paths.agents}?tab=templates`} replace /> },
  {
    key: "agentTemplateNew",
    path: paths.agentTemplateNew,
    element: <AgentTemplateNewPage />,
  },
  /* After `agentTemplateNew`, whose single static segment must win over this. */
  {
    key: "agentTemplateDetail",
    path: paths.agentTemplateDetail,
    element: <AgentTemplateDetailsPage />,
  },
  { key: "models", path: paths.models, element: <ModelsPage /> },
  { key: "modelNew", path: paths.modelNew, element: <ModelNewPage /> },
  { key: "modelDetail", path: paths.modelDetail, element: <ModelDetailsPage /> },
  { key: "modelEdit", path: paths.modelEdit, element: <ModelEditPage /> },
  { key: "mcpServers", path: paths.mcpServers, element: <McpServersPage /> },
  { key: "mcpServerNew", path: paths.mcpServerNew, element: <McpServerNewPage /> },
  { key: "mcpServer", path: paths.mcpServer, element: <McpServerDetailsPage /> },
  { key: "catalogModel", path: paths.catalogModel, element: <CatalogModelPage /> },
  { key: "catalogModelEdit", path: paths.catalogModelEdit, element: <CatalogEntryEditPage list="models" /> },
  { key: "catalogMcpServer", path: paths.catalogMcpServer, element: <CatalogMcpServerPage /> },
  { key: "catalogMcpServerEdit", path: paths.catalogMcpServerEdit, element: <CatalogEntryEditPage list="mcpServers" /> },
  { key: "catalogModelNew", path: paths.catalogModelNew, element: <CatalogEntryNewPage key="Model" kind="Model" /> },
  { key: "catalogVirtualModelNew", path: paths.catalogVirtualModelNew, element: <CatalogEntryNewPage key="VirtualModel" kind="VirtualModel" /> },
  { key: "catalogMcpServerNew", path: paths.catalogMcpServerNew, element: <CatalogEntryNewPage key="MCPServer" kind="MCPServer" /> },
  { key: "policies", path: paths.policies, element: <PoliciesPage /> },
  { key: "egressPolicyNew", path: paths.egressPolicyNew, element: <EgressPolicyNewPage /> },
  { key: "egressPolicyDetail", path: paths.egressPolicyDetail, element: <EgressPolicyDetailsPage /> },
  { key: "egressPolicyEdit", path: paths.egressPolicyEdit, element: <EgressPolicyEditPage /> },
  { key: "prompts", path: paths.prompts, element: <PromptsPage /> },
  { key: "promptNew", path: paths.promptNew, element: <PromptNewPage /> },
  { key: "promptDetail", path: paths.promptDetail, element: <PromptDetailPage /> },
  { key: "promptEdit", path: paths.promptEdit, element: <PromptEditPage /> },
  { key: "scheduledRuns", path: paths.scheduledRuns, element: <ScheduledRunsPage /> },
  { key: "scheduledRunNew", path: paths.scheduledRunNew, element: <ScheduledRunNewPage /> },
  /* `/schedules/new` outranks this pattern on specificity, not on position, so the
     order here is only for reading. */
  { key: "scheduledRun", path: paths.scheduledRun, element: <ScheduledRunPage /> },
  { key: "scheduledRunEdit", path: paths.scheduledRunEdit, element: <ScheduledRunEditPage /> },
  { key: "substrate", path: paths.substrate, element: <SubstratePage /> },
  { key: "settings", path: paths.settings, element: <SettingsPage /> },
  { key: "appDetail", path: paths.appDetail, element: <AppDetailPage /> },
  { key: "sharedAgent", path: paths.sharedAgent, element: <SharedAgentPage /> },
];

/** Every path the app claims, so a colliding contributed route is rejected. */
export const reservedRoutePaths: readonly string[] = [
  paths.login,
  ...coreLayoutRoutes.map((route) => route.path).filter((path) => path !== undefined),
];

/** The routes an extension may declare a replacement for. */
export const coreRouteKeys: readonly string[] = coreLayoutRoutes.map((r) => r.key);

/**
 * Builds the router with every installed extension's pages merged in.
 *
 * Contributed routes are inserted ahead of the catch-all so `*` keeps meaning "not
 * found", and default to rendering inside the shell — a contributed page is a page
 * of this app, not a separate site. `standalone` opts out for full-screen flows.
 *
 * Takes the whole install rather than one config, and reads it only through the
 * selectors, so nothing here has to know how many extensions there are: two
 * extensions' routes are one list, and the singular choices — which shell, which
 * nav overrides — are already reconciled by the time this sees them.
 */
export function createAppRouter(extensions: readonly AppExtensionConfig[]) {
  const contributedRoutes = extensionRoutes(extensions);

  // A contribution that declares `replaces` takes the named route's place, so
  // the original is dropped rather than both matching the same path.
  const replaced = new Set(
    contributedRoutes
      .map((route) => route.replaces)
      .filter((key) => key !== undefined),
  );
  // Whatever an extension said about one of these routes (`routeHandles`, keyed
  // by route key) rides along on its `handle`, which is where `useMatches` hands
  // it back. Passed through unread: the application does not define the shape, so
  // it has nothing to say about it, and a route nobody described carries nothing.
  const handles = extensionRouteHandles(extensions);
  const remainingCoreRoutes = coreLayoutRoutes
    .filter((route) => !replaced.has(route.key))
    .map((route) => {
      const handle = handles[route.key];
      return handle ? { ...route, handle } : route;
    });

  // A replacement owns the chrome AND the frame the pages render into, so it
  // stands in for `AppLayout` here rather than nesting inside it. It is handed
  // the navigation so it renders this application's pages rather than a copy.
  const Layout = extensionShell(extensions).Layout;
  const shell = Layout ? (
    <Layout
      coreNavItems={applyNavOverrides(
        coreNavItems,
        extensionNavOverrides(extensions),
      )}
      extensionNavItems={extensionNavItems(extensions)}
    />
  ) : (
    <AppLayout />
  );

  return createBrowserRouter([
    { path: paths.login, element: <LoginPage />, errorElement: <RouteErrorBoundary /> },
    ...contributedRoutes
      .filter((route) => route.standalone)
      .map(({ path, element }) => ({
        path,
        element,
        errorElement: <RouteErrorBoundary />,
      })),
    {
      element: shell,
      errorElement: <RouteErrorBoundary />,
      children: [
        {
          // Its own errorElement, nested inside the shell route rather than on it:
          // a page crash then replaces only this outlet, so the nav/sidebar stay up.
          errorElement: <RouteErrorBoundary />,
          children: [
            ...remainingCoreRoutes,
            ...contributedRoutes
              .filter((route) => !route.standalone)
              .map(({ path, element, handle }) => ({
                path,
                element,
                ...(handle ? { handle } : {}),
              })),
            { path: "*", element: <NotFoundPage /> },
          ],
        },
      ],
    },
  ], { basename: env("BASE_PATH") || "/" });
}
