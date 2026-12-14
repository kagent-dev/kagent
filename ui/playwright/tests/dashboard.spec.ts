import { test, expect } from "../fixtures/test";
import { expectSettled, loadPage, routes } from "../helpers/app";
import { operationCalls, rpc } from "../helpers/mockCalls";
import { clickRefresh } from "../helpers/resource";

/**
 * The dashboard's recent list, which is conversations and now reads like it.
 *
 * The card was headed "Recently created agents" and listed `AgentInstance` rows, which
 * are conversations rather than agents — so the heading was wrong about what it held.
 * The rows were worse: each linked to a conversation under a bare eight-character id,
 * on the reasoning that "an agent has no name". A conversation does have one, and this
 * is the third surface to show it after the rail and the agent's own table.
 */
test("dashboard: recent conversations read as names, not as ids", async ({ page }) => {
  await loadPage(page, routes.dashboard);
  await expectSettled(page);

  const card = page.getByTestId("dashboard-recent-card");
  await expect(card).toBeVisible({ timeout: 30_000 });

  await test.step("1. the card says what it lists", async () => {
    await expect(card).toContainText("Recent agent conversations");

    // And Refresh confirms here too — wired up on the page being worked on and
    // forgotten on the four beside it is exactly how this goes wrong. Counted rather
    // than read off the toast, which lives two seconds.
    const before = await operationCalls(page, rpc.listAgentInstances);
    await clickRefresh(page);
    await expect
      .poll(() => operationCalls(page, rpc.listAgentInstances), { timeout: 10_000 })
      .toBeGreaterThan(before);
  });

  await test.step("2. and no row is a bare id", async () => {
    /*
     * The property, rather than a fixture's particular name.
     *
     * `conversationTitle` answers with the name somebody gave it, the title derived
     * from its first message, or "Untitled" beside the short id — never the short id
     * alone. So a link whose whole text is eight hex characters is the old behaviour,
     * whichever conversation happens to be recent enough to appear here.
     */
    const rows = page.getByTestId("recent-agent");
    await expect(rows.first()).toBeVisible();
    const labels = await rows.locator("a").evaluateAll((links) =>
      links.map((link) => link.textContent?.trim() ?? ""),
    );

    expect(labels.length).toBeGreaterThan(0);
    for (const label of labels) {
      expect(label, "a conversation should be listed by name, not by its id").not.toMatch(
        /^[0-9a-f]{8}$/,
      );
    }
  });

  await test.step("3. and a conversation somebody named shows that name", async () => {
    // The other half: "not an id" would also be satisfied by every row reading
    // "Untitled", which is true and useless. At least one of the fixtures' recent
    // conversations carries a name its reader chose.
    const labels = await page
      .getByTestId("recent-agent")
      .locator("a")
      .evaluateAll((links) => links.map((link) => link.textContent?.trim() ?? ""));

    expect(
      labels.some((label) => label !== "" && !label.startsWith("Untitled")),
      `at least one recent conversation should read as a chosen name; got ${JSON.stringify(labels)}`,
    ).toBe(true);
  });
});

/**
 * An install with nothing in it: the dashboard swaps its figures for the Quickstart and
 * the pages to start from. A failed load keeps the figures and the error instead.
 */
