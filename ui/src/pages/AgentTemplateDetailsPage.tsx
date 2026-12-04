import { useMemo, useState } from "react";
import { flushSync } from "react-dom";
import {
  Alert,
  Button,
  Skeleton,
  Space,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
} from "antd";
import type { ColumnsType } from "antd/es/table";
import { useLocation, useNavigate, useParams, useSearchParams, type Blocker } from "react-router-dom";
import { useTheme } from "@emotion/react";
import { Pencil } from "lucide-react";
import { PageFrame } from "@/components/Structure/PageFrame";
import { agentPageUrl } from "@/components/agent/agentUrl";
import { DeleteResourceButton } from "@/components/table/DeleteResourceButton";
import { AgentTemplateForm } from "@/components/agent-template-form/AgentTemplateForm";
import { hasUnshownSpecFields } from "@/components/agent-template-form/unshownFields";
import {
  draftFromTemplate,
  labelsFromDraft,
  specFromDraft,
  templateDraftIssues,
  type AgentTemplateDraft,
} from "@/components/agent-template-form/agentTemplateDraft";
import { SubmitError } from "@/components/common/SubmitError";
import { BackLink } from "@/components/form/BackLink";
import { useBackLink } from "@/router/backLink";
import { FormActions } from "@/components/form/FormActions";
import { toastSaved } from "@/components/form/saveToast";
import { UnsavedChangesModal } from "@/components/form/UnsavedChangesModal";
import { useSubmitValidation } from "@/components/form/useSubmitValidation";
import { useUnsavedChangesGuard } from "@/components/form/useUnsavedChangesGuard";
import { agentTemplatesTab, buildPath, paths } from "@/router/routes";
import { ResourceLink } from "@/components/common/ResourceLink";
import { resourceIcons } from "@/components/common/resourceIcons";
import {
  apiClient,
  useAgentConversations,
  isNotFound,
  useAgentTemplate,
  useAgentTemplatesAcrossNamespaces,
  useInvalidateAgentTemplates,
  type Agent,
  useAgentsAcrossNamespaces,
} from "@/api";
import { agentRevisionCondition } from "./agentRevision";

const { Text, Paragraph } = Typography;

const TAB_PARAM = "tab";
const REFERENCES_PARAM = "referenced-by";

type Reference = { type: "Agent"; key: string; namespace: string; name: string; agent: Agent } | { type: "Template"; key: string; namespace: string; name: string };


