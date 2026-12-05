import { useState } from "react";
import { Alert, Button, Tooltip, Typography } from "antd";
import { useTheme, type Theme } from "@emotion/react";
import { X } from "lucide-react";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { invoke } from "@/api/operations";
import { isNotFound } from "@/api/ApiError";
import { useApiResource } from "@/api/hooks/useApiResource";
import { useInvalidateKeys } from "@/api/hooks/useInvalidateKeys";
import { relativeAge } from "@/components/agent-instances/instanceLabels";
import { iconControlStyles } from "@/components/agent/controlStyles";
import type { SessionGrant } from "@/generated/kagent/api/v1/access_requests_pb";
import { Field } from "./AgentContextField";

const { Text } = Typography;

// region Styles

const list = (theme: Theme) =>
  ({
    listStyle: "none",
    margin: 0,
    padding: 0,
    border: `1px solid ${theme.color.border}`,
    borderRadius: theme.radius.md,
    overflow: "hidden",
    minWidth: 0,
  }) as const;

const row = (theme: Theme) =>
  ({
    display: "grid",
    gridTemplateColumns: "minmax(0, 1fr) auto",
    alignItems: "center",
    columnGap: theme.space(2),
    padding: `${theme.space(1.5)} ${theme.space(1)} ${theme.space(1.5)} ${theme.space(2.5)}`,
    minWidth: 0,
    "& + &": { borderTop: `1px solid ${theme.color.border}` },
  }) as const;

const meta = (theme: Theme) => ({ fontSize: 11, lineHeight: "16px", color: theme.color.textMuted }) as const;

const tag = (theme: Theme) =>
  ({
    ...meta(theme),
    padding: "0 5px",
    border: `1px solid ${theme.color.border}`,
    borderRadius: 4,
    cursor: "help",
    "&:focus-visible": { outline: `2px solid ${theme.color.textMuted}`, outlineOffset: 1 },
  }) as const;

// region Helpers

// Also refreshes the access request cards in the transcript.
const INVALIDATE = ["accessRequests."];

/** The origin's host, plus its scheme and port only where they differ from https on 443. */
function originParts(origin: string): { host: string; extra: string } {
  try {
    const { protocol, hostname, port } = new URL(origin);
    const scheme = protocol.replace(/:$/, "");
    const portText = port ? `port ${port}` : "";
    return { host: hostname, extra: scheme === "https" ? portText : [scheme, portText].filter(Boolean).join(", ") };
  } catch {
    return { host: origin, extra: "" };
  }
}

// region Component

/** This session's own grants, with Remove. Renders nothing until loaded, or for a caller who did
 * not create the session; it sits last in the panel, so nothing shifts. */
export function SessionGrants({ sessionId }: { sessionId: string }) {
  const theme = useTheme();
  const invalidate = useInvalidateKeys(INVALIDATE);
  const [busy, setBusy] = useState<string>();
  const [removeError, setRemoveError] = useState<string>();
  const grants = useApiResource(["accessRequests.sessionGrants", sessionId],
    () => invoke("accessRequests.sessionGrants", { sessionId }));

  async function remove(grant: SessionGrant) {
    setBusy(grant.key);
    try {
      await invoke("accessRequests.revokeSessionGrant", { sessionId, key: grant.key });
      setRemoveError(undefined);
    } catch (cause) {
      setRemoveError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      await invalidate();
      setBusy(undefined);
    }
  }

  if (isNotFound(grants.error)) return null;
  const rows = grants.data?.grants ?? [];
  if (!grants.error && rows.length === 0 && !removeError) return null;

  return (
    <Field label="Allowed in this session" hint="Access added to this session alone. Other sessions of the agent stay blocked.">
      {grants.error ? <Text css={{ color: theme.color.dangerText, fontSize: 12 }}>{grants.error.message}</Text> : null}
      {removeError ? (
        <Alert type="error" showIcon data-testid="session-grants-error" title="Couldn't remove access" description={removeError} />
      ) : null}
      {rows.length > 0 ? (
        <ul data-testid="session-grants" css={list(theme)}>
          {rows.map((grant) => (
            <GrantRow
              key={grant.key}
              grant={grant}
              removing={busy === grant.key}
              disabled={Boolean(busy)}
              onRemove={() => void remove(grant)}
            />
          ))}
        </ul>
      ) : null}
    </Field>
  );
}

/** Host first, then when, with a compact Remove at the row's end. */
function GrantRow({ grant, removing, disabled, onRemove }: {
  grant: SessionGrant;
  removing: boolean;
  disabled: boolean;
  onRemove: () => void;
}) {
  const theme = useTheme();
  const { host, extra } = originParts(grant.key);
  const at = grant.createdAt ? timestampDate(grant.createdAt) : undefined;
  return (
    <li data-testid="session-grant" css={row(theme)}>
      <div css={{ display: "grid", gap: 2, minWidth: 0 }}>
        <Tooltip title={grant.key}>
          <span css={{ display: "flex", alignItems: "baseline", gap: theme.space(1.5), minWidth: 0 }}>
            <span
              data-testid="session-grant-key"
              css={{
                fontFamily: theme.font.mono,
                fontSize: 12,
                color: theme.color.text,
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
                minWidth: 0,
              }}
            >
              {host}
            </span>
            {extra ? <span data-testid="session-grant-port" css={{ ...meta(theme), whiteSpace: "nowrap" }}>{extra}</span> : null}
          </span>
        </Tooltip>
        <span css={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: theme.space(1.5), minWidth: 0 }}>
          {grant.removalPending ? (
            <span data-testid="session-grant-pending" css={{ ...meta(theme), color: theme.color.warningText }}>
              The agent may still reach this. Try again.
            </span>
          ) : at ? (
            <Tooltip title={at.toLocaleString()}>
              <span data-testid="session-grant-at" css={meta(theme)}>{relativeAge(at.toISOString())}</span>
            </Tooltip>
          ) : null}
          {grant.droppedReason && !grant.removalPending ? (
            <Tooltip title={grant.droppedReason} trigger={["hover", "focus"]}>
              <span
                data-testid="session-grant-dropped"
                role="note"
                tabIndex={0}
                aria-label={`No effect: ${grant.droppedReason}`}
                css={tag(theme)}
              >
                No effect
              </span>
            </Tooltip>
          ) : null}
        </span>
      </div>
      <Tooltip title="Remove access">
        <Button
          type="text"
          size="small"
          data-testid="session-grant-remove"
          aria-label={`Remove access to ${grant.key}`}
          icon={<X size={14} aria-hidden />}
          disabled={disabled}
          loading={removing}
          onClick={onRemove}
          css={iconControlStyles(theme)}
        />
      </Tooltip>
    </li>
  );
}
