import { expect, test } from "../../fixtures/test";
import { agentConversation, instances } from "../../helpers/app";
import { pressOnce } from "../../helpers/resource";
import { sendAndAwaitTurn } from "../../helpers/conversation";

/**
 * Sharing a conversation: create a link, see it listed, revoke it, open one, and
 * fork through one that allows it.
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
/** A link issued before this tab opened — see `SEEDED_INSTANCE_SHARE` in the mock. */
const SEEDED_LINK = `/shared/agent/${instances.ready}/mock-instance-token-seed`;
/** One that lets its reader fork - see `SEEDED_FORK_SHARE` in the mock. */
const SEEDED_FORK_LINK = `/shared/agent/${instances.ready}/mock-instance-token-fork-seed`;
/** The snapshot that link forks from - `SEEDED_CHECKPOINT` in the mock. */
const SEEDED_SNAPSHOT = "3f5b1c88-91d2-4a0e-b7c6-5d1f0a2e9b34";

test("conversation sharing: a link is created, shown once, listed and revoked", async ({ page }) => {
  await page.goto(CONVERSATION);

  await test.step("1. sharing is offered on a conversation", async () => {
    await expect(page.getByTestId("conversation-share")).toBeVisible({ timeout: 30_000 });
    await page.getByTestId("conversation-share").click();
    await expect(page.getByTestId("share-dialog")).toBeVisible();
    await expect(page.getByTestId("share-create")).toBeVisible();
  });

  await test.step("2. a link is read-only unless the owner switches forking on", async () => {
    await expect(page.getByTestId("share-allow-fork")).not.toBeChecked();
    // What a fork copies is said when it is asked for, not before.
    await expect(page.getByTestId("share-fork-consent")).toHaveCount(0);
  });

  await test.step("3. a created link is shown once, and says so", async () => {
    /*
     * Once, and only once: every answer to this button issues another share, so a retry
     * would put a second link in the list and fail the count below rather than here.
     * The dialog opened a step ago and antd is still zooming it in, which is the window
     * in which a click is computed against geometry it no longer has.
     */
    await pressOnce(page.getByTestId("share-create"));

    const fresh = page.getByTestId("share-fresh-link");
    await expect(fresh).toBeVisible({ timeout: 15_000 });
    // The controller stores only a digest, so this is the one moment the token
    // exists to be shown — and the page has to say that rather than imply it can be
    // fetched again.
    await expect(fresh).toContainText("cannot be shown again");
    // A whole link, not a bare token: that is the form a person actually sends.
    await expect(fresh).toContainText("/shared/agent/");
  });

  await test.step("3b. copying says whether it worked", async () => {
    // The token is shown once, so a copy that quietly does nothing loses it. The
    // button reports the outcome rather than implying one.
    await page.getByTestId("share-copy-fresh-link").click();
    await expect(page.getByTestId("share-copy-fresh-link")).toHaveText("Copied");
    await expect(page.getByTestId("share-copy-failed")).toHaveCount(0);
  });

  await test.step("4. the list shows the share, and never the token", async () => {
    const list = page.getByTestId("share-list");
    // Three: the one just created and the two seeded as "issued before this tab
    // opened". Waited for rather than counted immediately — the list reloads after a
    // create, and counting mid-reload reads a number that is about to change.
    await expect(list.locator("tbody tr")).toHaveCount(3, { timeout: 15_000 });
    await expect(page.getByTestId("share-access-mock-share-3")).toHaveText("Read-only");
    await expect(
      list,
      "the list cannot show a token — only its digest is stored",
    ).not.toContainText("mock-instance-token");
  });

  await test.step("5. revoking removes it", async () => {
    await page.locator('[data-testid^="revoke-share-"]').first().click();
    await expect(page.getByTestId("share-list").locator("tbody tr")).toHaveCount(2, {
      timeout: 15_000,
    });
    await expect(page.getByTestId("share-error")).toHaveCount(0);
    // The link on screen may be the one just revoked, and a copy button for a dead
    // link is worse than none.
    await expect(page.getByTestId("share-fresh-link")).toHaveCount(0);
  });
});

