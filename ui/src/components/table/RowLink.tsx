import { useTheme } from "@emotion/react";
import { Link, type LinkProps } from "react-router-dom";
import { ROW_LINK_ATTR } from "./rowClick";

/**
 * The name cell of a row made clickable by `linkRow`: the link the whole row stands for.
 * Semibold body text in the page's text colour, the same size as the other cells; the row carries hover and pressed.
 * `underlineOnHover` marks it as its own link, for a row whose click does something else.
 */
export function RowLink({ underlineOnHover, ...props }: LinkProps & { underlineOnHover?: boolean }) {
  const theme = useTheme();
  return (
    <Link
      {...props}
      {...{ [ROW_LINK_ATTR]: "" }}
      css={{
        "&&, &&:hover, &&:active": { color: theme.color.text, textDecoration: "none" },
        fontFamily: theme.font.body,
        fontSize: "inherit",
        fontWeight: 600,
        letterSpacing: "normal",
        ...(underlineOnHover && { "&&:hover, &&:active": { color: theme.color.text, textDecoration: "underline" } }),
        wordBreak: "break-word",
        borderRadius: 2,
        "&:focus-visible": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 2 },
      }}
    />
  );
}
