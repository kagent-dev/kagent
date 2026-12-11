import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import { agentConversation, instances, loadPage } from "../../helpers/app";

/** The composer while the agent loads: every button shows disabled in its final place. */

// Dictate shows only where the browser recognizes speech (Chromium, not Firefox).
const BUTTONS = ["attach", "checkpoint", "send"];

async function boxes(page: Page, buttons: string[]) {
  return Promise.all(
    buttons.map(async (name) => {
      const box = await page.getByTestId(`conversation-${name}`).boundingBox();
      expect(box, `${name} has a box`).not.toBeNull();
      return box!;
    }),
  );
}

test("conversation: the composer's buttons load in place, without moving", async ({ page }) => {
  await loadPage(page, agentConversation(instances.ready), { scenario: "slow" });
  const composer = page.getByTestId("conversation-composer");

  const buttons = await page.evaluate(
    (list) => ("SpeechRecognition" in window || "webkitSpeechRecognition" in window ? [...list, "dictate"] : list),
    BUTTONS,
  );

  const held = await test.step("1. each button shows disabled while the agent loads", async () => {
    await expect(composer).toHaveAttribute("aria-busy", "true", { timeout: 15_000 });
    for (const name of buttons) await expect(page.getByTestId(`conversation-${name}`)).toBeDisabled();
    return boxes(page, buttons);
  });

  await test.step("2. the loaded buttons keep their boxes", async () => {
    await expect(composer).not.toHaveAttribute("aria-busy", { timeout: 30_000 });
    await expect(page.getByTestId("conversation-attach")).toBeEnabled();
    const loaded = await boxes(page, buttons);
    for (const [index, name] of buttons.entries()) {
      for (const key of ["x", "y", "width", "height"] as const) {
        expect(loaded[index][key], `${name} ${key}`).toBeCloseTo(held[index][key], 0);
      }
    }
  });
});
