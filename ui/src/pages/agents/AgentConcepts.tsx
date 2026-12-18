import { Typography } from "antd";
import { OverviewCard } from "@/components/common/OverviewCard";
import { useTheme, type Theme } from "@emotion/react";
import { MessageSquare, Plus, type LucideIcon } from "lucide-react";
import { resourceIcons } from "@/components/common/resourceIcons";
import { Link, useSearchParams } from "react-router-dom";
import { ExtensionSlot } from "@/appExtensions";
import { inlineLink } from "@/components/common/linkStyles";
import { CREATE_OPTIONS, type CreateOption } from "./createOptions";

const { Text } = Typography;


export function AgentConcepts() {
  const theme = useTheme();
  const [, setParams] = useSearchParams();

  const open = (tab: string) =>
    setParams(
      (current) => {
        const next = new URLSearchParams(current);
        next.set("tab", tab);
        return next;
      },
      { replace: true },
    );

  return (
    <OverviewCard storageKey="agents" testId="agent-concepts">
      {/* One sentence per line: each is a separate fact. */}
      <Line theme={theme} testId="concepts-pairing">
        An agent consists of one template (describing what it does), plus one harness (describing where and how it runs).
      </Line>
      <Line theme={theme}>Each conversation you start belongs to that agent.</Line>

      {/*
        Where these names come from, for a reader who has met the other half.

        The runtime words on this page — worker, actor, scheduled — are Agent
        Substrate's, not invented here, and somebody who has read either project's docs
        is served by knowing they are the same words. Said once, at the foot, because it
        is provenance rather than something needed to use the page.
      */}
      <Line theme={theme} testId="concepts-substrate">
        These map to{" "}
        <a
          href="https://github.com/agent-substrate/substrate"
          target="_blank"
          rel="noreferrer"
          css={inlineLink(theme)}
        >
          Agent Substrate
        </a>{" "}
        concepts. A harness draws on a pool of <b>workers</b>, and each session
        runs as an <b>actor</b> scheduled onto one of them.
      </Line>


      {/*
        Full width and reflowing, rather than four boxes at a fixed size.

        The chain is the explanation, so it should read as one line wherever there is
        room for one — and wrap into two rather than shrinking to a column of labels
        nobody can tell apart.
      */}
      <div
        css={{
          display: "flex",
          alignItems: "stretch",
          gap: theme.space(3),
          // Clear of the sentences above: the prose says what the thing is and the
          // diagram is a separate statement of the same, not a continuation of it.
          marginTop: theme.space(5),
          flexWrap: "wrap",
        }}
      >
        {/* The two halves, stacked, because they combine rather than follow one
            another. They share a column so the arrow out of them is one arrow. */}
        <div css={{ display: "grid", gap: theme.space(2), flex: "1 1 260px", minWidth: 0 }}>
          <Box
            kind="AgentTemplate"
            icon={resourceIcons.template}
            create={CREATE_OPTIONS.AgentTemplate}
            detail={CREATE_OPTIONS.AgentTemplate.description}
            onOpen={() => open("templates")}
          />
          <Box
            kind="Harness"
            icon={resourceIcons.harness}
            create={CREATE_OPTIONS.Harness}
            detail={CREATE_OPTIONS.Harness.description}
            onOpen={() => open("harnesses")}
          />
        </div>

        <MergeArrow theme={theme} />
        <Box
          kind="Agent"
          icon={resourceIcons.agent}
          create={CREATE_OPTIONS.Agent}
          detail={CREATE_OPTIONS.Agent.description}
          onOpen={() => open("agents")}
        />
        <FlowArrow theme={theme} />
        <Box kind="Session" icon={MessageSquare} detail="One conversation with an agent, run as a Substrate Actor." />
      </div>

    </OverviewCard>
  );
}

/**
 * One concept, and — where it has a tab — the way to it.
 *
 * A card with an `onOpen` is a button in every sense that matters, so it is one: a
 * `div` with a click handler is unreachable by keyboard and announces nothing, and this
 * is navigation rather than decoration.
 */
