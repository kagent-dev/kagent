import { Skeleton } from "antd";
import { useNavigate, useSearchParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { BackLink } from "@/components/form/BackLink";
import { toastSaved } from "@/components/form/saveToast";
import { ModelForm } from "@/components/model-form/ModelForm";
import { modelDraftFrom } from "@/components/model-form/modelDraft";
import { OLLAMA_PROVIDER } from "@/components/model-form/providerInfo";
import { CopyNotice } from "@/components/table/CopyNotice";
import { copyName, copySource, useMountedBlank } from "@/components/table/copyFrom";
import { paths } from "@/router/routes";
import { apiClient, useInvalidateModels, useModel, type CreateModelConfigRequest } from "@/api";

/**
 * Create a model configuration, blank or as a copy of `?from=namespace/name`.
 *
 * The fields live in `ModelForm`, shared with the edit page. This page owns only the
 * request and where the user goes afterwards.
 */
export function ModelNewPage() {
  const navigate = useNavigate();
  const invalidateModels = useInvalidateModels();
  const from = copySource(useSearchParams()[0]);
  const source = useModel(from?.namespace, from?.name);
  const waiting = Boolean(from) && !source.error && !source.data;
  const key = from && `${from.namespace}/${from.name}`;
  const mountedBlank = useMountedBlank(key, !waiting, Boolean(source.data));

  async function createModel(payload: CreateModelConfigRequest): Promise<void> {
    await apiClient.models.create(payload);
    // Refreshes any list still on screen; SWR does not fetch a key with no mounted
    // subscriber, so the one navigated to re-reads on mount. Guarded, not load-bearing.
    await invalidateModels().catch(() => {});
    // Straight to the list, where the new configuration can be seen — the row is
    // better evidence than a message on the form the user is still looking at.
    toastSaved("created", "model configuration", payload.ref.slice(payload.ref.indexOf("/") + 1));
  }

  const draft = from && source.data ? modelDraftFrom(source.data) : undefined;
  // A key typed into the source lives in a Secret named after it and deleted with it, so a copy asks for its own.
  // Ollama never stores one, so a same-named Secret there is the reader's own.
  const ownsKey = draft?.authType === "secret" && draft.provider !== OLLAMA_PROVIDER && draft.apiKeySecret === from?.name;
  const initial = draft && {
    ...draft,
    name: copyName(from?.name ?? ""),
    ...(ownsKey && { authType: "apiKey" as const, apiKeySecret: "", apiKeySecretKey: "" }),
  };

  return (
    <>
      <BackLink to={paths.models} resource="Models" />
      <PageFrame
        title="New model"
        icon={resourceIcons.model}
        description="A model configuration names a provider, a model, and where its credential lives."
      >
        {from && <CopyNotice kind="model" from={from} error={source.error?.message} loaded={Boolean(source.data)} mountedBlank={mountedBlank} testId="model-copy" />}
        {waiting ? (
          <Skeleton active paragraph={{ rows: 6 }} />
        ) : (
          <ModelForm key={key ?? "new"} initial={initial} onSubmit={createModel} onSaved={() => void navigate(paths.models)} />
        )}
      </PageFrame>
    </>
  );
}
