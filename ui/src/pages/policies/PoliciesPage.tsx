import { Button, Tabs } from "antd";
import { Plus, ShieldCheck } from "lucide-react";
import { Link, useSearchParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { resourceIcons } from "@/components/common/resourceIcons";
import { egressCopy } from "@/components/egress-policy-form/egressPolicyCopy";
import { paths } from "@/router/routes";
import { EgressPoliciesTab } from "./EgressPoliciesTab";
import { PolicyConcepts } from "./PolicyConcepts";

// region Helpers

const TABS = ["egress"] as const;

type TabKey = (typeof TABS)[number];

// region Component

/** Every policy kind on one page, one tab each. The tab lives in the URL, as on the agents page. */
export function PoliciesPage() {
  const [params, setParams] = useSearchParams();
  const requested = params.get("tab");
  const active: TabKey = TABS.includes(requested as TabKey) ? (requested as TabKey) : "egress";

  return (
    <PageFrame
      title={egressCopy.page.title}
      icon={ShieldCheck}
      actions={
        <Link to={paths.egressPolicyNew}>
          <Button type="primary" icon={<Plus size={14} />} data-testid="policies-new-egress">
            {egressCopy.page.createButton}
          </Button>
        </Link>
      }
    >
      <PolicyConcepts />

      <Tabs
        activeKey={active}
        data-testid="policies-tabs"
        onChange={(key) =>
          setParams(
            (current) => {
              const next = new URLSearchParams(current);
              next.set("tab", key);
              return next;
            },
            { replace: true },
          )
        }
        items={[{ key: "egress", label: egressCopy.page.tab, icon: <resourceIcons.egressPolicy size={14} aria-hidden />, children: <EgressPoliciesTab /> }]}
      />
    </PageFrame>
  );
}
