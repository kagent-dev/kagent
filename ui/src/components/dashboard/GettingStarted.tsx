import { applyNavOverrides, useExtensionNavOverrides } from "@/appExtensions";
import { KagentLogo } from "@/components/branding/KagentLogo";
import { inlineLink } from "@/components/common/linkStyles";
import { DashboardCard } from "@/components/dashboard/DashboardCard";
import { coreNavItems, DOCS_URL } from "@/components/Structure/navItems";
import { env } from "@/env";
import { QuickstartButton } from "@/pages/agents/QuickstartEmptyState";
import { useTheme } from "@emotion/react";
import { ExternalLink } from "lucide-react";
import type { ReactNode } from "react";

/** One line per page worth starting from, keyed by its sidebar entry. */
const CARD_LINES = {
  agents: "One template, plus one harness",
  scheduledRuns: "Run agents at set times",
  models: "OpenAI, Anthropic, Gemini and more",
  mcpServers: "Uses the tools you already have",
  policies: "Default-deny egress",
  prompts: "Keep prompts in one place",
} as const;

const COMMUNITY_LINKS = [
  { label: "GitHub", href: "https://github.com/kagent-dev/kagent", testId: "dashboard-github" },
  { label: "Community", href: "https://kagent.dev/community", testId: "dashboard-community" },
];
const LINKS = [
  { label: "Docs", href: DOCS_URL, testId: "dashboard-docs" },
  ...(env("SHOW_COMMUNITY_LINKS").trim().toLowerCase() === "false" ? [] : COMMUNITY_LINKS),
];

/** The narrowest a card may get before the grid drops to fewer columns, and the widest on a wide screen. */
const CARD_MIN = 220;
const CARD_MAX = 360;
const CARD_GAP = 12;

/** A link that opens in a new tab and says so to screen readers. */
function OutLink({ href, testId, icon, children }: { href: string; testId: string; icon?: boolean; children: ReactNode }) {
  const theme = useTheme();
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      data-testid={testId}
      css={{ ...inlineLink(theme), ...(icon ? { display: "inline-flex", alignItems: "center", gap: theme.space(1) } : {}) }}
    >
      {children}
      {icon ? <ExternalLink size={13} aria-hidden /> : null}
      <span css={{ position: "absolute", width: 1, height: 1, overflow: "hidden", clip: "rect(0 0 0 0)", whiteSpace: "nowrap" }}>
        {" "}(opens in a new tab)
      </span>
    </a>
  );
}

/**
 * The dashboard of an install with nothing in it: a welcome, the Quickstart, and the pages to
 * start from. Cards follow the sidebar, so an entry an extension hides is not offered here.
 */
export function GettingStarted() {
  const theme = useTheme();
  const { color } = theme;
  const cards = applyNavOverrides(coreNavItems, useExtensionNavOverrides()).filter(
    (item) => item.key in CARD_LINES,
  );
  // Only column counts that divide the cards evenly, so no row ends early; the widest that fits wins.
  const columns = [2, 3].filter((count) => count <= cards.length && cards.length % count === 0);
  const columnQueries = Object.fromEntries(
    columns.map((count) => [
      `@container (min-width: ${count * CARD_MIN + (count - 1) * CARD_GAP}px)`,
      { gridTemplateColumns: `repeat(${count}, minmax(0, ${CARD_MAX}px))` },
    ]),
  );

  return (
    <section
      data-testid="dashboard-getting-started"
      aria-labelledby="dashboard-empty-title"
      css={{
        display: "grid",
        justifyItems: "center",
        gap: theme.space(4),
        width: "100%",
        padding: `${theme.space(8)} ${theme.space(6)} ${theme.space(6)}`,
        textAlign: "center",
        borderRadius: theme.radius.lg * 2,
        border: `1px solid ${color.accentBorder}`,
        background: `linear-gradient(180deg, ${color.accentBg} 0%, ${color.bg} 100%)`,
        boxShadow: "0 1px 2px rgba(21, 25, 39, 0.06), 0 8px 24px rgba(21, 25, 39, 0.06)",
        "@media (max-width: 640px)": { padding: `${theme.space(6)} ${theme.space(4)} ${theme.space(4)}` },
      }}
    >
      <span
        aria-hidden
        css={{
          display: "grid",
          placeItems: "center",
          width: 56,
          height: 56,
          borderRadius: "50%",
          border: `1px solid color-mix(in srgb, ${color.accentBorder} 45%, transparent)`,
          background: color.bgElevated,
        }}
      >
        <KagentLogo css={{ width: 30, height: "auto", display: "block" }} />
      </span>
      <div css={{ display: "grid", gap: theme.space(2) }}>
        <h2 id="dashboard-empty-title" css={{ margin: 0, fontSize: 28, lineHeight: 1.2, fontWeight: 600, color: color.text }}>
          Welcome to kagent!
        </h2>
        <p css={{ margin: 0, fontSize: 15, color: color.textMuted }}>
          <span css={{ display: "block" }}>Deploy, manage and govern AI agents on Kubernetes.</span>{" "}
          <span css={{ display: "block" }}>
            Each one runs in its own sandbox on{" "}
            <OutLink href="https://ate.dev/" testId="dashboard-substrate-link">Agent Substrate</OutLink>.
          </span>
        </p>
      </div>
      <QuickstartButton primary large label="Get started" testId="dashboard-quickstart" from="Dashboard" />
      <nav aria-label="kagent links" css={{ display: "flex", flexWrap: "wrap", justifyContent: "center", gap: theme.space(5) }}>
        {LINKS.map(({ label, href, testId }) => (
          <OutLink key={label} href={href} testId={testId} icon>
            {label}
          </OutLink>
        ))}
      </nav>
      <div css={{ width: "100%", containerType: "inline-size", marginTop: theme.space(2) }}>
        <ul
          css={{
            display: "grid",
            gridTemplateColumns: `minmax(0, ${CARD_MAX}px)`,
            // The banner stays full width; the cards keep one size and sit centred in it.
            justifyContent: "center",
            gap: CARD_GAP,
            listStyle: "none",
            margin: 0,
            padding: 0,
            textAlign: "start",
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
      </div>
      <p data-testid="dashboard-cncf" css={{ margin: 0, fontSize: 13, color: color.textMuted }}>
        kagent and Agent Substrate are{" "}
        <OutLink href="https://www.cncf.io/projects/kagent/" testId="dashboard-cncf-link">CNCF Sandbox projects</OutLink>.
      </p>
    </section>
  );
}
