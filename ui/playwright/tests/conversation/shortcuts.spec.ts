import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import { agentConversation, instances, loadPage, routes } from "../../helpers/app";
import { beginTurn, expectTurnFinished } from "../../helpers/conversation";
import { LIFECYCLE_TIMEOUT } from "../../helpers/resource";

test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

/** The shortcuts dialog: opened by key and button, and a Send shortcut changed, cleared and reset. */

const fromReader = (page: Page, text: string) =>
  page.locator('[data-testid="conversation-message"][data-role="user"]').filter({ hasText: text });

/** Types `text` and presses `keys`, then checks whether that sent it. */
async function pressToSend(page: Page, text: string, keys: string, sends: boolean) {
  const input = page.getByTestId("conversation-input");
  const turn = sends ? await beginTurn(page) : undefined;
  // Keys wait, like Send, until the agent has loaded.
  await expect(page.getByTestId("conversation-composer")).not.toHaveAttribute("aria-busy");
  await input.fill(text);
  await input.press(keys);
  if (turn) {
    await expect(fromReader(page, text)).toHaveCount(1);
    await expectTurnFinished(page, turn);
  } else {
    // Sending clears the box at once, so a box still holding the text did not send.
    await expect(input).toHaveValue(new RegExp(`^${text}`));
    await input.fill("");
  }
}

test("conversation: the shortcuts dialog opens, and Send can be changed, cleared and reset", async ({ page }) => {
  const input = page.getByTestId("conversation-input");
  const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  const button = page.getByTestId("sidebar-shortcuts");
  const sendRow = page.getByTestId("shortcut-row-send");
  const latestRow = page.getByTestId("shortcut-row-latest");
  const mac = await test.step("0. open a conversation", async () => {
    await loadPage(page, agentConversation(instances.ready));
    await expect(input).toBeEnabled({ timeout: 30_000 });
    return page.evaluate(() => /Mac|iPhone|iPad/.test(navigator.platform));
  });
  const [oldSend, newSend] = mac ? ["⌘↵", "⌘⇧↵"] : ["Ctrl+Enter", "Ctrl+Shift+Enter"];

  await test.step("1. ? opens the dialog, which lists every shortcut, and Escape closes it", async () => {
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("?");
    await expect(dialog).toBeVisible();
    await expect(dialog.locator("h3")).toHaveText(["Message box", "Dictation", "Conversation"]);
    await expect(dialog.locator("li")).toHaveCount(11);
    await expect(dialog.getByTestId("shortcut-fixed")).toHaveCount(5);
    await expect(sendRow.locator("kbd")).toHaveText(mac ? ["⌘", "↵"] : ["Ctrl", "Enter"]);
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
  });

  await test.step("2. the sidebar entry opens it too, and focus returns to it on close", async () => {
    await button.click();
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(button).toBeFocused();
  });

  await test.step("3. / goes to the message box", async () => {
    await page.keyboard.press("/");
    await expect(input).toBeFocused();
    await expect(input).toHaveValue("");
  });

  await test.step("4. a combo already in use is refused, and Escape stops listening", async () => {
    await button.click();
    await latestRow.getByTestId("shortcut-change").click();
    await expect(latestRow.getByTestId("shortcut-keys")).toHaveText("Press keys…");
    await page.keyboard.press("ControlOrMeta+Enter");
    await expect(latestRow.getByTestId("shortcut-notice")).toHaveText(`${oldSend} is used by Send message (alternate).`);
    await page.keyboard.press("Escape");
    await expect(dialog).toBeVisible();
    await expect(latestRow.getByTestId("shortcut-keys")).toHaveText(mac ? "Fn→" : "End");
  });

  await test.step("5. Send changes to a new combo, which sends while the old one does not", async () => {
    await sendRow.getByTestId("shortcut-change").click();
    await page.keyboard.press("ControlOrMeta+Shift+Enter");
    await expect(sendRow.getByTestId("shortcut-notice")).toHaveText(`Set to ${newSend}`);
    await expect(sendRow).toHaveAttribute("data-custom", "true");
    await page.keyboard.press("Escape");
    await pressToSend(page, "old keys", "ControlOrMeta+Enter", false);
    await pressToSend(page, "new keys", "ControlOrMeta+Shift+Enter", true);
  });

  await test.step("6. the change survives a reload", async () => {
    await page.reload();
    await expect(input).toBeEnabled({ timeout: 30_000 });
    await button.click();
    await expect(sendRow.getByTestId("shortcut-custom-tag")).toHaveText("Custom");
    await expect(sendRow.getByTestId("shortcut-notice")).toHaveText(`Default: ${oldSend}`);
    await page.keyboard.press("Escape");
    await pressToSend(page, "after reload", "ControlOrMeta+Shift+Enter", true);
  });

  await test.step("7. a cleared Send stays cleared across a reload", async () => {
    await button.click();
    await sendRow.getByRole("button", { name: "Clear send message (alternate) shortcut" }).click();
    await expect(sendRow.getByTestId("shortcut-keys")).toHaveText("Not set");
    await page.keyboard.press("Escape");
    await page.reload();
    await expect(input).toBeEnabled({ timeout: 30_000 });
    await pressToSend(page, "cleared", "ControlOrMeta+Enter", false);
    await pressToSend(page, "cleared", "ControlOrMeta+Shift+Enter", false);
    await button.click();
    await expect(sendRow.getByTestId("shortcut-keys")).toHaveText("Not set");
  });

  await test.step("8. Reset brings the default back", async () => {
    await sendRow.getByRole("button", { name: "Reset send message (alternate) shortcut" }).click();
    await expect(sendRow).toHaveAttribute("data-custom", "false");
    await expect(sendRow.locator("kbd")).toHaveText(mac ? ["⌘", "↵"] : ["Ctrl", "Enter"]);
    await expect(page.getByTestId("shortcuts-reset-all")).toBeDisabled();
    await page.keyboard.press("Escape");
    await pressToSend(page, "after reset", "ControlOrMeta+Enter", true);
  });

  await test.step("9. off the chat pages, the sidebar has no entry and ? does nothing", async () => {
    await loadPage(page, routes.agents);
    await expect(page.getByTestId("sidebar-docs")).toBeVisible();
    await expect(button).toHaveCount(0);
    await page.keyboard.press("?");
    await expect(dialog).toHaveCount(0);
  });
});
