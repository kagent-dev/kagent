import type { ReactNode } from "react";
import { Button, Input, Tooltip, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { Copy } from "lucide-react";
import toast from "react-hot-toast";
import { copyText } from "@/components/common/copyText";
import { OverviewCard } from "@/components/common/OverviewCard";
import { FlowArrow } from "@/pages/agents/AgentConcepts";

const { Text } = Typography;

const INCLUDE = '{{include "library/key"}}';

/** How a prompt library reaches an agent, as two steps. */
export function PromptsOverview() {
  const theme = useTheme();

  return (
    <OverviewCard storageKey="prompts" testId="prompts-overview">
      <Text css={{ display: "block", color: theme.color.textMuted, fontSize: 12, lineHeight: 1.9 }}>
        Prompt libraries hold reusable prompt fragments that an agent template can include in its instructions.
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
          Put this in an agent template&apos;s system prompt. Use the library&apos;s alias, or its name if it
          has none, and the fragment key.
          <div css={{ display: "flex", gap: theme.space(1), marginTop: theme.space(2) }}>
            <Input
              readOnly
              size="small"
              value={INCLUDE}
              aria-label="Include tag"
              data-testid="prompts-include-example"
              onFocus={(event) => event.currentTarget.select()}
              // Monospace, so ch fits the whole tag; 24px covers padding and border.
              css={{
                width: `calc(${INCLUDE.length}ch + 24px)`,
                maxWidth: "100%",
                fontFamily: theme.font.mono,
                fontSize: 12,
                background: theme.color.surfaceSubtle,
              }}
            />
            <Tooltip title="Copy include tag">
              <Button
                size="small"
                icon={<Copy size={13} />}
                aria-label="Copy include tag"
                data-testid="prompts-include-copy"
                onClick={() =>
                  void copyText(INCLUDE).then((ok) =>
                    ok ? toast.success("Include tag copied") : toast.error("Could not copy the include tag"),
                  )
                }
              />
            </Tooltip>
          </div>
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