test("dashboard: an empty install leads to the Quickstart, and a failed one does not", async ({ page }) => {
  await loadPage(page, routes.dashboard, { scenario: "empty", title: "Dashboard" });
  const gettingStarted = page.getByTestId("dashboard-getting-started");

  await test.step("1. the figures give way to the welcome banner, its links and the six page cards", async () => {
    await expect(gettingStarted).toBeVisible();
    await expect(page.getByTestId("dashboard-summary-grid")).toHaveCount(0);
    await expect(page.getByTestId("dashboard-header-quickstart")).toBeHidden();
    await expect(gettingStarted.getByRole("heading", { name: "Welcome to kagent!" })).toBeVisible();
    await expect(page.getByTestId("dashboard-quickstart")).toHaveText("Get started");
    // The same docs page the sidebar links to.
    const docs = await page.getByTestId("sidebar-docs").getAttribute("href");
    const outside = {
      "dashboard-substrate-link": "https://ate.dev/",
      "dashboard-docs": docs!,
      "dashboard-github": "https://github.com/kagent-dev/kagent",
      "dashboard-community": "https://kagent.dev/community",
      "dashboard-cncf-link": "https://www.cncf.io/projects/kagent/",
    };
    for (const [testId, href] of Object.entries(outside)) {
      await expect(page.getByTestId(testId)).toHaveAttribute("href", href);
      await expect(page.getByTestId(testId)).toHaveAttribute("target", "_blank");
    }
    const cards = gettingStarted.locator("[data-testid^='dashboard-card-']");
    await expect(cards).toHaveCount(6);
    await expect(page.getByTestId("dashboard-card-substrate")).toHaveCount(0);
    await expect(page.getByTestId("dashboard-card-agents")).toContainText("One template, plus one harness");
    // Three to a row, so the six cards fill two rows.
    const tops = await cards.evaluateAll((els) => els.map((el) => Math.round(el.getBoundingClientRect().top)));
    expect(new Set(tops).size).toBe(2);
  });

  await test.step("1b. on a wide screen the banner stays full width and the cards keep one capped size, centred", async () => {
    const original = page.viewportSize()!;
    await page.setViewportSize({ width: 2400, height: 1200 });
    const box = (await gettingStarted.boundingBox())!;
    const cards = await gettingStarted
      .locator("[data-testid^='dashboard-card-']")
      .evaluateAll((els) => els.map((el) => el.getBoundingClientRect()).map(({ left, right, width }) => ({ left, right, width })));
    expect(new Set(cards.map((card) => Math.round(card.width))).size).toBe(1);
    expect(cards[0].width).toBeLessThanOrEqual(360);
    expect(box.width).toBeGreaterThan(1600);
    const left = Math.min(...cards.map((card) => card.left)) - box.x;
    const right = box.x + box.width - Math.max(...cards.map((card) => card.right));
    expect(Math.abs(left - right)).toBeLessThanOrEqual(2);
    await page.setViewportSize(original);
  });

  await test.step("2. Get started opens the Quickstart", async () => {
    await page.getByTestId("dashboard-quickstart").click();
    await expect(page).toHaveURL(/\/agents\/quickstart$/);
    await expect(page.getByTestId("quickstart")).toBeVisible();
    await expect(page.getByTestId("quickstart-step-harness")).toBeVisible();
  });

  await test.step("3. going back returns to the same view", async () => {
    await page.goBack();
    await expect(gettingStarted).toBeVisible();
  });

  await test.step("4. a card opens its page", async () => {
    await page.getByTestId("dashboard-card-models").click();
    await expect(page).toHaveURL(/\/models$/);
    await expect(page.getByTestId("page-title")).toHaveText("Models");
  });

  await test.step("5. a failed load shows the error, not the getting-started view", async () => {
    await loadPage(page, routes.dashboard, { scenario: "error", title: "Dashboard" });
    await expect(page.getByTestId("dashboard-error")).toBeVisible();
    await expect(page.getByTestId("dashboard-summary-grid")).toBeVisible();
    await expect(gettingStarted).toHaveCount(0);
  });
});

test("dashboard: the card hides the GitHub and Community links and follows the docs setting", async ({ page }) => {
  await page.addInitScript(() => {
    const links = { SHOW_COMMUNITY_LINKS: "false", DOCS_URL: "https://docs.example.com/kagent" };
    let settings: Record<string, string | undefined> = { ...links };
    Object.defineProperty(window, "environmentVariables", {
      configurable: true,
      get: () => settings,
      set: (value: Record<string, string | undefined>) => {
        settings = { ...value, ...links };
      },
    });
  });
  await loadPage(page, routes.dashboard, { scenario: "empty", title: "Dashboard" });

  await expect(page.getByTestId("dashboard-getting-started")).toBeVisible();
  await expect(page.getByTestId("dashboard-docs")).toHaveAttribute("href", "https://docs.example.com/kagent");
  await expect(page.getByTestId("dashboard-github")).toHaveCount(0);
  await expect(page.getByTestId("dashboard-community")).toHaveCount(0);
});

// The tile counts Agent resources, so it matches the Agents page, not the conversation count.
test("dashboard: the Agents tile matches the Agents page", async ({ page }) => {
  await loadPage(page, routes.agents, { title: "Agents" });
  const summaryText = page.getByTestId("agents-summary");
  await expect(summaryText).toHaveText(/of [1-9]\d* agents/);
  const summary = await summaryText.textContent();
  const total = summary?.match(/of (\d+) agents/)?.[1];
  expect(total, `unexpected summary ${JSON.stringify(summary)}`).toBeDefined();

  await loadPage(page, routes.dashboard);
  await expectSettled(page);
  await expect(page.getByTestId("stat-agents-value")).toHaveText(total!);
  // On a wide screen the tiles stretch to fill the row, one size each.
  await page.setViewportSize({ width: 2400, height: 1200 });
  const grid = page.getByTestId("dashboard-summary-grid");
  const gridBox = (await grid.boundingBox())!;
  const tiles = await grid
    .locator(":scope > [data-testid^='stat-']")
    .evaluateAll((els) => els.map((el) => el.getBoundingClientRect()).map(({ left, right, width }) => ({ left, right, width })));
  expect(tiles.length).toBeGreaterThan(0);
  expect(new Set(tiles.map((tile) => Math.round(tile.width))).size).toBe(1);
  expect(tiles[0].width).toBeGreaterThan(360);
  expect(Math.abs(Math.max(...tiles.map((tile) => tile.right)) - (gridBox.x + gridBox.width))).toBeLessThanOrEqual(2);
  // The tile is also the way to the Agents page.
  await page.getByTestId("stat-agents").click();
  await expect(page).toHaveURL(/\/agents$/);
  await page.goBack();
  // A populated dashboard keeps a way to the Quickstart in its header.
  await page.getByTestId("dashboard-header-quickstart").click();
  await expect(page).toHaveURL(/\/agents\/quickstart$/);
});
