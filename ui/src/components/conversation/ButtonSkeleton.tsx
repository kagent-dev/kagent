import type { ReactElement } from "react";
import { Skeleton } from "antd";
import { useTheme } from "@emotion/react";

/** A shimmer in the exact box of `button`, which sits invisible and inert underneath so the real one lands in place. */
export function ButtonSkeleton({ button, testId }: { button: ReactElement; testId: string }) {
  const theme = useTheme();
  return (
    <span
      aria-hidden
      inert
      data-testid={testId}
      css={{ position: "relative", display: "inline-flex", verticalAlign: "top" }}
    >
      <span css={{ display: "inline-flex", visibility: "hidden" }}>{button}</span>
      <Skeleton.Button
        active
        block
        css={{
          position: "absolute",
          inset: 0,
          // Doubled and tripled to outrank antd's own skeleton selectors.
          "&&, &&& .ant-skeleton-button": { width: "100%", minWidth: 0, height: "100%", borderRadius: theme.radius.md },
          "@media (prefers-reduced-motion: reduce)": { "&&& .ant-skeleton-button": { animation: "none" } },
        }}
      />
    </span>
  );
}
