import { useEffect, useState, type ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { Button } from "antd";
import { Check, Copy, ExternalLink, X } from "lucide-react";
import { copyText } from "@/components/common/copyText";
import { inlineLink } from "@/components/common/linkStyles";
import { productVersion, REPOSITORY, writtenDate } from "@/components/Structure/productVersion";
import { env } from "@/env";
import { halfway } from "@/theme/theme";

// region Helpers

/** A small button that copies `value` and says so in place, without a toast. */
function CopyButton({ value, name }: { value: string; name: string }) {
  const theme = useTheme();
  const [result, setResult] = useState<"copied" | "failed" | null>(null);
  const copied = result === "copied";
  const failed = result === "failed";

  useEffect(() => {
    if (!result) return;
    const timer = window.setTimeout(() => setResult(null), 2000);
    return () => window.clearTimeout(timer);
  }, [result]);

  return (
    <button
      type="button"
      aria-label={`Copy ${name}`}
      data-testid={`about-copy-${name}`}
      data-copied={copied || undefined}
      data-copy-failed={failed || undefined}
      onClick={async () => setResult((await copyText(value)) ? "copied" : "failed")}
      css={{
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        gap: 6,
        flexShrink: 0,
        // Fixed width, so swapping "Copy" for "Copied" or "Copy failed" never moves anything.
        width: 108,
        height: 28,
        paddingInline: 8,
        border: `1px solid ${theme.color.borderStrong}`,
        borderRadius: theme.radius.sm,
        background: "transparent",
        // dangerText: 6.3:1 dark, 7.9:1 light on the card gradient.
        color: copied ? theme.color.successText : failed ? theme.color.dangerText : theme.color.textMuted,
        font: "inherit",
        fontSize: 12,
        cursor: "pointer",
        transition: "none",
        "&:hover": { background: halfway("transparent", theme.color.navPressBg), color: theme.color.text },
        "&:active": { background: theme.color.navPressBg, color: theme.color.text },
        "&:focus-visible": { outline: `2px solid ${theme.color.navFocus}`, outlineOffset: 1 },
      }}
    >
      {copied ? <Check size={14} aria-hidden /> : failed ? <X size={14} aria-hidden /> : <Copy size={14} aria-hidden />}
      {copied ? "Copied" : failed ? "Copy failed" : "Copy"}
    </button>
  );
}

function Row({ label, testId, children }: { label: string; testId: string; children: ReactNode }) {
  const theme = useTheme();
  return (
    <div
      data-testid={testId}
      css={{
        display: "flex",
        alignItems: "center",
        gap: theme.space(4),
        minHeight: 48,
        paddingBlock: theme.space(2),
        boxSizing: "border-box",
        "& + &": { borderTop: `1px solid ${theme.color.border}` },
      }}
    >
      <span css={{ width: 120, flexShrink: 0, color: theme.color.textMuted }}>{label}</span>
      {children}
    </div>
  );
}

// region Component

/** The running build's one identifier (a release's version, or a local build's commit), build date and repository. */
export function AboutTab() {
  const theme = useTheme();
  const version = productVersion(env("VERSION"), env("COMMIT"), env("BUILD_DATE"));

  if (!version || (!version.release && !version.commit)) {
    return (
      <p data-testid="about-empty" css={{ margin: 0, color: theme.color.textMuted }}>
        Version unknown.
      </p>
    );
  }

  const value = { flex: 1, minWidth: 0, overflowWrap: "anywhere" as const, userSelect: "text" as const };

  return (
    <div css={{ maxWidth: 680 }}>
      <p
        data-testid="about-build"
        css={{ margin: `0 0 ${theme.space(2)}`, fontSize: 12, color: theme.color.textMuted }}
      >
        Version Information
      </p>
      <div
        data-testid="about"
        css={{
          paddingInline: theme.space(4),
          border: `1px solid ${theme.color.border}`,
          borderRadius: theme.radius.md,
          background: theme.color.surfaceCard,
        }}
      >
        {version.release ? (
          <Row label="Version" testId="about-version">
            <span data-testid="about-version-value" css={value}>
              {version.tag}
            </span>
            <CopyButton value={version.tag} name="version" />
          </Row>
        ) : (
          <Row label="Commit" testId="about-commit">
            <span
              data-testid="about-commit-value"
              css={{ ...value, fontFamily: theme.font.mono, fontSize: 13 }}
            >
              {version.commit}
            </span>
            <CopyButton value={version.commit} name="commit" />
          </Row>
        )}
        {version.buildDate ? (
          <Row label="Build Date" testId="about-build-date">
            <span data-testid="about-build-date-value" css={value}>
              {writtenDate(version.buildDate)}
            </span>
          </Row>
        ) : null}
        <Row label="Repository" testId="about-repository">
          <span css={value}>
            <a
              href={`https://github.com/${REPOSITORY}`}
              target="_blank"
              rel="noopener noreferrer"
              data-testid="about-repository-link"
              aria-label={`${REPOSITORY} (opens in a new tab)`}
              css={inlineLink(theme)}
            >
              {REPOSITORY}
              <ExternalLink size={12} aria-hidden css={{ marginLeft: 4, verticalAlign: "-1px" }} />
            </a>
          </span>
        </Row>
      </div>
      {version.releaseNotesUrl ? (
        <Button
          href={version.releaseNotesUrl}
          target="_blank"
          rel="noopener noreferrer"
          data-testid="about-release-notes-link"
          aria-label="View release notes (opens in a new tab)"
          icon={<ExternalLink size={14} aria-hidden />}
          iconPlacement="end"
          css={{ marginTop: 12 }}
        >
          View release notes
        </Button>
      ) : null}
    </div>
  );
}
