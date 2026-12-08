import { useEffect, useRef, useState } from "react";
import { Popover, Typography } from "antd";
import { useTheme } from "@emotion/react";
import { inlineLink } from "@/components/common/linkStyles";

const { Paragraph, Text } = Typography;

const INCLUDE = '{{include "library/key"}}';

/** A "How to use them" link that explains the include tag in a popover. */
export function IncludeHelp() {
  const theme = useTheme();
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      setOpen(false);
      trigger.current?.focus();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open]);

  const content = (
    <div css={{ maxWidth: 360 }} data-testid="prompts-include-help">
      <Paragraph css={{ "&&": { marginBottom: theme.space(2) } }}>
        Add the library to an agent template under <Text code>promptTemplate.dataSources</Text>.
        Then include a fragment in the template&apos;s instructions:
      </Paragraph>
      <Paragraph
        copyable={{ text: INCLUDE, tooltips: ["Copy include tag", "Copied"] }}
        css={{
          "&&": { marginBottom: theme.space(2) },
          fontFamily: theme.font.mono,
          padding: `${theme.space(1)} ${theme.space(2)}`,
          borderRadius: 6,
          background: theme.color.bg,
          border: `1px solid ${theme.color.border}`,
        }}
      >
        {INCLUDE}
      </Paragraph>
      <Paragraph css={{ "&&": { margin: 0 } }}>
        Use the library&apos;s alias, or its name if it has none, and the fragment key.
      </Paragraph>
    </div>
  );

  return (
    <Popover trigger="click" placement="bottomLeft" open={open} onOpenChange={setOpen} content={content}>
      <button
        ref={trigger}
        type="button"
        aria-expanded={open}
        data-testid="prompts-include-help-trigger"
        css={{
          ...inlineLink(theme),
          background: "none",
          border: 0,
          padding: 0,
          font: "inherit",
          cursor: "pointer",
        }}
      >
        How to use them
      </button>
    </Popover>
  );
}
