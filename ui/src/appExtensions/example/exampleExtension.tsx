import { css } from "@emotion/react";
import { Puzzle } from "lucide-react";
import type { AppExtensionConfig } from "@/appExtensions";
import { ExamplePage } from "./ExamplePage";
import { ExampleNavItem } from "./ExampleNavItem";
import { ExampleRailItem } from "./ExampleRailItem";
import { ExampleTenantProvider } from "./ExampleTenantProvider";
import { exampleTeamField } from "./exampleFormFields";
import { exampleAgentCreatorColumn } from "./exampleTableColumns";
import { exampleEditInWindowAction } from "./exampleRowActions";
import { EXAMPLE_PATH } from "./paths";
import {
  ExampleAgentBadge,
  ExampleAgentPageTab,
  ExampleAgentsHeaderAction,
  ExampleBanner,
  ExampleDashboardCard,
  ExampleMessageAction,
  ExampleOverlayWidget,
  ExampleSidebarFooter,
} from "./ExampleSlots";

/**
 * A worked example of the extension contract, exercising every capability the
 * framework offers. It ships as documentation you can run, not as a feature of the
 * application, and is not installed by default.
 *
 * Nothing here is special-cased by the framework: a real extension is a config
 * object of exactly this shape, and installing it is two lines in
 * `src/appExtensions/activeExtensions.ts` — an import, and an entry in the array.
 * Installing a second one alongside it is one more entry.
 */
export const exampleAppExtension: AppExtensionConfig = {
  id: "example",
  name: "Example App Extension",

  // Site-wide: a nav entry positioned between Agents (200) and Models (300).
  navItems: [
    { key: "example", order: 250, path: EXAMPLE_PATH, Component: ExampleNavItem },
  ],

  // The agent rail: an entry between Agent Details (100) and New conversation (200), which
  // is what `order` is for. `agentRailOverrides` would change those two.
  agentRailItems: [
    { key: "exampleRail", order: 150, path: EXAMPLE_PATH, Component: ExampleRailItem },
  ],

  // A tab on the agent page, after Overview (100), Conversations (200) and Schedules (300).
  agentPageTabs: [
    {
      key: "example",
      order: 400,
      label: "Example",
      icon: <Puzzle size={14} aria-hidden />,
      Component: ExampleAgentPageTab,
    },
  ],

  // Retargets the rail's "Agent Details" for a distribution serving that surface
  // itself. Only reachable with a conversation open, which is where the instance id
  // the link takes comes from.
  agentLinks: {
    details: (ref) => `${EXAMPLE_PATH}?instance=${ref.id}`,
  },

  // Site-wide: a whole page merged into the router.
  routes: [{ path: EXAMPLE_PATH, element: <ExamplePage /> }],

  // Per-point components. Keys are checked against the extension point union,
  // and each component against that point's context contract.
  slots: {
    app_shell_appLayout_contentArea_leadingBanner: ExampleBanner,
    app_shell_appLayout_contentArea_globalOverlay: ExampleOverlayWidget,
    app_shell_appLayout_appSidebar_footer: ExampleSidebarFooter,
    app_agents_agentsList_pageHeader_actions: ExampleAgentsHeaderAction,
    app_agents_agentsList_agentListItem_badge: ExampleAgentBadge,
    app_agents_agentConversation_agentConversationMessage_additionalActionsButton: ExampleMessageAction,
    app_dashboard_dashboardOverview_summaryGrid_leadingCard: ExampleDashboardCard,
  },

  // A field added to a core form, mapped into the extension's own CRD shape.
  formFields: [exampleTeamField],

  // A column on a core table. The application has no concept of the dimension
  // this adds, which is the case a column contribution exists for.
  tableColumns: [exampleAgentCreatorColumn],

  // An item in a list row's actions menu, which a slot could not give keyboard
  // navigation or a per-row "not for this one".
  rowActions: [exampleEditInWindowAction],

  // Restyling the host, not just the contributions. The application's own pages
  // pick these up because every one of its components reads its colours and
  // radii from the tokens — nothing here touches a core component.
  theme: {
    tokens: {
      color: { primary: "#0084c0", primaryHover: "#006ba6" },
      radius: { sm: 2, md: 4, lg: 6 },
    },
    globalStyles: css`
      /* What tokens cannot express: a gradient rule under the header, to show
         that an extension reaches styling the application has no token for. */
      [data-testid="app-header"] {
        border-bottom: 1px solid transparent;
        border-image: linear-gradient(90deg, #0084c0, #79d4f8) 1;
      }
    `,
  },

  // Operation overrides and payload reshaping, folded into the data layer's
  // registry by `installExtensionApi`.
  //
  // Only a transform here, deliberately. `baseUrl` is part of the contract, but
  // setting it here
  // would send every call somewhere the mock backend does not answer, so the
  // example would break the app whenever it is switched on. A header is real,
  // observable in the network panel, and harmless.
  api: {
    transforms: {
      "models.list": {
        request: (context) => ({
          ...context,
          headers: { ...context.headers, "x-example-tenant": "example-eu-1" },
        }),
      },
    },
  },

  // App-level context providers, outermost first.
  providers: [ExampleTenantProvider],
};
