import type { Theme } from "@emotion/react";

/** A message's label row. 24px tall, so a header button coming or going moves nothing. */
export const messageHeaderCss = (theme: Theme) =>
  ({
    display: "flex",
    alignItems: "center",
    gap: theme.space(2),
    minHeight: 24,
    color: theme.color.textMuted,
    fontSize: 12,
  }) as const;

/** How wide a message's content may grow. */
export const MESSAGE_MAX_WIDTH = "min(80ch, 100%)";
