import { Tabs } from "antd";
import { Settings } from "lucide-react";
import { useSearchParams } from "react-router-dom";
import { PageFrame } from "@/components/Structure/PageFrame";
import { AboutTab } from "./AboutTab";

// region Helpers

const TABS = ["about"] as const;

type TabKey = (typeof TABS)[number];

// region Component

/** Application settings, one tab each. The tab lives in the URL, as on the policies page. */
export function SettingsPage() {
  const [params, setParams] = useSearchParams();
  const requested = params.get("tab");
  const active: TabKey = TABS.includes(requested as TabKey) ? (requested as TabKey) : "about";

  return (
    <PageFrame title="Settings" icon={Settings} description="Manage settings for this kagent install.">
      <Tabs
        activeKey={active}
        data-testid="settings-tabs"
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
        items={[{ key: "about", label: "About", children: <AboutTab /> }]}
      />
    </PageFrame>
  );
}
