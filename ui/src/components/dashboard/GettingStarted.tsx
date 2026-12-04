import { applyNavOverrides, useExtensionNavOverrides } from "@/appExtensions";
import { inlineLink } from "@/components/common/linkStyles";
import { DashboardCard } from "@/components/dashboard/DashboardCard";
import { coreNavItems, DOCS_URL } from "@/components/Structure/navItems";
import { QuickstartButton } from "@/pages/agents/QuickstartEmptyState";
import { useTheme } from "@emotion/react";
import { Typography } from "antd";
import { ExternalLink } from "lucide-react";

/** One line per page worth starting from, keyed by its sidebar entry. */
const CARD_LINES = {
  agents: "Make an agent and chat with it",
  scheduledRuns: "Run agents at set times",
  models: "Add the models your agents use",
  mcpServers: "Add tools for your agents",
  policies: "Limit what agents can reach",
  prompts: "Keep prompts in one place",
} as const;

/** The narrowest a card may get before the grid drops to fewer columns. */
const CARD_MIN = 220;
const CARD_GAP = 16;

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
  // Only column counts that divide the cards evenly, so no row ends early; the widest that fits wins.
  const columns = [2, 3, 4].filter((count) => count < cards.length && cards.length % count === 0);
  if (cards.length > 1) columns.push(cards.length);
  const columnQueries = Object.fromEntries(
    columns.map((count) => [
      `@container (min-width: ${count * CARD_MIN + (count - 1) * CARD_GAP}px)`,
      { gridTemplateColumns: `repeat(${count}, minmax(0, 1fr))` },
    ]),
  );

  return (
    <div data-testid="dashboard-getting-started" css={{ display: "grid", gap: theme.space(6) }}>
      <section
        aria-labelledby="dashboard-empty-title"
        css={{
          display: "flex",
          flexWrap: "wrap",
          alignItems: "center",
          justifyContent: "space-between",
          gap: theme.space(3),
          padding: `${theme.space(4)} ${theme.space(5)}`,
          borderRadius: theme.radius.lg,
          border: `1px solid ${color.accentBorder}`,
          background: `linear-gradient(90deg, ${color.accentBg} 0%, ${color.bgElevated} 70%)`,
        }}
      >
        {/* A plain heading: antd's Title keeps a bottom margin that pulls the text above the button's centre. */}
        <h2
          id="dashboard-empty-title"
          css={{ margin: 0, fontSize: 24, lineHeight: 1.2, fontWeight: 600, color: color.text }}
        >
          Create your first agent
        </h2>
        <QuickstartButton primary large testId="dashboard-quickstart" from="Dashboard" />
      </section>

      <section aria-labelledby="dashboard-next" css={{ display: "grid", gap: theme.space(3), containerType: "inline-size" }}>
        <Typography.Title id="dashboard-next" level={4} css={{ margin: 0 }}>
          Where to go next
        </Typography.Title>
        <ul
          css={{
            display: "grid",
            gridTemplateColumns: "minmax(0, 1fr)",
            gap: CARD_GAP,
            listStyle: "none",
            margin: 0,
            padding: 0,
            ...columnQueries,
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
        <a
          href={DOCS_URL}
          target="_blank"
          rel="noopener noreferrer"
          data-testid="dashboard-docs"
          aria-label="Read the docs (opens in a new tab)"
          css={{
            ...inlineLink(theme),
            justifySelf: "start",
            display: "inline-flex",
            alignItems: "center",
            gap: theme.space(1),
            marginTop: theme.space(1),
          }}
        >
          Read the docs
          <ExternalLink size={14} aria-hidden />
        </a>
      </section>
    </div>
  );
}
