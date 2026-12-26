import { useState, type ReactNode } from "react";
import { Card } from "antd";
import { useTheme } from "@emotion/react";
import { ChevronDown } from "lucide-react";

/** A page's "Overview" card, collapsible from its header. Each page's open state is kept in localStorage. */
export function OverviewCard({
  storageKey,
  testId,
  children,
}: {
  /** One per page, e.g. "agents". */
  storageKey: string;
  testId?: string;
  children: ReactNode;
}) {
  const theme = useTheme();
  const key = `kagent.overview.${storageKey}.open`;
  // Absent means open, so a first visit shows the explanation.
  const [isOpen, setOpen] = useState(() => window.localStorage.getItem(key) !== "false");
  const bodyId = `overview-${storageKey}-body`;

  function toggle() {
    window.localStorage.setItem(key, String(!isOpen));
    setOpen(!isOpen);
  }

  return (
    <Card
      size="small"
      data-testid={testId}
      css={{ marginBottom: theme.space(4), overflow: "hidden" }}
      styles={{
        header: { padding: 0, borderBottom: isOpen ? undefined : 0 },
        body: isOpen ? undefined : { display: "none" },
      }}
      title={
        <button
          type="button"
          aria-expanded={isOpen}
          aria-controls={bodyId}
          data-testid={testId ? `${testId}-toggle` : undefined}
          onClick={toggle}
          css={{
            display: "flex",
            alignItems: "center",
            gap: theme.space(2),
            width: "100%",
            minHeight: 38,
            padding: `0 ${theme.space(3)}`,
            font: "inherit",
            fontWeight: 600,
            color: theme.color.text,
            background: "transparent",
            border: 0,
            cursor: "pointer",
            textAlign: "left",
            "&:hover": { background: theme.color.rowHoverBg },
            "&:active": { background: theme.color.rowPressBg },
            "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: -2 },
          }}
        >
          <ChevronDown
            size={14}
            aria-hidden
            css={{
              color: theme.color.textMuted,
              transform: isOpen ? undefined : "rotate(-90deg)",
              transition: "transform 120ms ease",
            }}
          />
          Overview
        </button>
      }
    >
      <div id={bodyId}>{children}</div>
    </Card>
  );
}