export function AgentTemplateDetailsPage() {
  const navigate = useNavigate();
  const location = useLocation();
  const theme = useTheme();
  const { namespace, name } = useParams();
  const [searchParams, setSearchParams] = useSearchParams();
  // Back to wherever the reader came from — a conversation's context panel, say — and
  // to the list when they opened this page directly.
  const back = useBackLink({ to: agentTemplatesTab, label: "Templates" });

  const template = useAgentTemplate(namespace, name);
  const invalidateTemplates = useInvalidateAgentTemplates();

  const [isSubmitting, setSubmitting] = useState(false);
  const [failure, setFailure] = useState<unknown>();

  /*
   * The draft is *derived* from the loaded template until the reader edits it.
   *
   * Carried over unchanged from the edit page this replaces, and for the reason it was
   * written there: seeding it from an effect would be a `setState` inside one, and it
   * would re-seed on every revalidation, discarding whatever had been typed. That is
   * the bug an edit form is most likely to have and least likely to notice.
   *
   * The edit is stamped with the template it belongs to, so opening a different
   * template shows that template rather than the previous one's half-finished changes.
   */
  const ref = template.data?.ref;
  const [edited, setEdited] = useState<{ ref: string; draft: AgentTemplateDraft }>();
  const loaded = useMemo(
    () => (template.data ? draftFromTemplate(template.data) : undefined),
    [template.data],
  );
  const draft = edited && edited.ref === ref ? edited.draft : loaded;
  const setDraft = (next: AgentTemplateDraft) =>
    setEdited({ ref: ref ?? "", draft: next });

  /*
   * Edit mode is keyed by the template too, for the same reason the draft is: a page
   * that stayed in edit mode across a navigation would open the *next* template ready
   * to be changed, which nobody asked for.
   */
  const [editingRef, setEditingRef] = useState<string>();
  const isEditing = ref !== undefined && editingRef === ref;

  /*
   * Whether the draft differs from what was loaded.
   *
   * Compared by value rather than tracked with a flag: a reader who types a character
   * and deletes it again has not changed anything, and being asked to confirm a
   * discard of nothing teaches them to click through the prompt.
   */
  const isDirty =
    isEditing &&
    draft !== undefined &&
    loaded !== undefined &&
    JSON.stringify(draft) !== JSON.stringify(loaded);

  const [isConfirmingDiscard, setConfirmingDiscard] = useState(false);
  const validation = useSubmitValidation(
    draft && isEditing ? templateDraftIssues(draft, { isCreate: false }) : [],
  );

  // One modal for both exits: a blocked route change, or Cancel standing in as one.
  const { blocker: routeBlocker } = useUnsavedChangesGuard(isDirty);
  const discardBlocker: Blocker = isConfirmingDiscard
    ? { state: "blocked", location, proceed: discardEdit, reset: () => setConfirmingDiscard(false) }
    : routeBlocker;

  const activeTab = ["agents", REFERENCES_PARAM].includes(searchParams.get(TAB_PARAM) ?? "") ? REFERENCES_PARAM : "details";
  const setTab = (tab: string) => {
    const next = new URLSearchParams(searchParams);
    if (tab === "details") next.delete(TAB_PARAM);
    else next.set(TAB_PARAM, tab);
    // Carry the router state across, or switching tabs drops the way back.
    setSearchParams(next, { replace: true, state: location.state });
  };

  const missing = template.error !== undefined && isNotFound(template.error);

  const agents = useAgentsAcrossNamespaces(namespace ? [namespace] : undefined);
  const templates = useAgentTemplatesAcrossNamespaces(namespace ? [namespace] : undefined);
  const references = useMemo<Reference[]>(() => [
    ...(agents.data ?? []).filter((agent) => agent.resource.spec.template.ref?.name === name).map((agent) => ({ type: "Agent" as const, key: agent.ref, namespace: agent.namespace, name: agent.name, agent })),
    ...(templates.data ?? []).filter((template) => template.name !== name && (template.resource.spec.tools ?? []).some((tool) => tool.subAgent?.templateRef.name === name)).map((template) => ({ type: "Template" as const, key: template.ref, namespace: template.namespace, name: template.name })),
  ], [agents.data, templates.data, name]);

  /** Leaves edit mode, discarding the draft. Asks first when there is one to lose. */
  function stopEditing() {
    if (isDirty) {
      setConfirmingDiscard(true);
      return;
    }
    discardEdit();
  }

  function discardEdit() {
    setEditingRef(undefined);
    setEdited(undefined);
    setFailure(undefined);
    validation.reset();
    setConfirmingDiscard(false);
  }

  async function save(): Promise<void> {
    if (!draft || !template.data) return;
    setFailure(undefined);
    if (!validation.attempt()) return;
    setSubmitting(true);
    try {
      const updated = await apiClient.agentBuildingBlocks.updateAgentTemplate({
        namespace: template.data.namespace,
        name: template.data.name,
        resource: {
          metadata: {
            ...template.data.resource.metadata,
            name: template.data.name,
            namespace: template.data.namespace,
            labels: labelsFromDraft(draft),
          },
          // Merged onto the spec that was read, so plugins and prompt data sources
          // survive an edit that never mentioned them.
          spec: specFromDraft(draft, template.data.resource.spec),
        },
      });
      // Re-read before leaving edit mode, so the read-only view below is the saved
      // copy. The other order shows the values that were just replaced, which reads
      // as a save that did not take. The sweep reaches the list and the agents derived
      // from it, which this page's own read does not.
      // Swallowed: `refresh` rethrows, so an unguarded re-read here would land in the
      // catch below and report a save that succeeded as one that failed.
      await template.refresh().catch(() => {});
      await invalidateTemplates();
      toastSaved("saved", "agent template", updated.name);
      setEditingRef(undefined);
      setEdited(undefined);
      validation.reset();
    } catch (cause: unknown) {
      setFailure(cause);
    } finally {
      setSubmitting(false);
    }
  }

  async function remove(): Promise<void> {
    if (!template.data) return;
    await apiClient.agentBuildingBlocks.removeAgentTemplate(
      template.data.namespace,
      template.data.name,
    );
  }

  /** Back to the list — this page is about an object that is gone. */
  async function afterDelete(): Promise<void> {
    // Leave edit mode first, or the unsaved-changes guard blocks the navigation below.
    flushSync(() => discardEdit());
    await invalidateTemplates();
    // See the note on the same navigation after a create: the list narrows on `ns`, and
    // the bare `/agent-templates` route is a redirect that carries no query string.
    navigate(`${agentTemplatesTab}&ns=${encodeURIComponent(namespace ?? "")}`);
  }

  const referenceColumns = useMemo<ColumnsType<Reference>>(
    () => [
      {
        title: "Type",
        key: "type",
        render: (_, row) => <Tag>{row.type}</Tag>,
      },
      {
        title: "Name",
        key: "name",
        render: (_, row) => {
          const href = row.type === "Agent"
            ? agentPageUrl(row)
            : buildPath(paths.agentTemplateDetail, { namespace: row.namespace, name: row.name });
          return href ? (
            <ResourceLink
              mono
              to={href}
              icon={row.type === "Agent" ? resourceIcons.agent : resourceIcons.template}
              data-testid={`template-agent-link-${row.name}`}
              css={{ fontSize: 13 }}
            >
              {row.name}
            </ResourceLink>
          ) : (
            <span css={{ fontFamily: theme.font.mono, fontSize: 13 }}>{row.name}</span>
          );
        },
      },
      {
        /*
         * The earliest failed controller stage for this Agent, or Ready when none failed.
         * Looking only for Ready hides compiler failures: structured output on a Codex
         * or Claude harness, for example, stops at Compatible=False and has no Ready
         * condition to display. The controller's reason and message are carried verbatim
         * so the UI cannot drift from the compiler's compatibility decision.
         */
        title: "Revision state",
        key: "state",
        render: (_, row) => {
          if (row.type !== "Agent") return null;
          const conditions = row.agent.resource.status?.conditions ?? [];
          const condition = agentRevisionCondition(conditions);
          if (!condition) {
            return (
              <Tooltip title="The controller has recorded no Ready condition for this Agent yet. That is not a failure — an Agent it has not observed looks exactly like this.">
                <Tag>Not reported</Tag>
              </Tooltip>
            );
          }
          return (
            <Space orientation="vertical" size={2}>
              <Tag
                color={
                  condition.status === "True"
                    ? "success"
                    : condition.type === "Ready"
                      ? "warning"
                      : "error"
                }
              >
                {condition.status === "True"
                  ? "Ready"
                  : (condition.reason ?? `${condition.type} failed`)}
              </Tag>
              {condition.message ? (
                <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>
                  {condition.message}
                </Text>
              ) : null}
            </Space>
          );
        },
      },
      {
        title: "Prepared revision",
        key: "revision",
        render: (_, row) => {
          if (row.type !== "Agent") return null;
          // The revision an agent would be cut from *now*. `desiredRevision` without a
          // successful one means the Agent is still being prepared, which is a different
          // state from having none — so they are shown as different things.
          const successful = row.agent.resource.status?.latestSuccessfulRevision;
          const desired = row.agent.resource.status?.desiredRevision;
          if (successful) {
            return (
              <Text css={{ fontFamily: theme.font.mono, fontSize: 12 }}>
                {successful.slice(0, 12)}
              </Text>
            );
          }
          return (
            <Text css={{ color: theme.color.textMuted, fontSize: 12 }}>
              {desired ? `preparing ${desired.slice(0, 12)}` : "none yet"}
            </Text>
          );
        },
      },
      {
        // The Agent filter selects conversations through their pinned revisions.
        title: "Conversations",
        key: "conversations",
        width: 160,
        render: (_, row) => row.type === "Agent" ? (
          <AgentConversationCount
            namespace={template.data?.namespace}
            name={row.agent.name}
          />
        ) : null,
      },
    ],
    [theme, template.data?.namespace],
  );

  return (
    <>
    <BackLink
      to={back.to}
      resource={back.label}
      // A return steps back through history rather than pushing the origin again, so the
      // browser's Back button has no duplicate entry to land on. The unsaved-changes guard still applies.
      onClick={(event) => {
        if (!back.isReturn) return;
        event.preventDefault();
        navigate(-1);
      }}
    />
    <PageFrame
      title={name ? `Agent template ${name}` : "Agent template"}
      icon={resourceIcons.template}
      description={
        namespace && !missing
          ? `What this agent does, in the ${namespace} namespace.`
          : undefined
      }
      actions={
        <Space size={8}>
          {template.data && !isEditing ? (
            <Button
              icon={<Pencil size={14} />}
              onClick={() => setEditingRef(ref)}
              data-testid="template-edit"
            >
              Edit
            </Button>
          ) : null}
          {/*
            In the header rather than at the foot of the page.

            It used to sit below a rule under the form, which put a destructive action
            somewhere a reader only reaches by scrolling past everything else — and made
            it read as a footnote rather than as one of this page's actions. Outlined for
            the same reason: a text button next to "Edit" and "Back" reads as a link, and
            a link is what people click while meaning to navigate.

            More prominent means the confirmation is doing more work than before, so the
            measured consequence it carries matters more, not less — see the description
            below, which is read off a delete actually performed against a cluster.
          */}
          {template.data ? (
            <DeleteResourceButton
            kind="agent template"
            name={template.data.name}
            onDelete={remove}
            onDeleted={afterDelete}
            label="Delete template"
            outlined
            description="Agents referencing this template cannot prepare new configuration until it is restored or replaced. Existing conversations and last successful revisions are retained."
            />
          ) : null}
        </Space>
      }
    >
      <Space orientation="vertical" size="middle" css={{ display: "flex", maxWidth: 900 }}>
        {missing ? (
          <Alert
            type="warning"
            showIcon
            title="This agent template does not exist"
            description={`No template ${name ?? ""} was found in ${namespace ?? "that namespace"}. It may have been deleted.`}
            data-testid="template-not-found"
          />
        ) : template.error ? (
          <Alert
            type="error"
            showIcon
            title="Could not load this agent template"
            description={template.error.message}
            data-testid="template-load-error"
            action={
              <Button size="small" onClick={() => void template.refresh()}>
                Try again
              </Button>
            }
          />
        ) : null}

        {template.isLoading ? (
          <Skeleton active paragraph={{ rows: 8 }} data-testid="template-loading" />
        ) : null}

        {draft && template.data ? (
          <>
            {isDirty ? <Tag color="warning" data-testid="template-unsaved">Unsaved changes</Tag> : null}
            {(agents.error ?? templates.error) ? <Alert type="error" title="Could not load resources referencing this template" description={(agents.error ?? templates.error)?.message} /> : null}
            <Tabs
              activeKey={activeTab}
              onChange={setTab}
              data-testid="template-tabs"
              items={[
                {
                  key: "details",
                  label: "Details",
                  children: (
                    <Space
                      orientation="vertical"
                      size="middle"
                      css={{ display: "flex" }}
                    >
                      <div data-testid="template-details">
                        {/* The same component in both modes. See this page's note on
                            why a separate read-only view is the wrong shape. */}
                        <AgentTemplateForm
                          draft={draft}
                          onChange={setDraft}
                          isCreate={false}
                          namespace={template.data.namespace}
                          readOnly={!isEditing}
                          fieldFor={validation.field}
                          hasUnshownFields={hasUnshownSpecFields(
                            template.data.resource.spec,
                          )}
                        />
                      </div>

                      {isEditing ? (
                        <FormActions
                          submitLabel="Save"
                          onSubmit={() => void save()}
                          submitting={isSubmitting}
                          cancel={{ onClick: stopEditing }}
                          testIdPrefix="template"
                          blocked={!validation.valid}
                          error={
                            failure !== undefined ? (
                              <SubmitError
                                error={failure}
                                what="agent template"
                                outcome="saved"
                                onRetry={() => void save()}
                                data-testid="template-save-error"
                              />
                            ) : null
                          }
                        />
                      ) : null}
                    </Space>
                  ),
                },
                {
                  key: REFERENCES_PARAM,
                  label: `Referenced by (${references.length})`,
                  children: (
                    <Space
                      orientation="vertical"
                      size="middle"
                      css={{ display: "flex" }}
                    >
                      <Paragraph
                        css={{ margin: 0, color: theme.color.textMuted, fontSize: 12 }}
                      >
                        Agents and templates that reference this reusable template. A template can use it as a sub-agent tool.
                      </Paragraph>

                      <Table<Reference>
                        data-testid="template-agents-table"
                        rowKey={(row) => `${row.type}/${row.key}`}
                        columns={referenceColumns}
                        dataSource={references}
                        pagination={false}
                        locale={{
                          emptyText:
                            "No Agent or template references this template.",
                        }}
                      />
                    </Space>
                  ),
                },
              ]}
            />
          </>
        ) : null}
      </Space>

      <UnsavedChangesModal blocker={discardBlocker} testIdPrefix="template" />
    </PageFrame>
    </>
  );
}


