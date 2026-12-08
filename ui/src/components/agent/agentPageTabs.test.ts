import { describe, expect, it } from "vitest";
import { mergeAgentPageTabs } from "./agentPageTabs";

const tab = (key: string, order: number) => ({ order, tab: { key } });
const keys = (tabs: { key: string }[]) => tabs.map((t) => t.key);

describe("mergeAgentPageTabs", () => {
  const core = [tab("overview", 100), tab("conversations", 200), tab("schedules", 300)];

  it("places a contributed tab between core tabs by order", () => {
    expect(keys(mergeAgentPageTabs(core, [tab("diagram", 150)]))).toEqual([
      "overview", "diagram", "conversations", "schedules",
    ]);
  });

  it("puts the core tab first on an equal order", () => {
    expect(keys(mergeAgentPageTabs(core, [tab("clash", 100)]))).toEqual([
      "overview", "clash", "conversations", "schedules",
    ]);
  });

  it("sorts contributed tabs among themselves", () => {
    expect(keys(mergeAgentPageTabs([], [tab("b", 500), tab("a", 50)]))).toEqual(["a", "b"]);
  });
});
