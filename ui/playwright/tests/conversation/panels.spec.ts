import { test, expect } from "../../fixtures/test";
import { agentConversation, agentDetail, agentNewConversation, agents, instances, withScenario } from "../../helpers/app";

/**
 * What sits beside the conversation: the record, and the agent.
 *
 * Its own file because neither is the rail and neither is the transcript. Both were in
 * `agent-rail.spec.ts` under a `conversation:` prefix while everything around them was prefixed
 * `conversation agent rail:` — which is what a subject in the wrong file looks like from the
 * outside.
 *
 * What they have in common is the reason they exist at all: each answers a question
 * about the conversation that the conversation itself cannot, and each used to cost a
 * navigation to reach. Reference that costs a navigation is reference nobody consults.
 */

const AGENT_CONVERSATION = agentConversation(instances.ready);

test("conversation: a conversation's record is read without leaving the conversation", async ({
  page,
}) => {
  /*
   * This was an entry in the rail, and reading four facts about a conversation meant
   * leaving it and then finding the way back. Reference that costs a navigation is
   * reference nobody consults, so it is a modal over the conversation now — in the
   * gutter under Share, which is where the conversation's other controls live.
   */
  await page.goto(AGENT_CONVERSATION);
  await page.getByTestId("conversation-details").click();

  const fields = page.getByTestId("conversation-details-fields");
  await expect(fields).toBeVisible({ timeout: 30_000 });
  // The record, not a summary: the id is what a reader copies into a CLI.
  await expect(fields).toContainText(instances.ready);

  // Still on the conversation behind it — the point of not making this a page. The
  // query only says the dialog is open, so a reload or Back agrees with the screen.
  await expect(page).toHaveURL(new RegExp(`/agents/${instances.ready}/conversation\\?details=$`));
  await expect(page.getByTestId("conversation-input")).toBeVisible();

  // There is no Edit anywhere on it: an instance has no spec to change. What the agent
  // *is* lives on its AgentTemplate and how it *runs* on its Harness, so a control here
  // would offer something that does not exist.
  await expect(page.getByTestId("agent-details-edit")).toHaveCount(0);
});

test("conversation: the record says what state it is in, what went wrong, and what it was cut from", async ({
  page,
}) => {
  /*
   * Everything the old `/agents/:id` page showed, now in the dialog — and that address
   * still lands somewhere: on the conversation, with the dialog open.
   */
  await page.goto(agentDetail(instances.failed));
  await expect(page).toHaveURL(new RegExp(`/agents/${instances.failed}/conversation\\?details=$`));
  const modal = page.getByTestId("conversation-details-modal");
  await expect(modal.getByTestId("conversation-details-fields")).toBeVisible({ timeout: 30_000 });

  await test.step("1. its state, and what that state means", async () => {
    await expect(modal.getByTestId("instance-state")).toBeVisible();
    await expect(modal.getByTestId("instance-state-meaning")).not.toBeEmpty();
  });

  await test.step("2. the failure, as a banner rather than a row", async () => {
    await expect(modal.getByTestId("instance-failure")).toContainText("The controller reported a failure");
  });

  await test.step("3. the template and harness it was cut from, as links", async () => {
    await expect(modal.getByTestId("instance-template-link")).toBeVisible();
    await expect(modal.getByTestId("instance-harness-link")).toBeVisible();
  });

  await test.step("4. the way back from a linked resource reopens the record", async () => {
    await modal.getByTestId("instance-harness-link").click();
    const back = page.getByTestId("harness-back");
    await expect(back).toHaveText("Conversation details", { timeout: 30_000 });
    await back.click();
    await expect(modal.getByTestId("conversation-details-fields")).toBeVisible({ timeout: 30_000 });
  });

  await test.step("5. closed, it stays closed through a reload", async () => {
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(new RegExp(`/agents/${instances.failed}/conversation$`));
    await page.reload();
    await expect(page.getByTestId("conversation-details")).toBeVisible({ timeout: 30_000 });
    await expect(modal).toBeHidden();
  });
});

