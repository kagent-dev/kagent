import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import { agentConversation, instances, loadPage } from "../../helpers/app";

/** The composer while the agent loads: every button holds its final box as a skeleton. */

// Dictate shows only where the browser recognizes speech (Chromium, not Firefox).
const BUTTONS = ["attach", "checkpoint", "send"];

async function boxes(page: Page, buttons: string[], suffix: string) {
  return Promise.all(
    buttons.map(async (name) => {
      const box = await page.getByTestId(`conversation-${name}${suffix}`).boundingBox();
      expect(box, `${name}${suffix} has a box`).not.toBeNull();
      return box!;
    }),
  );
}

test("conversation: the composer's buttons load in place, without moving", async ({ page }) => {
  await loadPage(page, agentConversation(instances.ready), { scenario: "slow" });
  const composer = page.getByTestId("conversation-composer");

  const buttons = await page.evaluate((list) =>
    "SpeechRecognition" in window || "webkitSpeechRecognition" in window ? [...list, "dictate"] : list, BUTTONS);

  const skeletons = await test.step("1. each button is a skeleton while the agent loads", async () => {
    await expect(composer).toHaveAttribute("aria-busy", "true", { timeout: 15_000 });
    for (const name of buttons) await expect(page.getByTestId(`conversation-${name}-skeleton`)).toBeVisible();
    const held = await boxes(page, buttons, "-skeleton");
    // The painted shimmer fills its box exactly, so what shows is what is measured.
    for (const [index, name] of buttons.entries()) {
      const paint = await page.getByTestId(`conversation-${name}-skeleton`).locator(".ant-skeleton-button").boundingBox();
      for (const key of ["x", "y", "width", "height"] as const) {
        expect(paint![key], `${name} shimmer ${key}`).toBeCloseTo(held[index][key], 0);
      }
    }
    return held;
  });

  await test.step("2. the real buttons take exactly the skeletons' boxes", async () => {
    await expect(page.getByTestId("conversation-attach")).toBeVisible({ timeout: 30_000 });
    await expect(composer).not.toHaveAttribute("aria-busy");
    await expect(page.locator('[data-testid$="-skeleton"]')).toHaveCount(0);
    const loaded = await boxes(page, buttons, "");
    for (const [index, name] of buttons.entries()) {
      for (const key of ["x", "y", "width", "height"] as const) {
        expect(loaded[index][key], `${name} ${key}`).toBeCloseTo(skeletons[index][key], 0);
      }
    }
  });
});

test("conversation: the composer's skeletons hold still under reduced motion", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await loadPage(page, agentConversation(instances.ready), { scenario: "slow" });
  const shimmer = page.getByTestId("conversation-send-skeleton").locator(".ant-skeleton-button");
  await expect(shimmer).toBeVisible({ timeout: 15_000 });
  expect(await shimmer.evaluate((el) => getComputedStyle(el).animationName)).toBe("none");
});