test("conversation sharing: a link issued earlier opens the conversation, read-only", async ({
  page,
}) => {
  await test.step("1. it opens and says what it is", async () => {
    await page.goto(SEEDED_LINK);

    // Said on the page, not only in the URL: a reader who was sent a link has no
    // other way to know this is somebody else's conversation.
    await expect(page.getByTestId("shared-agent-notice")).toContainText("read-only", {
      timeout: 30_000,
    });
    await expect(page.getByTestId("shared-agent-error")).toHaveCount(0);
  });

  await test.step("2. the conversation is there", async () => {
    await expect(page.getByTestId("shared-agent-transcript")).toBeVisible();
    await expect(page.getByTestId("conversation-message").first()).toBeVisible({
      timeout: 30_000,
    });
  });

  await test.step("3. a read-only link offers no composer", async () => {
    // An input that could not send is worse than none: the send would be refused by
    // the controller and the reader would have typed for nothing.
    await expect(page.getByTestId("conversation-input")).toHaveCount(0);
  });
});

test("conversation sharing: the owner makes a link that lets people fork a copy", async ({ page }) => {
  await page.goto(CONVERSATION);
  await expect(page.getByTestId("conversation-share")).toBeVisible({ timeout: 30_000 });
  await page.getByTestId("conversation-share").click();

  await test.step("1. switching forking on says what a fork copies before anything is made", async () => {
    await page.getByTestId("share-allow-fork").click();
    await expect(page.getByTestId("share-allow-fork")).toBeChecked();
    await expect(page.getByTestId("share-fork-consent")).toContainText("agent's files and full history");
    await expect(page.getByTestId("share-fork-consent")).toContainText("Copies already made are not removed");
    // The seeded agent's Harness is kagent with its own image, which may be built on
    // a Python runtime that stored callers' credentials: the owner is told to check.
    await expect(page.getByTestId("share-custom-image-warning")).toContainText("v1.0.2");
  });

  await test.step("2. the link is listed with the snapshot it forks from", async () => {
    await pressOnce(page.getByTestId("share-create"));
    await expect(page.getByTestId("share-fresh-link")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("share-access-mock-share-3")).toContainText("Fork from", {
      timeout: 15_000,
    });
    await expect(page.getByTestId("share-error")).toHaveCount(0);
  });
});

test("conversation sharing: the list's menu can allow forking only for the open conversation", async ({
  page,
}) => {
  await page.goto(CONVERSATION);
  await expect(page.getByTestId("conversation-share")).toBeVisible({ timeout: 30_000 });
  const allowFork = page.getByTestId("share-allow-fork");
  const shareFromRow = async (id: string) => {
    const entry = page.getByRole("menuitem", { name: "Share conversation" });
    await expect(async () => {
      if (!(await allowFork.isVisible())) {
        if (!(await entry.isVisible())) {
          await page.getByTestId(`rail-conversation-menu-${id}`).click({ force: true });
        }
        await entry.click();
      }
      await expect(allowFork).toBeVisible();
    }).toPass({ timeout: 30_000 });
  };

  await test.step("1. the open conversation's row opens the page's dialog", async () => {
    await shareFromRow(instances.ready);
    await expect(allowFork).toBeEnabled();
  });

  await test.step("2. another conversation's row has no snapshots to fork from", async () => {
    // A fresh page, so the dialog asserted on is the row's and not the one still open.
    await page.goto(CONVERSATION);
    await expect(page.getByTestId("conversation-share")).toBeVisible({ timeout: 30_000 });
    await shareFromRow(instances.idle);
    await expect(allowFork).toBeDisabled();
  });
});

