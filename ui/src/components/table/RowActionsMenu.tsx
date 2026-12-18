import { useMemo, type ReactNode } from "react";
import { useTheme } from "@emotion/react";
import { Button, Dropdown } from "antd";
import { ArrowRight, Copy, MoreHorizontal, Pencil, Trash2 } from "lucide-react";
import { Link, useNavigate, type To } from "react-router-dom";
import {
  extensionRowActions,
  isRowActionVisible,
  rowActionLink,
  runRowAction,
  useAppExtensions,
  type ExtensionRowAction,
  type ExtensionRowMenuId,
} from "@/appExtensions";
import { DeleteConfirmModal, useModalState, type DeleteConfirmProps } from "./DeleteConfirmModal";

/** The kinds whose rows show an extension menu, and which menu. Other kinds show none. */
const EXTENSION_MENU_BY_KIND: Record<string, ExtensionRowMenuId> = {
  agent: "app_agents_agentsList_rowMenu",
  "agent template": "app_agents_agentTemplatesList_rowMenu",
  harness: "app_agents_harnessesList_rowMenu",
};

/** A page's own link item, shown after copy. */
export interface RowMenuLink {
  key: string;
  label: string;
  icon: ReactNode;
  to: To;
  /** Router state for the target page, such as where its Back button leads. */
  state?: unknown;
  /** Suffixed with the row's id, like the built-in items' test ids. */
  testId: string;
}

/**
 * A menu label that is a real link, so ctrl/middle-click opens a new tab. A plain click on
 * it navigates through the router; the rest of the item (icon, padding, Enter on the
 * focused item) navigates through the menu's `onClick`, which skips clicks on the anchor.
 */
function linkLabel(to: To, label: string, testId: string, state?: unknown) {
  return (
    <Link to={to} state={state} data-testid={testId}>
      {label}
    </Link>
  );
}

/**
 * The ellipsis menu on a list row: open or edit it, create a copy of it, delete it.
 * Installed extensions can add items between copy and delete for the agent, template and harness kinds.
 * Delete shares `DeleteResourceButton`'s confirmation; the menu item only opens it.
 */
