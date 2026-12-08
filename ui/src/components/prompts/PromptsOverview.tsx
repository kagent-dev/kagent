import type { ReactNode } from "react";
import { Typography } from "antd";
import { useTheme } from "@emotion/react";
import { OverviewCard } from "@/components/common/OverviewCard";
import { FlowArrow } from "@/pages/agents/AgentConcepts";

const { Paragraph, Text } = Typography;

const INCLUDE = '{{include "library/key"}}';

/** How a prompt library reaches an agent, as two steps. */
export function PromptsOverview() {
  const theme = useTheme();

  return (
    <OverviewCard storageKey="prompts" testId="prompts-overview">
      <Text css={{ display: "block", color: theme.color.textMuted, fontSize: 12, lineHeight: 1.9 }}>
        A library holds named fragments. An agent template pulls them into its instructions.
      </Text>
      <div
        css={{
          display: "flex",
          alignItems: "stretch",
          gap: theme.space(3),
          marginTop: theme.space(4),
          flexWrap: "wrap",
        }}
      >
        <Step number={1} title="Add the library to a template">
          List it under <Text code>promptTemplate.dataSources</Text> in the agent template.
        </Step>
        <FlowArrow theme={theme} />
        <Step number={2} title="Include a fragment">
          <Paragraph
            data-testid="prompts-include-example"
            copyable={{ text: INCLUDE, tooltips: ["Copy include tag", "Copied"] }}
            css={{
              "&&": { margin: `${theme.space(1)} 0` },
              fontFamily: theme.font.mono,
              fontSize: 12,
              padding: `${theme.space(1)} ${theme.space(2)}`,
              borderRadius: theme.radius.sm,
              background: theme.color.surfaceSubtle,
              border: `1px solid ${theme.color.border}`,
            }}
          >
            {INCLUDE}
          </Paragraph>
          Use the library&apos;s alias, or its name if it has none, and the fragment key.
        </Step>
      </div>
    </OverviewCard>
  );
}

function Step({ number, title, children }: { number: number; title: string; children: ReactNode }) {
  const theme = useTheme();
  return (
    <div
      css={{
        flex: "1 1 260px",
        minWidth: 0,
        display: "flex",
        gap: theme.space(2),
        padding: theme.space(3),
        borderRadius: theme.radius.md,
        border: `1px solid ${theme.color.border}`,
        background: theme.color.bg,
      }}
    >
      <span
        aria-hidden
        css={{
          flexShrink: 0,
          display: "grid",
          placeItems: "center",
          width: 20,
          height: 20,
          borderRadius: "50%",
          fontSize: 11,
          fontWeight: 600,
          color: theme.color.primaryText,
          background: `${theme.color.primary}24`,
        }}
      >
        {number}
      </span>
      <div css={{ minWidth: 0 }}>
        <div css={{ fontSize: 13, color: theme.color.text, marginBottom: 2 }}>{title}</div>
        <div css={{ color: theme.color.textMuted, fontSize: 12 }}>{children}</div>
      </div>
    </div>
  );
}
