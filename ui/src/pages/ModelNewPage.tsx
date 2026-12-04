import { useNavigate } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { BackLink } from "@/components/form/BackLink";
import { toastSaved } from "@/components/form/saveToast";
import { ModelForm } from "@/components/model-form/ModelForm";
import { paths } from "@/router/routes";
import { apiClient, useInvalidateModels, type CreateModelConfigRequest } from "@/api";

/**
 * Create a model configuration.
 *
 * The fields live in `ModelForm`, shared with the edit page. This page owns only the
 * request and where the user goes afterwards.
 */
export function ModelNewPage() {
  const navigate = useNavigate();
  const invalidateModels = useInvalidateModels();

  async function createModel(payload: CreateModelConfigRequest): Promise<void> {
    await apiClient.models.create(payload);
    // Refreshes any list still on screen; SWR does not fetch a key with no mounted
    // subscriber, so the one navigated to re-reads on mount. Guarded, not load-bearing.
    await invalidateModels().catch(() => {});
    // Straight to the list, where the new configuration can be seen — the row is
    // better evidence than a message on the form the user is still looking at.
    toastSaved("created", "model configuration", payload.ref.slice(payload.ref.indexOf("/") + 1));
  }

  return (
    <>
      <BackLink to={paths.models} resource="Models" />
      <PageFrame
        title="Create model"
        description="A model configuration names a provider, a model, and where its credential lives."
      >
        <ModelForm onSubmit={createModel} onSaved={() => void navigate(paths.models)} />
      </PageFrame>
    </>
  );
}