function Box({
  kind,
  icon: Icon,
  detail,
  onOpen,
  create,
}: {
  kind: string;
  icon: LucideIcon;
  detail: string;
  onOpen?: () => void;
  /** Adds a corner "+" that goes to this option's create form. */
  create?: CreateOption;
}) {
  const theme = useTheme();
  const interactive = Boolean(onOpen);

  return (
    // The "+" is a sibling of the box button, not a child: a button inside a button is
    // invalid, and a sibling keeps a click on the "+" from also opening the tab.
    <div css={{ position: "relative", display: "flex", flex: "1 1 220px", minWidth: 0 }}>
      <button
        type="button"
        data-testid={`concept-${kind}`}
        disabled={!interactive}
        onClick={onOpen}
        css={{
          flex: 1,
          minWidth: 0,
          textAlign: "left",
          // Centred down the box, because a card that stretches to match the two stacked
          // beside it would otherwise hold its text at the top of an empty rectangle.
          display: "flex",
          flexDirection: "column",
          justifyContent: "center",
          gap: 2,
          font: "inherit",
          padding: `${theme.space(3)} ${theme.space(3)}`,
          // Room for the corner "+" so the text never runs underneath it.
          paddingRight: create ? theme.space(6) : theme.space(3),
          borderRadius: theme.radius.md,
          border: `1px solid ${theme.color.border}`,
          background: theme.color.bg,
          cursor: interactive ? "pointer" : "default",
          ...(interactive
            ? {
                // Hover is halfway to pressed: the same purple tint and edge at half strength.
                "&:hover": {
                  borderColor: `${theme.color.primary}53`,
                  background: `${theme.color.primary}1A`,
                },
                "&:active": {
                  borderColor: `${theme.color.primary}A6`,
                  background: `${theme.color.primary}33`,
                },
                "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}` },
              }
            : {}),
        }}
      >
        <div
          css={{
            fontFamily: theme.font.mono,
            display: "flex",
            alignItems: "center",
            gap: theme.space(2),
            fontSize: 13,
            // The derived one is marked, because it is the one that is not a resource and
            // the confusion is people looking for where to create it.
            color: theme.color.text,
          }}
        >
          <Icon size={14} aria-hidden css={{ flexShrink: 0, color: theme.color.textMuted }} />
          {kind}
        </div>
        <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>{detail}</Text>
      </button>
      {create && (
        <div css={{ position: "absolute", top: 6, right: 6, display: "flex", gap: 4 }}>
          <ExtensionSlot
            id="app_agents_agentsList_overview_createActions"
            context={{ kind: create.kind }}
          />
          <Link
            to={create.to}
            aria-label={`New ${create.kind}`}
            title={`New ${create.kind}`}
            data-testid={`concept-create-${kind}`}
            css={{
              display: "flex",
              padding: 5,
              borderRadius: theme.radius.md,
              // A faint outline at rest (about 2:1) so it doesn't compete with the header's Create
              // button; hover fills it solid and pressed darkens the fill.
              color: theme.color.primaryText,
              border: `1px solid ${theme.color.primaryText}66`,
              background: `${theme.color.primary}14`,
              transition: "none",
              "&:hover": {
                background: theme.color.primary,
                borderColor: theme.color.primaryText,
                color: theme.color.textOnPrimary,
              },
              "&:active": {
                background: theme.color.primaryHover,
                borderColor: theme.color.primaryText,
                color: theme.color.textOnPrimary,
              },
              "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}` },
            }}
          >
            <Plus size={14} />
          </Link>
        </div>
      )}
    </div>
  );
}