export function RowActionsMenu({
  kind,
  namespace,
  name,
  label,
  detailsTo,
  detailsState,
  editTo,
  editState,
  editLabel = "Edit",
  onEdit,
  copyTo,
  links = [],
  remove,
}: {
  kind: string;
  /** Left out for a resource without one; the row's test ids then use the name alone. */
  namespace?: string;
  name: string;
  /** What the reader calls the row, where that is not its id; used in the button's name and the confirmation. */
  label?: string;
  /** First item, for a row whose own click does something other than open it. */
  detailsTo?: To;
  detailsState?: unknown;
  /** Left out when the resource cannot be edited. */
  editTo?: string;
  /** Router state for the edit page, such as where its Back button leads. */
  editState?: unknown;
  editLabel?: string;
  /** Edit in place, such as a rename dialog, for a row with no edit page. */
  onEdit?: () => void;
  /** The "new" form's address, carrying `?from=` so it opens prefilled. Left out for a resource that cannot be copied. */
  copyTo?: string;
  links?: RowMenuLink[];
  remove: Pick<DeleteConfirmProps, "onDelete" | "onDeleted" | "description" | "forceLabel">;
}) {
  const theme = useTheme();
  const navigate = useNavigate();
  const modal = useModalState();
  // Namespaced, so same-named resources in two namespaces stay distinguishable.
  const id = namespace ? `${namespace}/${name}` : name;
  const row = { kind, namespace: namespace ?? "", name };
  const extensions = useAppExtensions();
  const menuId = EXTENSION_MENU_BY_KIND[kind];
  const menuActions = useMemo(() => (menuId ? extensionRowActions(extensions, menuId) : []), [extensions, menuId]);
  // Not memoized: `visible` may read state outside the row (a flag, the signed-in user),
  // and it is expected to be cheap.
  const extensionActions: { action: ExtensionRowAction; to: string | undefined }[] = menuActions
    .filter((action) => isRowActionVisible(action, row))
    // A link that cannot be built leaves its item out, as a throwing `visible` does.
    .flatMap((action): { action: ExtensionRowAction; to: string | undefined }[] => {
      if (!action.link) return [{ action, to: undefined }];
      const to = rowActionLink(action, row);
      return to === undefined ? [] : [{ action, to }];
    });
  // Where each link item goes, by menu key.
  const linkTargets: Record<string, { to: To; state?: unknown }> = {};
  if (copyTo) linkTargets.copy = { to: copyTo };
  if (detailsTo) linkTargets.details = { to: detailsTo, state: detailsState };
  if (editTo) linkTargets.edit = { to: editTo, state: editState };
  for (const link of links) linkTargets[`link:${link.key}`] = { to: link.to, state: link.state };
  for (const { action, to } of extensionActions) if (to) linkTargets[`extension:${action.id}`] = { to };
  return (
    <>
      <Dropdown
        trigger={["click"]}
        menu={{
          items: [
            ...(detailsTo
              ? [{ key: "details", label: linkLabel(detailsTo, "View details", `row-details-${id}`, detailsState), icon: <ArrowRight size={14} /> }]
              : []),
            ...(editTo
              ? [{ key: "edit", label: linkLabel(editTo, `${editLabel} ${kind}`, `row-edit-${id}`, editState), icon: <Pencil size={14} /> }]
              : onEdit
                ? [{ key: "edit-inline", label: `${editLabel} ${kind}`, icon: <Pencil size={14} />, "data-testid": `row-edit-${id}` }]
                : []),
            ...(copyTo
              ? [{ key: "copy", label: linkLabel(copyTo, `New ${kind} from this`, `row-copy-${id}`), icon: <Copy size={14} /> }]
              : []),
            ...links.map((link) => ({ key: `link:${link.key}`, label: linkLabel(link.to, link.label, `${link.testId}-${id}`, link.state), icon: link.icon })),
            // Prefixed, so an extension's id can never collide with the built-in keys.
            ...extensionActions.map(({ action, to }) => {
              const testId = `row-extension-${action.id}-${id}`;
              return to
                ? { key: `extension:${action.id}`, label: linkLabel(to, action.label, testId), icon: action.icon }
                : { key: `extension:${action.id}`, label: action.label, icon: action.icon, "data-testid": testId };
            }),
            { type: "divider" },
            { key: "delete", label: `Delete ${kind}`, icon: <Trash2 size={14} />, danger: true, "data-testid": `row-delete-${id}` },
          ],
          onClick: ({ key, domEvent }) => {
            // The menu is portalled but still bubbles through the row in React's tree.
            domEvent.stopPropagation();
            if (key in linkTargets) {
              // The anchor already navigated for a click on it; anything else lands here.
              if (!(domEvent.target instanceof Element && domEvent.target.closest("a"))) void navigate(linkTargets[key].to, { state: linkTargets[key].state });
            } else if (key === "delete") modal.show();
            else if (key === "edit-inline") onEdit?.();
            else {
              const action = extensionActions.find((candidate) => `extension:${candidate.action.id}` === key)?.action;
              if (action?.onClick) runRowAction(action, row);
            }
          },
        }}
      >
        <Button
          type="text"
          icon={<MoreHorizontal size={16} />}
          data-testid={`row-actions-${id}`}
          aria-label={`Actions for ${kind} ${label ?? name}`}
          // 32px square whose hit area fills the cell padding, so rows keep their height; hover is the press at half strength.
          css={{
            "&&": { width: 32, height: 32, minWidth: 32, padding: 0, position: "relative", display: "inline-flex", alignItems: "center", justifyContent: "center", transition: "none", color: theme.color.text },
            "&&:hover": { background: theme.color.rowHoverBg, color: theme.color.text },
            "&&:active, &&.ant-dropdown-open": { background: theme.color.rowPressBg, color: theme.color.text },
            "&&:focus-visible": { outline: `2px solid ${theme.color.primaryText}`, outlineOffset: 1 },
            "&&::before": { content: '""', position: "absolute", inset: -16 },
          }}
        />
      </Dropdown>
      {modal.mounted && <DeleteConfirmModal kind={kind} name={label ?? id} {...remove} open={modal.open} onClose={modal.hide} afterClose={modal.afterClose} />}
    </>
  );
}
