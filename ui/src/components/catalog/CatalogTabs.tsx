import type { ReactNode } from "react";
import { Tabs } from "antd";
import { BookMarked, type LucideIcon } from "lucide-react";
import { useSearchParams } from "react-router-dom";
import type { ApiResource, Catalog } from "@/api";
import { CATALOG_TAB, useCatalogTab } from "./useCatalogTab";

/**
 * A resource list beside the catalog's entries of the same kind, one tab each.
 * Without a catalog there is no tab bar, and the page is the list alone.
 */
export function CatalogTabs({ label, icon: Icon, catalog, catalogList, children }: {
  /** The page's own list, such as "Model configurations". */
  label: string;
  icon: LucideIcon;
  catalog: ApiResource<Catalog>;
  catalogList: ReactNode;
  children: ReactNode;
}) {
  const [, setParams] = useSearchParams();
  const active = useCatalogTab(catalog);
  // A failed read keeps its tab, so the failure can be seen there.
  const shown = active || Boolean(catalog.error) || catalog.data?.configured === true;
  return (
    <Tabs
      activeKey={active ? CATALOG_TAB : "resources"}
      data-testid="catalog-tabs"
      // Each list has its own filters under the same names, so a hidden one must not read them.
      destroyOnHidden
      renderTabBar={shown ? undefined : () => <></>}
      // Only the tab is kept: the other list's search and filters mean nothing here.
      onChange={(key) => setParams(key === CATALOG_TAB ? { tab: CATALOG_TAB } : {}, { replace: true })}
      items={[
        { key: "resources", label, icon: <Icon size={14} aria-hidden />, children },
        { key: CATALOG_TAB, label: "Catalog", icon: <BookMarked size={14} aria-hidden />, children: catalogList },
      ]}
    />
  );
}
