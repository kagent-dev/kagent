import { useContext, useId, useState, type ReactNode } from "react";
import { useTheme, type Theme } from "@emotion/react";
import { Alert, Button, Skeleton, Tooltip, Typography } from "antd";
import { Check, ChevronDown, ChevronUp, Copy, KeyRound } from "lucide-react";
import toast from "react-hot-toast";
import type { ConversationPartRendererProps } from "@/appExtensions";
import { invoke } from "@/api/operations";
import { useApiResource } from "@/api/hooks/useApiResource";
import { useInvalidateKeys } from "@/api/hooks/useInvalidateKeys";
import { copyText } from "@/components/common/copyText";
import type { GetAccessRequestResponse, SessionAccess } from "@/generated/kagent/api/v1/access_requests_pb";
import { CodeBlock } from "./CodeBlock";
import { ReportBlockerContext, reportBlockerResult, type ReportBlockerArgs, type ReportBlockerResult } from "./reportBlocker";
import { ToolCallCard } from "./ToolCallCard";

const { Text } = Typography;

// region Styles

function frame(theme: Theme, state: State) {
  const tone = state === "allowed"
    ? { border: theme.color.successBorder, background: theme.color.successBg }
    : state === "pending"
      ? { border: theme.color.warningBorder, background: theme.color.warningBg }
      : { border: theme.color.border, background: theme.color.bgElevated };
  return { border: `1px solid ${tone.border}`, borderRadius: theme.radius.md, background: tone.background,
    padding: theme.space(3), display: "grid", gap: theme.space(2), minWidth: 0 };
}

const row = (theme: Theme) => ({ display: "flex", flexWrap: "wrap", alignItems: "center", gap: theme.space(2) }) as const;

// region Helpers

/** What Resume sends: the key names exactly what was granted, so the agent reports anything else instead of working around it. */
function resumeMessage(key: string) {
  return `You can reach ${key} now. Try again. If something else is blocked, call report_blocker.`;
}
// Also refreshes the session grants in the context panel.
const INVALIDATE = ["accessRequests."];

type State = "pending" | "allowed" | "not_grantable" | "no_block_found";

const HEADING: Record<State, string> = {
  pending: "Access needed",
  allowed: "Access allowed",
  not_grantable: "Can't be granted",
  no_block_found: "Not blocked by policy",
};

/** How the key stands in this session now wins over what the tool said when it ran. */
function stateOf(result: ReportBlockerResult, access?: SessionAccess): State {
  if (access) return access.unblocked ? "allowed" : "pending";
  if (result.status in HEADING) return result.status as State;
  return result.id ? "pending" : "not_grantable";
}

const accessIn = (detail: GetAccessRequestResponse | undefined, sessionId?: string) =>
  detail?.reports.find((r) => r.sessionId === sessionId)?.sessionAccess;

// region Component

/** The card for a `report_blocker` result. Falls back to the plain tool card when the result is not the tool's JSON. */
export function AccessRequestCard(props: ConversationPartRendererProps<"tool_result">) {
  const result = reportBlockerResult(props.part.data.response);
  const { calls } = useContext(ReportBlockerContext);
  if (!result) return <ToolCallCard part={props.part} />;
  const args = calls.get(props.part.data.id as string) ?? {};
  return result.id
    ? <TrackedAccessRequest result={result} args={args} id={result.id} sessionId={props.conversationId} />
    : <AccessRequestFrame state={stateOf(result)} args={args} message={result.message} />;
}