test("conversation: the agent panel says what the conversation cannot", async ({ page }) => {
  /*
   * A conversation is an `AgentInstance`, and an instance holds no configuration —
   * what model is answering, what it was told to do and what tools it can reach all
   * live on the `AgentTemplate` it was cut from. So this panel reads the template,
   * which is also a thing the reader can open and change.
   */
  /*
   * Wider than the project's 1280, because the panel folds itself away below 1440 —
   * see `CONTEXT_COLLAPSES_BELOW`. At the default width this asserts the responsive
   * behaviour rather than the panel's content, which is what it is about.
   */
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(AGENT_CONVERSATION);
  const panel = page.getByTestId("conversation-agent-context");
  await expect(panel).toBeVisible({ timeout: 30_000 });

  await test.step("0. the agent comes first, and links to its page", async () => {
    const agent = page.getByTestId("conversation-agent-context-agent");
    await expect(agent).toHaveText("kagent/k8s-agent-7f3a91c");
    await expect(agent).toHaveAttribute("href", "/agents/kagent/k8s-agent-7f3a91c");
    await expect(panel.getByRole("link").first()).toHaveText("kagent/k8s-agent-7f3a91c");
  });

  await test.step("1. it names the template, and the template is a link", async () => {
    // Not a dead label: every conversation with this agent reads the same template, and
    // the page behind this link is where that is said before anybody edits it.
    await expect(page.getByTestId("conversation-agent-context-template")).toBeVisible();
  });

  await test.step("2. the model and the tools, read from that template", async () => {
    await expect(panel).toContainText("Model");
    await expect(panel).toContainText("Tools");
  });

  await test.step("2b. the conversation's name and ID, and its details and sharing one click away", async () => {
    await expect(panel.getByText("Conversation", { exact: true })).toBeVisible();
    await expect(page.getByTestId("conversation-agent-context-session-name")).toHaveText("Tuesday cluster review");
    await expect(page.getByTestId("conversation-agent-context-session")).toContainText(instances.ready);
    await expect(page.getByTestId("conversation-agent-context-revision")).toContainText("rev-7f3a91c");
    await expect(panel).not.toContainText(/\bchat\b/i);
    // Share and Details sit side by side, inside the panel.
    const share = panel.getByRole("button", { name: "Share conversation" });
    const details = panel.getByRole("button", { name: "Conversation details" });
    await expect(share).toHaveText("Share");
    await expect(details).toHaveText("Details");
    const [shareBox, detailsBox, panelBox] = await Promise.all([share.boundingBox(), details.boundingBox(), panel.boundingBox()]);
    expect(shareBox!.y).toBe(detailsBox!.y);
    expect(shareBox!.x).toBeLessThan(detailsBox!.x);
    expect(detailsBox!.x + detailsBox!.width).toBeLessThanOrEqual(panelBox!.x + panelBox!.width);
    await page.getByTestId("conversation-agent-context-details").click();
    await expect(page.getByTestId("conversation-details-fields")).toContainText(instances.ready);
    await page.keyboard.press("Escape");
    await expect(page.getByTestId("conversation-details-fields")).toBeHidden();
    await page.getByTestId("conversation-agent-context-share").click();
    await expect(page.getByTestId("share-dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByTestId("share-dialog")).toBeHidden();
  });

  await test.step("3. and it can be put away, and stays away", async () => {
    await page.getByTestId("conversation-context-collapse").click();
    await expect(panel).toBeHidden();
    await expect(page.getByTestId("conversation-context-expand")).toBeVisible();

    // Remembered per reader, like the rail: closing it on one conversation and finding
    // it back on the next is what makes people stop using the control.
    await page.reload();
    await expect(page.getByTestId("conversation-context-expand")).toBeVisible({ timeout: 30_000 });
    await page.getByTestId("conversation-context-expand").click();
    await expect(page.getByTestId("conversation-agent-context")).toBeVisible();
  });
});

/** An unnamed conversation takes its title from its first message, as the rail does, with the id shown once. */
test("conversation: the agent panel stays open while a new conversation starts", async ({ page }) => {
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(agentNewConversation(agents.k8s));
  await expect(page.getByTestId("conversation-agent-context-agent")).toBeVisible({ timeout: 30_000 });

  await test.step("1. sending keeps the panel up, and the conversation card loads in place", async () => {
    // Checked on every DOM change, so even one commit without the panel or its toggle is caught.
    await page.evaluate(() => {
      const seen = { gap: false, skeleton: false };
      Object.assign(window, { panelSeen: seen });
      new MutationObserver(() => {
        const toggle = document.querySelector('[data-testid="conversation-context-collapse"]');
        const agent = document.querySelector('[data-testid="conversation-agent-context-agent"]');
        if (!agent || !toggle || getComputedStyle(toggle).visibility === "hidden") seen.gap = true;
        if (document.querySelector('[data-testid="conversation-agent-context-session-loading"]')) seen.skeleton = true;
      }).observe(document.body, { childList: true, subtree: true, attributes: true });
    });
    // Enter waits, like Send, until the agent has loaded.
    await expect(page.getByTestId("conversation-composer")).not.toHaveAttribute("aria-busy");
    await page.getByTestId("conversation-input").fill("Which pods are failing?");
    await page.getByTestId("conversation-input").press("Enter");
    await expect(page).toHaveURL(/\/conversation$/);
    await expect(page.getByTestId("conversation-agent-context-session-name")).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId("conversation-agent-context-session-loading")).toHaveCount(0);
    expect(await page.evaluate(() => (window as unknown as { panelSeen: object }).panelSeen)).toEqual({ gap: false, skeleton: true });
  });
});

test("conversation: the panel titles an unnamed conversation by its first message", async ({ page }) => {
  const autoTitled = "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0";
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(agentConversation(autoTitled));
  const name = page.getByTestId("conversation-agent-context-session-name");
  await expect(name).toContainText("Summarise last night's deploy", { timeout: 30_000 });
  await expect(page.getByTestId(`rail-conversation-${autoTitled}`)).toContainText(
    (await name.textContent()) ?? "",
  );
  await expect(name).not.toContainText(autoTitled.slice(0, 8));
  await expect(page.getByTestId("conversation-agent-context-session")).toContainText(autoTitled);

  await page.getByTestId("conversation-agent-context-details").click();
  const fields = page.getByTestId("conversation-details-fields");
  await expect(fields).toContainText("Summarise last night's deploy");
  await expect(fields).not.toContainText("Untitled");
});

/**
 * The column the panel sits in, when the conversation could not be read.
 *
 * It holds its width from the first frame so the transcript does not shift sideways when
 * the record lands — but the panel draws from that record, and the toggle beside it is
 * hidden while there is nothing to toggle. Held open on a failed read, that is 288px of
 * empty column with no way to reclaim it, which is worse than the shift it prevents.
 */
test("conversation: a conversation that cannot be read gives the column back", async ({
  page,
}) => {
  await page.goto(withScenario(AGENT_CONVERSATION, "error"));

  await expect(page.getByTestId("conversation-instance-error")).toBeVisible({
    timeout: 30_000,
  });

  // Zero-width rather than merely empty: the aside is what the reader would be left
  // staring at, and a box that still occupies the row is the fault being checked.
  await expect(page.getByTestId("conversation-agent-context")).toHaveCount(0);
  await expect(page.getByTestId("conversation-context-collapse")).toBeHidden();
  await expect(page.getByTestId("conversation-context-expand")).toBeHidden();
});

/**
 * The context panel's template link, and the way back from the template page.
 *
 * The template page is shared by every conversation with an agent, so reaching it from a
 * conversation must not strand the reader on a page whose only exit is the template list.
 */
test("conversation: the template opened from a conversation leads back to it", async ({ page }) => {
  // Wide enough for the context panel, as above.
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(AGENT_CONVERSATION);
  const link = page.getByTestId("conversation-agent-context-template");
  await expect(link).toBeVisible({ timeout: 30_000 });
  const conversationUrl = page.url();
  let historyLength = 0;

  await test.step("1. the link says where it goes", async () => {
    await link.hover();
    await expect(page.getByRole("tooltip")).toContainText("AgentTemplate");
  });

  await test.step("2. the template page offers the way back, across its tabs", async () => {
    await link.click();
    const back = page.getByTestId("form-back-link");
    await expect(back).toBeVisible({ timeout: 30_000 });
    historyLength = await page.evaluate(() => window.history.length);
    await expect(back).toHaveText("Conversation", { timeout: 30_000 });

    await page.getByRole("tab", { name: /Agents/ }).click();
    await expect(back).toHaveText("Conversation");
  });

  await test.step("3. and it returns to the same conversation", async () => {
    await page.getByTestId("form-back-link").click();
    await expect(page).toHaveURL(conversationUrl);
    await expect(page.getByTestId("conversation-agent-context")).toBeVisible({ timeout: 30_000 });
  });

  await test.step("4. without leaving a second copy of it in history", async () => {
    // Going back pops the template entry rather than pushing the conversation again. Read from
    // the history length, since `goBack()` depends on what precedes the first page,
    // and Firefox replaces the initial blank entry where Chromium keeps it.
    expect(await page.evaluate(() => window.history.length)).toBe(historyLength);
  });
});

/**
 * The harness and the MCP server named in the panel each have a details page, and each
 * leads back to the conversation the same way the template page does.
 */
test("conversation: the harness, an MCP server and the model open from a conversation and lead back to it", async ({ page }) => {
  await page.setViewportSize({ width: 1600, height: 900 });
  await page.goto(AGENT_CONVERSATION);
  const harness = page.getByTestId("conversation-agent-context-harness");
  await expect(harness).toBeVisible({ timeout: 30_000 });
  const conversationUrl = page.url();

  await test.step("1. the harness link opens the harness details", async () => {
    await expect(harness).toHaveText("kagent/k8s-agent");
    await harness.click();
    await expect(page).toHaveURL(/\/harnesses\/kagent\/k8s-agent$/);
    await expect(page.getByTestId("harness-runtime")).toHaveText("kagent", { timeout: 30_000 });
    await expect(page.getByTestId("harness-user-k8s-agent-7f3a91c")).toBeVisible();
    await expect(page.getByTestId("harness-user-template-k8s-agent-7f3a91c")).toHaveText("k8s-agent-7f3a91c");
  });

  await test.step("2. and its back button returns to the conversation", async () => {
    const back = page.getByTestId("harness-back");
    await expect(back).toHaveText("Conversation");
    await back.click();
    await expect(page).toHaveURL(conversationUrl);
    await expect(page.getByTestId("conversation-agent-context")).toBeVisible({ timeout: 30_000 });
  });

  await test.step("3. tools list their descriptions inline, and the server name opens the server", async () => {
    // Each tool shows what it does under its name.
    const group = page.getByTestId("conversation-agent-context-server-group").filter({ hasText: "kagent/kagent-tool-server" });
    const count = group.getByTestId("conversation-agent-context-server-count");
    const toggle = group.getByTestId("conversation-agent-context-server-toggle");
    await expect(count).toHaveText(/^\d+ of 5 tools$/);
    const tool = group.getByTestId("conversation-agent-context-tool").filter({ hasText: "k8s_get_events" });
    // Collapsed until asked for, and really hidden, not just flagged.
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(tool).toBeHidden();
    await toggle.click({ position: { x: 4, y: 4 } });
    await expect(tool).toBeVisible();
    await expect(tool).toContainText("Read recent events for a resource.");
    // The header toggles anywhere outside the name; the server name is the one link, and tools are not links.
    await toggle.click({ position: { x: 4, y: 4 } });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await toggle.press("Enter");
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(group.getByRole("link")).toHaveCount(1);
    await group.getByTestId("conversation-agent-context-server").click();
    await expect(page).toHaveURL(/\/mcp-servers\/kagent\/kagent-tool-server\?kind=RemoteMCPServer\.api\.kagent\.dev$/);
    const tools = page.getByTestId("mcp-server-tools");
    await expect(tools.getByTestId("tool-list-item")).toHaveCount(5, { timeout: 30_000 });
    await page.getByRole("tab", { name: "Referenced by" }).click();
    await expect(page.getByTestId("mcp-server-user-k8s-agent-7f3a91c")).toBeVisible();
    const k8sAgentRow = page.getByRole("row").filter({ has: page.getByTestId("mcp-server-user-k8s-agent-7f3a91c") });
    await expect(k8sAgentRow.getByTestId("mcp-server-user-tool").filter({ hasText: "k8s_get_pods" })).toContainText("List pods in a namespace.");
  });

  await test.step("4. and its back button returns to the conversation", async () => {
    const back = page.getByTestId("mcp-server-back");
    await expect(back).toHaveText("Conversation");
    await back.click();
    await expect(page).toHaveURL(conversationUrl);
    await expect(page.getByTestId("conversation-agent-context")).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId("conversation-agent-context-server").filter({ hasText: "kagent/kagent-tool-server" })).toBeVisible();
  });

  await test.step("5. the model it opens leads back to the conversation", async () => {
    await page.getByTestId("conversation-agent-context-model").click();
    await expect(page).toHaveURL(/\/models\/[^/]+\/[^/]+$/);
    const back = page.getByTestId("form-back-link");
    await expect(back).toHaveText("Conversation", { timeout: 30_000 });
    await back.click();
    await expect(page).toHaveURL(conversationUrl);
    await expect(page.getByTestId("conversation-agent-context")).toBeVisible({ timeout: 30_000 });
  });
});
