import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import { agentConversation, loadPage } from "../../helpers/app";
import { beginTurn, expectTurnFinished, sendMessage } from "../../helpers/conversation";

// The "Weekly numbers" fixture holds one report_blocker result per state, wrapped the way each
// harness sends it. Its session already has three grants, and its turn waits on access.

const WEEKLY_NUMBERS = "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9";
const STRIPE = "https://api.stripe.com:443";
const card = (page: Page, target: string) => page.getByTestId("access-request-card").filter({ hasText: target });
const grantKeys = (page: Page) => page.getByTestId("session-grant-key");
const METRICS = "metrics-gateway.observability.svc.cluster.local";
// The fixture agent's reply once its waiting task continues. A message without that task's id is refused.
const CONTINUED = "I can reach the sources now.";
const message = (page: Page, text: string) => page.getByTestId("conversation-message").filter({ hasText: text });

async function expectWaitingOnAccess(page: Page) {
  await expect(page.getByTestId("conversation-status")).toHaveText("Waiting for you");
  // The card is the request: no reply form and no copy of the status text.
  await expect(page.getByTestId("conversation-awaiting-reply")).toHaveCount(0);
  await expect(message(page, "is waiting on access to")).toHaveCount(0);
}

async function expectContinued(page: Page) {
  await expect(message(page, CONTINUED)).toHaveCount(1);
  await expect(page.getByTestId("conversation-turn-error")).toHaveCount(0);
  await expect(page.getByTestId("conversation-status")).toHaveCount(0);
}

test("conversation: a blocker report is allowed for this session from its card, and removed from the panel", async ({ page }) => {
  // Wide enough that the agent panel stays open.
  await page.setViewportSize({ width: 1600, height: 900 });
  const stripe = card(page, "api.stripe.com");

  await test.step("1. each result is one card, the calls behind them are hidden, and the turn waits", async () => {
    await loadPage(page, agentConversation(WEEKLY_NUMBERS));
    await expect(page.getByTestId("access-request-card")).toHaveCount(7);
    await expect(page.getByTestId("conversation-tool-call")).toHaveCount(0);
    await expectWaitingOnAccess(page);
  });

  await test.step("2. a report with no request shows the tool's message and no buttons", async () => {
    for (const [target, state] of [["warehouse", "not_grantable"], ["169.254", "not_grantable"], ["api.github.com", "no_block_found"]]) {
      await expect(card(page, target)).toHaveAttribute("data-state", state);
      await expect(card(page, target).getByTestId("access-request-card-message")).not.toBeEmpty();
      await expect(card(page, target).getByRole("button")).toHaveCount(0);
    }
  });

  await test.step("3. the session's grants are in the panel, and their cards are allowed", async () => {
    await expect(grantKeys(page)).toHaveText([METRICS, "api.hubapi.com", "pastebin.com"]);
    // Each row says when it was allowed, not who: the session creator always is.
    await expect(page.getByTestId("session-grant-at")).toHaveCount(3);
    await expect(page.getByTestId("session-grant").filter({ hasText: "pastebin" }).getByTestId("session-grant-dropped"))
      .toHaveText("No effect");
    await expect(card(page, "hubapi")).toHaveAttribute("data-state", "allowed");
    await expect(card(page, "pastebin")).toHaveAttribute("data-state", "allowed");
  });

  await test.step("4. Allow for agent shows the YAML to apply, with its warning", async () => {
    const metrics = card(page, "metrics.analytics.svc");
    await expect(metrics.getByTestId("access-request-card-warning")).toContainText("inside the cluster");
    await metrics.getByTestId("access-request-card-allow-agent").click();
    const yaml = metrics.getByTestId("access-request-card-yaml");
    await expect(yaml).toContainText("kind: EgressPolicy");
    await expect(yaml).toContainText("Then add the policy to Agent analytics/reporting-agent-9d4e2f1");
    await expect(yaml.getByTestId("access-request-card-copy")).toBeVisible();
    await expect(metrics).toHaveAttribute("data-state", "pending");
  });

  await test.step("5. allowing it for this session adds it to the panel", async () => {
    await expect(stripe.getByTestId("access-request-card-reason")).toHaveText("I need last week's charges for the revenue table.");
    await stripe.getByTestId("access-request-card-allow-session").click();
    await expect(stripe).toHaveAttribute("data-state", "allowed");
    await expect(grantKeys(page)).toHaveText([METRICS, "api.hubapi.com", "api.stripe.com", "pastebin.com"]);
  });

  await test.step("6. Resume continues the waiting task", async () => {
    const turn = await beginTurn(page);
    await stripe.getByTestId("access-request-card-resume").click();
    await expectTurnFinished(page, turn);
    await expect(message(page, `You can reach ${STRIPE} now. Try again.`)).toHaveCount(1);
    await expect(stripe.getByTestId("access-request-card-resume")).toBeDisabled();
    await expectContinued(page);
  });

  await test.step("7. removing it in the panel blocks the session again", async () => {
    await page.getByRole("button", { name: `Remove access to ${STRIPE}` }).click();
    await expect(grantKeys(page)).toHaveText([METRICS, "api.hubapi.com", "pastebin.com"]);
    await expect(stripe).toHaveAttribute("data-state", "pending");
    await expect(stripe.getByTestId("access-request-card-allow-session")).toBeVisible();
  });
});

test("conversation: a message from the composer continues a task waiting on access", async ({ page }) => {
  await loadPage(page, agentConversation(WEEKLY_NUMBERS));
  await expectWaitingOnAccess(page);
  await expectTurnFinished(page, await sendMessage(page, "I allowed it. Go on."));
  await expect(message(page, "I allowed it. Go on.")).toHaveCount(1);
  await expectContinued(page);
});
