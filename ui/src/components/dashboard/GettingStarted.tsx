import { applyNavOverrides, useExtensionNavOverrides } from "@/appExtensions";
import { inlineLink } from "@/components/common/linkStyles";
import { DashboardCard } from "@/components/dashboard/DashboardCard";
import { coreNavItems, DOCS_URL } from "@/components/Structure/navItems";
import { QuickstartButton } from "@/pages/agents/QuickstartEmptyState";
import { useTheme } from "@emotion/react";
import { Typography } from "antd";
import { ExternalLink, Rocket } from "lucide-react";

/** One line per page worth starting from, keyed by its sidebar entry. */
const CARD_LINES = {
  agents: "Make an agent and chat with it",
  scheduledRuns: "Run agents at set times",
  models: "Add the models your agents use",
  mcpServers: "Add tools for your agents",
  policies: "Limit what agents can reach",
  prompts: "Keep prompts in one place",
} as const;

/**
 * The dashboard of an install with nothing in it: the Quickstart first, then the pages to
 * start from. Cards follow the sidebar, so an entry an extension hides is not offered here.
 */
export function GettingStarted() {
  const theme = useTheme();
  const { color } = theme;
  const cards = applyNavOverrides(coreNavItems, useExtensionNavOverrides()).filter(
    (item) => item.key in CARD_LINES,
  );

  return (
    <div data-testid="dashboard-getting-started" css={{ display: "grid", gap: theme.space(6) }}>
      <section
        aria-labelledby="dashboard-empty-title"
        css={{
          display: "grid",
          gridTemplateColumns: "auto minmax(0, 1fr)",
          alignItems: "center",
          gap: theme.space(5),
          padding: theme.space(6),
          borderRadius: theme.radius.lg,
          border: `1px solid ${color.border}`,
          background: `radial-gradient(ellipse at 0% 0%, ${color.accentBg} 0%, transparent 55%), ${color.bgElevated}`,
          "@media (max-width: 640px)": { gridTemplateColumns: "minmax(0, 1fr)" },
        }}
      >
        <div
          aria-hidden
          css={{
            display: "grid",
            placeItems: "center",
            width: 64,
            height: 64,
            borderRadius: "50%",
            border: `1px solid ${color.accentBorder}`,
            background: color.accentBg,
            color: color.accentText,
          }}
        >
          <Rocket size={30} />
        </div>
        <div css={{ display: "grid", justifyItems: "start", gap: theme.space(2), minWidth: 0 }}>
          <Typography.Title id="dashboard-empty-title" level={3} css={{ margin: 0 }}>
            No agents yet
          </Typography.Title>
          <Typography.Text css={{ color: color.textMuted, fontSize: 15 }}>
            The Quickstart creates a harness, a model and example agents for you.
          </Typography.Text>
          <div css={{ marginTop: theme.space(2) }}>
            <QuickstartButton primary large testId="dashboard-quickstart" from="Dashboard" />
          </div>
        </div>
      </section>

      <section aria-labelledby="dashboard-next" css={{ display: "grid", gap: theme.space(3) }}>
        <div css={{ display: "flex", flexWrap: "wrap", alignItems: "baseline", justifyContent: "space-between", gap: theme.space(2) }}>
          <Typography.Title id="dashboard-next" level={4} css={{ margin: 0 }}>
            Where to go next
          </Typography.Title>
          <a
            href={DOCS_URL}
            target="_blank"
            rel="noopener noreferrer"
            data-testid="dashboard-docs"
            aria-label="Read the docs (opens in a new tab)"
            css={{ ...inlineLink(theme), display: "inline-flex", alignItems: "center", gap: theme.space(1) }}
          >
            Read the docs
            <ExternalLink size={14} aria-hidden />
          </a>
        </div>
        <ul
          css={{
            display: "grid",
            gridTemplateColumns: "repeat(auto-fill, minmax(300px, 1fr))",
            gap: theme.space(4),
            listStyle: "none",
            margin: 0,
            padding: 0,
          }}
        >
          {cards.map(({ key, label, path, icon }) => (
            <li key={key} css={{ display: "grid" }}>
              <DashboardCard
                to={path}
                icon={icon}
                label={label}
                description={CARD_LINES[key as keyof typeof CARD_LINES]}
                testId={`dashboard-card-${key}`}
              />
            </li>
          ))}
        </ul>
      </section>
    </div>
  );
}
