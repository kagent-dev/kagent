import { Alert, Button, Skeleton, Space } from "antd";
import { Link, useNavigate, useParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { BackLink } from "@/components/form/BackLink";
import { toastSaved } from "@/components/form/saveToast";
import { PromptForm } from "@/components/prompts/PromptForm";
import { promptDraftFrom } from "@/components/prompts/promptDraft";
import { buildPath, paths } from "@/router/routes";
import {
  apiClient,
  isNotFound,
  useInvalidatePrompts,
  usePrompt,
  type CreatePromptTemplateRequest,
} from "@/api";

/**
 * Change a prompt library's fragments.
 *
 * The edit half of the pair `PromptForm` serves: the form owns the fields and the
 * rules, this page owns the request and what happens afterwards.
 *
 * The library is read before the form is shown rather than the form appearing empty
 * and filling in: a form that renders blank invites somebody to type into a field
 * about to be overwritten, and on a slow read an empty fragment is indistinguishable
 * from one nobody has written yet.
 *
 * `UpdatePromptTemplate` carries only the fragment map — the ref addresses the
 * ConfigMap, which is why the form's identity fields are locked — so the identity in
 * the payload the form hands over is dropped here rather than sent.
 */
export function PromptEditPage() {
  const navigate = useNavigate();
  const { namespace, name } = useParams<{ namespace: string; name: string }>();
  const library = usePrompt(namespace, name);
  const invalidatePrompts = useInvalidatePrompts();

  // A 404 is a different answer from a failed request: the cluster says there is
  // nothing here to edit, so that branch offers a way back rather than a retry.
  const missing = library.error !== undefined && isNotFound(library.error);

  /** Where a save or a cancel lands: the library itself, which is what changed. */
  const detail =
    namespace && name
      ? buildPath(paths.promptDetail, { namespace, name })
      : paths.prompts;

  async function saveLibrary(payload: CreatePromptTemplateRequest): Promise<void> {
    /*
     * Thrown rather than returned. The route cannot match without both, so this is
     * unreachable — but returning would hand the form a save that wrote nothing and
     * said nothing: no toast, no error, and a navigation away from an unsaved draft.
     * A throw reaches the form's own failure path.
     */
    if (!namespace || !name) {
      throw new Error("A prompt library is addressed by both a namespace and a name.");
    }

    await apiClient.prompts.update(namespace, name, { data: payload.data });
    // Swept rather than re-reading this library alone: an edit changes the list's key
    // count and tags too, on whichever surfaces are still mounted.
    await invalidatePrompts().catch(() => {});
    toastSaved("saved", "prompt library", name);
  }

  return (
    <>
    <BackLink to={paths.prompts} resource="Prompts" />
    <PageFrame
      title={name ? `Edit ${name}` : "Edit prompt library"}
      icon={resourceIcons.prompt}
      description={
        missing ? undefined : "Replaces this library's fragments with what you save."
      }
    >
      <Space
        orientation="vertical"
        size="middle"
        css={(theme) => ({ display: "flex", maxWidth: theme.layout.formWidth })}
      >
        {missing ? (
          <Alert
            type="warning"
            showIcon
            title="This prompt library does not exist"
            description={`No library named ${namespace}/${name} was found in the cluster. It may have been deleted.`}
            data-testid="prompt-edit-not-found"
            action={
              <Link to={paths.prompts}>
                <Button size="small">Back to libraries</Button>
              </Link>
            }
          />
        ) : library.error ? (
          <Alert
            type="error"
            showIcon
            title="Could not load this prompt library"
            description={library.error.message}
            data-testid="prompt-edit-load-error"
            action={
              <Button size="small" onClick={() => void library.refresh()}>
                Try again
              </Button>
            }
          />
        ) : null}

        {library.isLoading ? (
          <Skeleton active paragraph={{ rows: 6 }} data-testid="prompt-edit-loading" />
        ) : null}

        {library.data ? (
          <PromptForm
            initial={promptDraftFrom(library.data)}
            outcome="saved"
            submitLabel="Save"
            // The ref is how the controller addresses the library, so an edit cannot
            // rename one or move it to another namespace.
            identityLocked
            onSubmit={saveLibrary}
            onSaved={() => void navigate(detail)}
            // Handed a callback rather than left to the form's own link back to the
            // list, so Cancel returns to the library being edited — and so the form
            // can ask first when there is a draft to lose.
            onCancel={() => void navigate(detail)}
          />
        ) : null}
      </Space>
    </PageFrame>
    </>
  );
}
