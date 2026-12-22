import { expect, test } from "../../fixtures/test";
import { agentConversation, instances } from "../../helpers/app";
import { pressOnce } from "../../helpers/resource";
import { sendAndAwaitTurn } from "../../helpers/conversation";

/**
 * Sharing a conversation: share it as it stands, copy its link, stop sharing,
 * open a link, and continue through one that allows it.
 *
 * A share is over an `AgentInstance`, because the instance *is* the conversation.
 * The gRPC interceptor validates the share token, and the A2A gateway reads the
 * instance as the share's owner; reading it as the visitor would find nothing.
 *
 * ## What a fixture can and cannot prove here
 *
 * It can prove the page spends a token and reports a refusal. It **cannot** prove
 * the header reaches a backend: conversation in mock mode is served by a client-side fake
 * that builds no request, so it reads the registration directly rather than seeing
 * what travelled. That gap is real and recorded in `playwright/DEFERRED.md`; only
 * the live suite can close it.
 */

const CONVERSATION = agentConversation(instances.ready);
/** A read-only link issued before this tab opened: `SEEDED_INSTANCE_SHARE` in the mock. */
const SEEDED_LINK = "/shared/mock-instance-token-seed";
/** One that lets its reader continue, over `instances.ready`: `SEEDED_FORK_SHARE`. */
const SEEDED_FORK_LINK = "/shared/mock-instance-token-fork-seed";

test("conversation sharing: the owner stops a share, shares again, and updates it", async ({ page }) => {
  await page.goto(CONVERSATION);

  await test.step("1. the dialog shows the share the conversation already has", async () => {
    await expect(page.getByTestId("conversation-share")).toBeVisible({ timeout: 30_000 });
    await page.getByTestId("conversation-share").click();
    await expect(page.getByTestId("share-dialog")).toBeVisible();
    await expect(page.getByRole("dialog").getByText("Share session")).toBeVisible();
    await expect(page.getByTestId("share-status")).toContainText("Only messages up until now will be shared");
    await expect(page.getByTestId("share-allow-fork")).toBeChecked();
    // What continuing copies is said wherever it is allowed.
    await expect(page.getByTestId("share-fork-consent")).toBeVisible();
  });

  await test.step("2. the link is copied, never shown", async () => {
    await expect(page.getByTestId("share-copy-link")).toHaveText(/Copy link/);
    await expect(page.getByTestId("share-dialog")).not.toContainText("/shared/");
  });

  await test.step("3. stopping is in the settings, and returns to an unshared dialog", async () => {
    await page.getByTestId("share-settings").click();
    await pressOnce(page.getByTestId("share-stop"));
    await expect(page.getByTestId("share-settings")).toHaveCount(0, { timeout: 15_000 });
    await expect(page.getByTestId("share-allow-fork")).not.toBeChecked();
    await expect(page.getByTestId("share-fork-consent")).toHaveCount(0);
  });

  await test.step("4. Copy link shares the conversation again, read-only", async () => {
    await pressOnce(page.getByTestId("share-copy-link"));
    await expect(page.getByTestId("share-settings")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("share-error")).toHaveCount(0);
    await expect(page.getByTestId("share-allow-fork")).not.toBeChecked();
  });

  await test.step("5. after another turn the share is out of date until it is updated", async () => {
    await page.keyboard.press("Escape");
    await page.reload();
    await sendAndAwaitTurn(page, "And what about the other pods?");
    await page.getByTestId("conversation-share").click();
    await expect(page.getByTestId("share-status")).toContainText("The shared chat is out of date", { timeout: 15_000 });
    // Allowing a fork saves state where the share stands, so it waits for the update.
    await expect(page.getByTestId("share-allow-fork")).toBeDisabled();
    await pressOnce(page.getByTestId("share-update"));
    await expect(page.getByTestId("share-status")).toContainText("Only messages up until now will be shared", { timeout: 15_000 });
    await expect(page.getByTestId("share-allow-fork")).toBeEnabled();
  });
});

test("conversation sharing: the list's menu shares any conversation", async ({ page }) => {
  await page.goto(CONVERSATION);
  const row = page.getByTestId(`rail-conversation-${instances.idle}`);
  await expect(row).toBeVisible({ timeout: 30_000 });
  await row.hover();
  await page.getByTestId(`rail-conversation-menu-${instances.idle}`).click();
  await page.getByRole("menuitem", { name: "Share conversation" }).click();

  await expect(page.getByTestId("share-dialog")).toBeVisible();
  // A conversation other than the open one: nothing about sharing needs it open.
  await expect(page.getByTestId("share-status")).toContainText("Only messages up until now will be shared");
  await expect(page.getByTestId("share-allow-fork")).not.toBeChecked();
  // It was shared before this tab opened, so its settings are on offer.
  await expect(page.getByTestId("share-settings")).toBeVisible();
});

test("conversation sharing: a read-only link opens the conversation with nothing to continue it", async ({ page }) => {
  await page.goto(SEEDED_LINK);

  // Said on the page, not only in the URL: a reader who was sent a link has no
  // other way to know this is somebody else's conversation.
  await expect(page.getByTestId("shared-agent-notice")).toContainText("Shared with you", { timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-error")).toHaveCount(0);
  await expect(page.getByTestId("shared-agent-transcript")).toBeVisible();
  await expect(page.getByTestId("shared-agent-read-only")).toHaveText("This shared conversation is read-only.");
  await expect(page.getByTestId("shared-agent-continue")).toHaveCount(0);
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
});

test("conversation sharing: a link that allows it continues in the reader's own conversation", async ({ page }) => {
  await page.goto(SEEDED_FORK_LINK);

  await expect(page.getByTestId("conversation-message").first()).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-continue")).toHaveText(/Continue conversation as a forked session/);
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
  // The point it continues from is the share's: no snapshot is drawn or chosen.
  await expect(page.locator('[data-testid^="conversation-checkpoint-fork-"]')).toHaveCount(0);

  await pressOnce(page.getByTestId("shared-agent-continue"));
  await expect(page).not.toHaveURL(/\/shared\//, { timeout: 30_000 });
  await expect(page.getByTestId("conversation-input")).toBeVisible({ timeout: 30_000 });
});

test("conversation sharing: a link the backend never issued says only that nothing was found", async ({ page }) => {
  // The assertion that makes the ones above mean something: the fixture refuses a
  // token it cannot resolve, exactly as the controller does.
  await page.goto("/shared/not-a-real-token");

  await expect(page.getByTestId("shared-agent-error")).toContainText("Conversation not found", { timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-error")).toContainText(
    "The requested conversation either doesn't exist or you don't have permission to access it.",
  );
  await expect(page.getByTestId("shared-agent-transcript")).toHaveCount(0);
});

test("conversation sharing: query parameters cannot enable replies", async ({ page }) => {
  await page.goto(`${SEEDED_LINK}?reply`);

  await expect(page.getByTestId("shared-agent-transcript")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-read-only")).toBeVisible();
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
});

test("conversation sharing: a pending question offers no reply or cancellation controls", async ({ page }) => {
  await page.goto(`${CONVERSATION}?conversation=asks`);
  await page.getByTestId("conversation-input").fill("What should I order?");
  await page.getByTestId("conversation-send").click();
  await expect(page.getByTestId("conversation-awaiting-reply")).toBeVisible({ timeout: 20_000 });

  await page.goto(SEEDED_FORK_LINK);
  await expect(page.getByTestId("conversation-awaiting-owner")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("conversation-awaiting-reply")).toHaveCount(0);
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
});
