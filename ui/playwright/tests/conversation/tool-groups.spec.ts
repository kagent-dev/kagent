import { test, expect } from "../../fixtures/test";
import { agentConversation } from "../../helpers/app";

// The seeded conversation with a two-tool group and a decided two-tool approval.
const WITH_TOOL_GROUP = agentConversation("2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0");

test("conversation: a tool group opens and closes without waiting on its animation", async ({ page }) => {
  await page.goto(WITH_TOOL_GROUP);
  // The first group has one failed tool; it stays shown while collapsed, and its icon names the status.
  const mixed = page.getByTestId("conversation-tool-group").first();
  await expect(mixed.getByRole("img", { name: "Failed" })).toBeVisible();
  const group = page.getByTestId("conversation-tool-group").last();
  const toggle = group.getByTestId("conversation-tool-group-toggle");
  const rows = group.getByTestId("conversation-tool-toggle");
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  // Scrolled up off the bottom, so the transcript stops following it and the group grows downward, under a still header.
  await expect(page.getByText("I left the cart running")).toBeVisible();
  const top = await toggle.evaluate((el) => {
    let box = el.parentElement;
    while (box && box.scrollHeight <= box.clientHeight) box = box.parentElement;
    if (box) box.scrollTop = 0;
    return el.getBoundingClientRect().top;
  });
  await expect.poll(() => toggle.evaluate((el) => el.getBoundingClientRect().top)).toBe(top);

  await test.step("1. a second click on the toggle's first frame closes it again", async () => {
    await toggle.click();
    const box = (await toggle.boundingBox())!;
    await page.mouse.click(box.x + box.width / 4, box.y + box.height / 2);
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
  });

  await test.step("2. Expand all opens the group and every tool's details", async () => {
    await group.getByRole("button", { name: "Expand all" }).click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(rows).toHaveCount(2);
    for (const row of await rows.all()) await expect(row).toHaveAttribute("aria-expanded", "true");
    await expect(group.getByTestId("conversation-tool-args").first()).toBeVisible();
  });

  await test.step("3. Collapse all, once the group settles, closes every row and leaves the group open", async () => {
    const button = group.getByRole("button", { name: "Collapse all" });
    // Opening scrolls the group's top into view; click once it has settled.
    let last = NaN;
    await expect.poll(async () => {
      const y = (await button.boundingBox())!.y;
      const still = y === last;
      last = y;
      return still;
    }).toBe(true);
    const box = (await button.boundingBox())!;
    await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    for (const row of await rows.all()) await expect(row).toHaveAttribute("aria-expanded", "false");
    await expect(group.getByTestId("conversation-tool-args").first()).toBeHidden();
  });
});

test("conversation: a decided approval shows each outcome in place of its choices", async ({ page }) => {
  await page.goto(WITH_TOOL_GROUP);
  const record = page.getByTestId("conversation-tool-approval-record");
  await expect(record.getByTestId("conversation-approval-outcome")).toHaveText(["Allowed", "Denied"]);
  await record.getByTestId("conversation-approval-outcome").first().hover();
  await expect(page.getByRole("tooltip")).toHaveText("A user allowed the request to run this tool.");
  await page.mouse.move(0, 0);
  await expect(page.getByRole("tooltip")).toBeHidden();
  await expect(record.getByRole("button", { name: "Allow", exact: true })).toHaveCount(0);
  await expect(record.getByRole("img", { name: "Allowed" })).toBeVisible();
  await expect(record.getByRole("img", { name: "Denied" })).toBeVisible();

  await record.getByRole("button", { name: "Expand all" }).click();
  await expect(record.getByTestId("conversation-approval-args")).toHaveCount(2);
  for (const args of await record.getByTestId("conversation-approval-args").all()) await expect(args).toBeVisible();
  await expect(record.getByTestId("conversation-approval-summary")).toHaveText("You allowed 1 and denied 1");
});
