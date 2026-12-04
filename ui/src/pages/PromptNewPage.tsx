import { Skeleton } from "antd";
import { useNavigate, useSearchParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { BackLink } from "@/components/form/BackLink";
import { toastSaved } from "@/components/form/saveToast";
import { PromptForm } from "@/components/prompts/PromptForm";
import { promptDraftFrom } from "@/components/prompts/promptDraft";
import { CopyNotice } from "@/components/table/CopyNotice";
import { copyName, copySource, useMountedBlank } from "@/components/table/copyFrom";
import { paths } from "@/router/routes";
import { apiClient, useInvalidatePrompts, usePrompt, type CreatePromptTemplateRequest } from "@/api";

/**
 * Create a prompt library, blank or as a copy of `?from=namespace/name`.
 *
 * The fields are `PromptForm`, which the detail page's edit mode renders too; this
 * page owns only the request and where the reader lands afterwards.
 */
export function PromptNewPage() {
  const navigate = useNavigate();
  const invalidatePrompts = useInvalidatePrompts();
  const from = copySource(useSearchParams()[0]);
  const source = usePrompt(from?.namespace, from?.name);
  const waiting = Boolean(from) && !source.error && !source.data;
  const key = from && `${from.namespace}/${from.name}`;
  const mountedBlank = useMountedBlank(key, !waiting, Boolean(source.data));

  async function createLibrary(payload: CreatePromptTemplateRequest): Promise<void> {
    await apiClient.prompts.create(payload);
    // Refreshes any list still on screen; SWR does not fetch a key with no mounted
    // subscriber, so the one navigated to re-reads on mount. Guarded, not load-bearing.
    await invalidatePrompts().catch(() => {});
    // Straight to the list, where the new library can actually be seen — a success
    // message on a form the user is still looking at proves less than the row itself.
    toastSaved("created", "prompt library", payload.name);
  }

  const initial = from && source.data ? { ...promptDraftFrom(source.data), name: copyName(source.data.name) } : undefined;

  return (
    <>
      <BackLink to={paths.prompts} resource="Prompts" />
      <PageFrame
        title="New prompt library"
        icon={resourceIcons.prompt}
        description="A library is a named bag of prompt fragments agents can include by key."
      >
        {from && <CopyNotice kind="prompt library" from={from} error={source.error?.message} loaded={Boolean(source.data)} mountedBlank={mountedBlank} testId="prompt-copy" />}
        {waiting ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : (
          <PromptForm key={key ?? "new"} initial={initial} onSubmit={createLibrary} onSaved={() => void navigate(paths.prompts)} />
        )}
      </PageFrame>
    </>
  );
}