test("conversation sharing: a snapshot saved for a link is named for it", async ({ page }) => {
  await page.goto(CONVERSATION);
  // A turn nobody has saved, so making the link has to save one.
  await sendAndAwaitTurn(page, "One more question, so the latest turn has no snapshot.");

  await page.getByTestId("conversation-share").click();
  await page.getByTestId("share-allow-fork").click();
  await pressOnce(page.getByTestId("share-create"));
  // Longer than the other links here: this one saves a snapshot and names it first.
  await expect(page.getByTestId("share-fresh-link")).toBeVisible({ timeout: 30_000 });

  // Not the two ids the controller generates: the row, the mark and a reader's
  // copy are all called this.
  await expect(page.getByTestId("share-list")).toContainText("Fork from “Shared ", { timeout: 15_000 });
});

test("conversation sharing: a link that allows it forks into the reader's own conversation", async ({
  page,
}) => {
  await test.step("1. the page says a fork is on offer, and where from", async () => {
    await page.goto(SEEDED_FORK_LINK);
    await expect(page.getByTestId("shared-agent-notice")).toContainText(
      "You can fork it from the marked snapshot to continue in your own copy.",
      { timeout: 30_000 },
    );
    await expect(page.getByTestId(`conversation-checkpoint-fork-${SEEDED_SNAPSHOT}`)).toBeVisible({
      timeout: 30_000,
    });
  });

  await test.step("2. the snapshot is the owner's: a reader forks it and nothing else", async () => {
    await expect(page.getByTestId(`conversation-checkpoint-delete-${SEEDED_SNAPSHOT}`)).toHaveCount(0);
    await expect(page.getByTestId(`conversation-checkpoint-rename-${SEEDED_SNAPSHOT}`)).toHaveCount(0);
    await expect(page.getByTestId(`conversation-checkpoint-share-${SEEDED_SNAPSHOT}`)).toHaveCount(0);
    await expect(page.getByTestId("conversation-input")).toHaveCount(0);
  });

  await test.step("3. forking opens a conversation the reader can reply in", async () => {
    await pressOnce(page.getByTestId(`conversation-checkpoint-fork-${SEEDED_SNAPSHOT}`));
    await expect(page).not.toHaveURL(/\/shared\//, { timeout: 30_000 });
    await expect(page.getByTestId("shared-agent-fork-error")).toHaveCount(0);
    await expect(page.getByTestId("conversation-input")).toBeVisible({ timeout: 30_000 });
  });
});

test("conversation sharing: a read-only link offers no fork", async ({ page }) => {
  await page.goto(SEEDED_LINK);

  // The snapshot exists on the owner's page; a link that does not name it draws nothing.
  await expect(page.getByTestId("conversation-message").first()).toBeVisible({ timeout: 30_000 });
  await expect(page.locator('[data-testid^="conversation-checkpoint-fork-"]')).toHaveCount(0);
});

test("conversation sharing: a token the backend never issued is refused", async ({ page }) => {
  // The assertion that makes the one above mean something: the fixture refuses a
  // token it cannot resolve, exactly as the controller does. Without it, a build
  // that mangled the token would serve the conversation anyway and the miss would
  // read on screen as success.
  await page.goto(`/shared/agent/${instances.ready}/not-a-real-token`);

  await expect(page.getByTestId("shared-agent-error")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-transcript")).toHaveCount(0);
});

test("conversation sharing: query parameters cannot enable replies", async ({ page }) => {
  await page.goto(`${SEEDED_LINK}?reply`);

  await expect(page.getByTestId("shared-agent-transcript")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("shared-agent-notice")).toContainText("read-only");
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
});

test("conversation sharing: a pending question offers no reply or cancellation controls", async ({ page }) => {
  await page.goto(`${CONVERSATION}?conversation=asks`);
  await page.getByTestId("conversation-input").fill("What should I order?");
  await page.getByTestId("conversation-send").click();
  await expect(page.getByTestId("conversation-awaiting-reply")).toBeVisible({ timeout: 20_000 });

  await page.goto(SEEDED_LINK);
  await expect(page.getByTestId("conversation-awaiting-owner")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("conversation-awaiting-reply")).toHaveCount(0);
  await expect(page.getByTestId("conversation-input")).toHaveCount(0);
});