/** One sentence, on its own line. */
function Line({
  theme,
  testId,
  children,
}: {
  theme: Theme;
  testId?: string;
  children: React.ReactNode;
}) {
  return (
    <Text
      data-testid={testId}
      css={{
        display: "block",
        color: theme.color.textMuted,
        fontSize: 12,
        // Loose enough that three lines read as three separate facts rather than as a
        // block of text to be got through.
        lineHeight: 1.9,
      }}
    >
      {children}
    </Text>
  );
}

/*
 * The connectors, drawn rather than set in an icon font.
 *
 * A lucide arrow between the boxes was legible and said nothing: the two on the left do
 * not *follow* each other into the Agent, they *combine* into it, and one glyph repeated
 * twice drew the same relationship for both steps. These are two different shapes for
 * two different relationships — a merge and a flow — which is the whole reason the
 * diagram is a diagram.
 *
 * Both are hidden from assistive technology: the prose above says what they say, and an
 * announced "arrow" between two named boxes is noise.
 */

/** Two lines converging into one: the pair becoming an agent. */
export function MergeArrow({ theme }: { theme: Theme }) {
  const id = "concepts-merge";
  return (
    <div
      aria-hidden
      css={{ display: "flex", alignItems: "stretch", flexShrink: 0, width: 44 }}
    >
      <svg width="44" height="100%" viewBox="0 0 44 96" preserveAspectRatio="none" fill="none">
        <defs>
          <linearGradient id={id} x1="0" y1="0" x2="1" y2="0">
            <stop offset="0%" stopColor={theme.color.primaryText} stopOpacity="0.4" />
            <stop offset="100%" stopColor={theme.color.primaryText} />
          </linearGradient>
        </defs>
        {/* From the middle of each box on the left, curving into a single line. */}
        <path
          d="M0 24 C 16 24, 16 48, 28 48"
          stroke={`url(#${id})`}
          strokeWidth="1.5"
          vectorEffect="non-scaling-stroke"
        />
        <path
          d="M0 72 C 16 72, 16 48, 28 48"
          stroke={`url(#${id})`}
          strokeWidth="1.5"
          vectorEffect="non-scaling-stroke"
        />
        <path
          d="M28 48 L 38 48"
          stroke={theme.color.primaryText}
          strokeWidth="1.5"
          vectorEffect="non-scaling-stroke"
        />
        <path
          d="M34 44 L 39 48 L 34 52 Z"
          fill={theme.color.primaryText}
          vectorEffect="non-scaling-stroke"
        />
      </svg>
    </div>
  );
}

/** One line into the next box: the agent becoming a conversation. */
export function FlowArrow({ theme }: { theme: Theme }) {
  const id = "concepts-flow";
  return (
    <div aria-hidden css={{ display: "flex", alignItems: "center", flexShrink: 0 }}>
      {/* Wide enough to read as a connector and opaque enough to be seen: the first
          version faded in from a quarter opacity on a near-black page, which drew a
          lone arrowhead floating between two boxes. */}
      <svg width="44" height="12" viewBox="0 0 44 12" fill="none">
        <defs>
          {/* From a visible purple rather than from the border grey: ramping out of a
              near-invisible colour meant only the last quarter of the line could be
              seen, which read as a lone arrowhead floating between two boxes. */}
          {/*
            User space, not the object's bounding box.

            A gradient defaults to `objectBoundingBox`, and this path is a horizontal
            line — a box with zero height, which degenerates and paints nothing. The
            line was there the whole time and invisible, leaving an arrowhead floating
            between two boxes. The merge arrow above renders because its curves have
            height; this one has none to give.
          */}
          <linearGradient id={id} gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="34" y2="0">
            <stop offset="0%" stopColor={theme.color.primaryText} stopOpacity="0.45" />
            <stop offset="100%" stopColor={theme.color.primaryText} />
          </linearGradient>
        </defs>
        <path d="M0 6 L 34 6" stroke={`url(#${id})`} strokeWidth="1.5" />
        <path d="M30 2 L 36 6 L 30 10 Z" fill={theme.color.primaryText} />
      </svg>
    </div>
  );
}