function TrackedAccessRequest({ result, args, id, sessionId }: {
  result: ReportBlockerResult; args: ReportBlockerArgs; id: string; sessionId?: string;
}) {
  const theme = useTheme();
  const { send } = useContext(ReportBlockerContext);
  const invalidate = useInvalidateKeys(INVALIDATE);
  const [busy, setBusy] = useState(false);
  // Kept to retry: a failed grant may already be stored, and granting again re-applies it.
  const [grantError, setGrantError] = useState<string>();
  const [resumed, setResumed] = useState(false);
  // Polls while blocked, so an applied Agent YAML shows up here.
  const detail = useApiResource(["accessRequests.get", id], () => invoke("accessRequests.get", { accessRequestId: id }),
    { refreshInterval: (data) => (accessIn(data, sessionId)?.unblocked ? 0 : 10000) });
  const request = detail.data?.accessRequest;
  const access = accessIn(detail.data, sessionId);
  const state = stateOf(result, access);
  // The agent's own words from this call; a stored report covers a transcript without the call.
  const report = detail.data?.reports.find((r) => r.sessionId === sessionId) ?? detail.data?.reports[0];
  const shown = { target: args.target ?? report?.target ?? request?.key, reason: args.reason ?? report?.reason };

  async function grant() {
    if (!sessionId) return;
    setBusy(true);
    try {
      await invoke("accessRequests.grantForSession", { accessRequestId: id, sessionId });
      setGrantError(undefined);
    } catch (cause) {
      setGrantError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      await invalidate();
      setBusy(false);
    }
  }

  async function resume() {
    if (!send || !request) return;
    setResumed(true);
    await send(resumeMessage(request.key));
  }

  return <AccessRequestFrame state={state} args={shown}>
    {detail.error && <Text data-testid="access-request-card-error" css={{ color: theme.color.dangerText }}>
      Couldn't load this request. {detail.error.message}</Text>}
    {grantError && <Alert data-testid="access-request-card-action-error" type="error" showIcon
      title="Couldn't allow this for the session" description={grantError}
      action={<Button size="small" data-testid="access-request-card-retry" disabled={busy}
        loading={busy} onClick={() => void grant()}>Try again</Button>} />}
    {/* A pending request gets buttons, so their row is held while it loads. */}
    {detail.isLoading && result.status === "pending" && <Skeleton.Button active size="small" css={{ height: 24 }} />}
    {state === "pending" && detail.data && <PendingActions detail={detail.data} access={access} busy={busy}
      onGrant={() => void grant()} />}
    {state === "allowed" && <div css={row(theme)}>
      <Tooltip title={send ? undefined : "Can't send a message right now."}>
        <Button type="primary" size="small" data-testid="access-request-card-resume" disabled={!send || resumed}
          onClick={() => void resume()}>Resume</Button>
      </Tooltip>
      <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>Resume tells the agent to try again.</Text>
    </div>}
  </AccessRequestFrame>;
}

/** This session's grant when the caller may give it, and the Agent YAML for anyone to apply or pass on. */
function PendingActions({ detail, access, busy, onGrant }: {
  detail: GetAccessRequestResponse; access?: SessionAccess; busy: boolean; onGrant: () => void;
}) {
  const theme = useTheme();
  const yamlId = useId();
  const [showYaml, setShowYaml] = useState(false);
  const canGrant = Boolean(access?.canGrant);
  const yaml = detail.agentPolicyYaml;
  const cannotGrant = yaml ? access?.droppedReason || "Ask someone who can update this agent to apply the YAML."
    : "This target can't be allowed.";

  async function copyYaml() {
    if (await copyText(yaml)) toast.success("YAML copied");
    else toast.error("Couldn't copy the YAML");
  }

  return <div css={{ display: "grid", gap: theme.space(2), minWidth: 0 }}>
    {detail.warning && <Alert type="warning" showIcon data-testid="access-request-card-warning" title={detail.warning} />}
    {!canGrant && <Text data-testid="access-request-card-cannot-grant" css={{ fontSize: 13 }}>{cannotGrant}</Text>}
    {(canGrant || yaml) && <div css={row(theme)}>
      {canGrant && <Button type="primary" size="small" data-testid="access-request-card-allow-session"
        disabled={busy} loading={busy} onClick={onGrant}>Allow for this session</Button>}
      {yaml && <Button size="small" data-testid="access-request-card-allow-agent" aria-expanded={showYaml} aria-controls={yamlId}
        icon={showYaml ? <ChevronUp size={14} aria-hidden /> : <ChevronDown size={14} aria-hidden />} iconPlacement="end"
        onClick={() => setShowYaml(!showYaml)}>Allow for agent</Button>}
    </div>}
    {yaml && showYaml && <div id={yamlId} data-testid="access-request-card-yaml" css={{ display: "grid", gap: theme.space(2), minWidth: 0 }}>
      <div css={{ ...row(theme), flexWrap: "nowrap", alignItems: "flex-start" }}>
        {canGrant && <Text css={{ fontSize: 12, color: theme.color.textMuted, flex: 1 }}>
          This YAML allows the origin for all of the agent's sessions. Apply it yourself.</Text>}
        <Button size="small" icon={<Copy size={13} aria-hidden />} css={{ marginInlineStart: "auto", flexShrink: 0 }}
          data-testid="access-request-card-copy" onClick={() => void copyYaml()}>Copy</Button>
      </div>
      <CodeBlock code={yaml} fence="yaml" />
    </div>}
  </div>;
}

/** The parts every state shares: heading, target, and the agent's reason. */
function AccessRequestFrame({ state, args, message, children }: {
  state: State; args: ReportBlockerArgs; message?: string; children?: ReactNode;
}) {
  const theme = useTheme();
  const Icon = state === "allowed" ? Check : KeyRound;
  const iconColor = state === "allowed" ? theme.color.successText : state === "pending" ? theme.color.warningText : theme.color.textMuted;
  return <div data-testid="access-request-card" data-state={state} css={frame(theme, state)}>
    <div css={{ display: "flex", alignItems: "center", gap: theme.space(2) }}>
      <Icon size={16} aria-hidden css={{ color: iconColor, flexShrink: 0 }} />
      <Text data-testid="access-request-card-heading" css={{ color: "inherit", fontWeight: 600 }}>{HEADING[state]}</Text>
    </div>
    {args.target && <Text data-testid="access-request-card-target"
      css={{ fontFamily: theme.font.mono, fontSize: 12, overflowWrap: "anywhere" }}>{args.target}</Text>}
    {args.reason && <div>
      <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>Reason given by the agent</Text>
      <div data-testid="access-request-card-reason" css={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{args.reason}</div>
    </div>}
    {message && <Text data-testid="access-request-card-message" css={{ fontSize: 13 }}>{message}</Text>}
    {children}
  </div>;
}
