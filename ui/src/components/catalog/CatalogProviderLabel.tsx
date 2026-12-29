import { ProviderIconWithLabel } from "@/components/model-form/ProviderIcon";
import type { CatalogModelSummary } from "@/api";
import { catalogProvider } from "./catalogProviders";

/** A catalog model's provider. A ModelProvider entry is named as written, since its own provider is not known here. */
export function CatalogProviderLabel({ model }: { model: CatalogModelSummary }) {
  if (!model.provider) return <>—</>;
  if (model.providerIsReference) return <>{model.provider}</>;
  const { icon, label } = catalogProvider(model.provider);
  return <ProviderIconWithLabel type={icon} label={label} />;
}