function AgentConversationCount({
  namespace,
  name,
}: {
  namespace: string | undefined;
  name: string | undefined;
}) {
  const theme = useTheme();
  const conversations = useAgentConversations(namespace, name);

  if (conversations.isLoading) {
    return <Skeleton.Input active size="small" style={{ width: 60, height: 18 }} />;
  }
  if (conversations.error) {
    return (
      <Tooltip title={conversations.error.message}>
        <Text
          css={{ color: theme.color.warning, fontSize: 12 }}
          data-testid="template-agent-conversations"
        >
          could not read
        </Text>
      </Tooltip>
    );
  }

  const total = conversations.data?.all.length ?? 0;
  const label = total === 1 ? "1 conversation" : `${total} conversations`;

  // A count taken from a narrowed read says so when the read was narrowed. Without
  // this, a reader refused `all_creators` sees a number that is their own share of
  // the conversations and reads it as the total.
  const refused = conversations.data?.widerReadRefused;

  return refused ? (
    <Tooltip title={`Yours only — the wider read was refused: ${refused}`}>
      <Text
        css={{ color: theme.color.textMuted, fontSize: 12 }}
        data-testid="template-agent-conversations"
      >
        {label} (yours)
      </Text>
    </Tooltip>
  ) : (
    <Text
      css={{ color: theme.color.textMuted, fontSize: 12 }}
      data-testid="template-agent-conversations"
    >
      {label}
    </Text>
  );
}
