import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import {
  agentDetail,
  agentNewConversation,
  agentPage,
  agents,
  dataRows,
  expectSettled,
  instances,
  loadPage,
  pageTitle,
  rowNamed,
} from "../../helpers/app";
import { dialog, expectRequired, pressOnce, pressUntil, selectOption } from "../../helpers/resource";

/** The agent's page opened on its conversations; the default tab is the overview. */
const conversationsTab = (agent: Parameters<typeof agentPage>[0]) => `${agentPage(agent)}?tab=conversations`;

/** Opens a conversation's rename dialog from its row menu, and returns the name field. */
async function openRename(page: Page, id: string) {
  const field = page.getByTestId("conversation-rename-input");
  await pressOnce(page.getByTestId(`row-actions-${id}`));
  // Pressed until the dialog opens: the menu animates in, and a press mid-transition is dropped.
  await pressUntil(page.getByTestId(`row-edit-${id}`), () => expect(field).toBeVisible());
  return field;
}

/**
 * An agent's own page — the surface between the agents list and a conversation.
 *
 * Named for the page rather than for conversations, because a conversation shows up
 * on three surfaces and only one of them is here: this page's table, the rail on the
 * conversation page, and the transcript in the middle of it. The folder is the surface, so
 * "which spec owns this" has an answer — see `README.md`. **This file owns renaming
 * and deleting a conversation**; the rail keeps one test for doing either without
 * leaving the conversation, which is the only thing that table cannot say.
 *
 * Three things about the page are worth pinning, and each is a claim a screenshot
 * cannot check:
 *
 * - **The list is this agent's conversations, narrowed by the server.** Two agents
 *   cut from one template must not show each other's, and `ListAgentInstances` takes
 *   both halves of the pair for exactly that reason. A client-side filter on the
 *   template alone would pass every visual inspection and merge the two.
 * - **A conversation has a name, and an unnamed one is not a bare UUID.** That was
 *   the thing that made the old list unreadable — rows of hex under a heading — so
 *   what it degrades to is asserted rather than assumed.
 * - **Somebody else's conversation is listed and cannot be opened.** `all_creators`
 *   is always asked for now, and `GetAgentInstance` is scoped to its creator, so
 *   such a row is genuinely a dead end. Offering a link into a conversation that answers
 *   `NotFound` would be worse than not listing it at all.
 */

const sharedBrainConversation = "1d4f7a92-0c38-4e61-b25a-7f930e6c8b14";
const mirrorConversation = "6e1a9d34-52b7-4c80-9f13-a4d7c0e8b625";

test("agents: one agent lists its own conversations, and only its own", async ({
  page,
}) => {
  await test.step("1. the agent's page opens", async () => {
    // Opened directly: `agent-conversation-entry.spec.ts` and the template-link test below own
    // the clicks from the list and the rail.
    await loadPage(page, agentPage(agents.sharedOnK8s));
    await expectSettled(page);
  });

  await test.step("2. the rail and the header name the agent, and the structure says what runs it", async () => {
    await expect(page.getByTestId("agent-rail-identity")).toContainText("shared-brain");
    await expect(page.getByTestId("agent-name")).toHaveText("shared-brain");
    await expect(page.getByTestId("structure-harness")).toContainText("kagent/k8s-agent");
    await expect(page.getByTestId("agent-actions").getByRole("link", { name: "New agent from this" })).toHaveAttribute("href", /^\/agents\/new\?from=/);
  });

  await test.step("3. it lists its own conversation and not the mirror's", async () => {
    await page.getByRole("tab", { name: /Conversations/ }).click();
    // `shared-brain` and `shared-brain-mirror` share a template and Harness, each with one
    // conversation. A template-only filter would list both here.
    await expect(dataRows(page)).toHaveCount(1);
    await expect(page.getByTestId(`conversation-link-${sharedBrainConversation}`)).toHaveCount(1);
    await expect(page.getByTestId(`conversation-link-${mirrorConversation}`)).toHaveCount(0);
  });

  await test.step("4. the mirror lists only its own conversation", async () => {
    await loadPage(page, conversationsTab(agents.sharedMirror));
    await expectSettled(page);

    await expect(dataRows(page)).toHaveCount(1);
    // By id, not text: the row's title becomes its first message once that is read.
    await expect(page.getByTestId(`conversation-link-${mirrorConversation}`)).toHaveCount(1);
    await expect(page.getByTestId(`conversation-link-${sharedBrainConversation}`)).toHaveCount(0);
  });

  await test.step("5. its twin, with identical refs, lists none of them in its rail", async () => {
    // Same template and harness as `shared-brain`, so only the agent's own name can tell them apart.
    await loadPage(page, agentNewConversation({ name: "shared-brain-twin", template: "", harness: "" }));
    await expect(page.getByTestId("agent-rail-identity")).toContainText("shared-brain-twin");
    await expect(page.getByTestId("rail-conversations-empty")).toBeVisible();
    await expect(page.getByTestId("rail-conversation-1d4f7a92-0c38-4e61-b25a-7f930e6c8b14")).toHaveCount(0);
  });
});

test("agents: a conversation is named by the reader, and never renders as a bare UUID", async ({
  page,
}) => {
  await loadPage(page, conversationsTab(agents.k8s));
  await expectSettled(page);

  await test.step("1. a named conversation reads as its name", async () => {
    await expect(page.getByTestId(`conversation-link-${instances.ready}`)).toHaveText(
      "Tuesday cluster review",
    );
  });

  await test.step("2. an unnamed one says it is untitled rather than showing its key", async () => {
    const untitled = page.getByTestId(`conversation-link-${instances.idle}`);
    // Not the UUID. A database key presented under a "Conversation" heading reads as
    // a name somebody chose, and eight rows of it are indistinguishable at a glance
    // — which is the specific failure that started this rework.
    await expect(untitled).not.toHaveText(instances.idle);
    await expect(untitled).toContainText("Untitled");
    // The short id is still there: two untitled conversations with one agent have
    // nothing else to tell them apart.
    await expect(untitled).toContainText(instances.idle.slice(0, 8));
    // The id column copies the full id, with the same button the header's revision has.
    await expect(
      page.getByTestId(`conversation-id-${instances.idle}`).getByRole("button", { name: /copy/i }),
    ).toBeVisible();
  });

  await test.step("3. renaming one changes what the list shows", async () => {
    // Save is pressed until it takes: the dialog animates in, and a click mid-transition is dropped.
    const field = await openRename(page, instances.idle);
    // The box opens *empty* for an unnamed conversation rather than pre-filled with
    // the placeholder, or clearing a title would be impossible: saving would turn an
    // honest "Untitled" into a literal one.
    await expect(field).toHaveValue("");

    await field.fill("Rollback rehearsal");
    // The list is the proof, not the toast: a success message says the app thinks it
    // worked, and a rename that failed would still show one on a broken backend.
    await pressUntil(page.getByRole("button", { name: "Save" }), () =>
      expect(rowNamed(page, "Rollback rehearsal")).toHaveCount(1),
    );
    await expect(
      page.getByTestId(`conversation-link-${instances.idle}`),
    ).toHaveText("Rollback rehearsal");
  });

  await test.step("4. a name the controller would refuse is refused before the round trip", async () => {
    const field = await openRename(page, instances.idle);
    // An empty name is valid: it puts the conversation back to untitled.
    await expectRequired(page, { marked: [], unmarked: ["Conversation name"] });
    await field.fill(" leading space");
    // Validation runs on submit, like every form; the dialog stays open on the refusal.
    await pressOnce(page.getByRole("button", { name: "Save" }));

    // Refused rather than trimmed, which is what the controller does — and the
    // reason matters: silently rewriting what somebody typed reads on screen as a
    // rename that did not take.
    await expect(field).toHaveAttribute("aria-invalid", "true");
    await expect(field).toHaveAccessibleDescription(/cannot start or end with a space/);
    await expect(field).toHaveValue(" leading space");
    // Same arriving-box case as the Save below: the rename modal animates in.
    await pressOnce(page.getByRole("button", { name: "Cancel" }));
  });

  await test.step("5. clearing a name puts it back to being untitled", async () => {
    const field = await openRename(page, instances.idle);
    await expect(field).toHaveValue("Rollback rehearsal");
    await field.fill("");
    // Once the box has stopped arriving, for the reason the delete step below gives.
    await pressOnce(page.getByRole("button", { name: "Save" }));

    await expect(
      page.getByTestId(`conversation-link-${instances.idle}`),
    ).toContainText("Untitled");
  });
});

test("agents: the conversations table titles each row as the rail does", async ({ page }) => {
  // Unnamed, with a first message, so its title is derived rather than typed.
  const autoTitled = "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0";
  await loadPage(page, conversationsTab(agents.sharedOnFastLane));
  const derived = page.getByTestId(`conversation-link-${autoTitled}`);
  await expect(derived).toContainText("Summarise last night's deploy");
  await expect(page.getByTestId(`rail-conversation-${autoTitled}`)).toContainText(
    "Summarise last night's deploy",
  );

  const links = page.locator('a[data-testid^="conversation-link-"]');
  await expect(links).not.toHaveCount(0);
  for (const link of await links.all()) {
    const id = (await link.getAttribute("data-testid"))?.replace("conversation-link-", "");
    const title = (await link.textContent()) ?? "";
    // The rail appends the age after " · "; the title before it must match.
    await expect(page.getByTestId(`rail-conversation-${id}`)).toContainText(title);
  }
});

test("agents: a title still being read shows a placeholder, not Untitled", async ({ page }) => {
  const autoTitled = "2b6e0c45-8a71-4f39-9d02-3c85f1a7e6d0";
  // Holds every history read until the test releases it.
  await page.addInitScript(() => {
    const w = window as unknown as Record<string, unknown>;
    w.__kagentMockHistoryGate = new Promise((resolve) => {
      w.__releaseHistory = resolve;
    });
  });
  await loadPage(page, conversationsTab(agents.sharedOnFastLane));
  const link = page.getByTestId(`conversation-link-${autoTitled}`);
  const railRow = page.getByTestId(`rail-conversation-${autoTitled}`);

  await test.step("1. while held, both surfaces show the placeholder", async () => {
    await expect(link.getByTestId(`conversation-title-loading-${autoTitled}`)).toBeVisible();
    await expect(railRow.getByTestId(`conversation-title-loading-${autoTitled}`)).toBeVisible();
    await expect(link).not.toContainText("Untitled");
    await expect(railRow).not.toContainText("Untitled");
    await expect(link).toHaveAccessibleName(`Open conversation Conversation ${autoTitled.slice(0, 8)}`);
  });

  await test.step("2. once released, the real title replaces it", async () => {
    await page.evaluate(() =>
      (window as unknown as { __releaseHistory: () => void }).__releaseHistory(),
    );
    await expect(link).toContainText("Summarise last night's deploy");
    await expect(railRow).toContainText("Summarise last night's deploy");
    await expect(page.getByTestId(`conversation-title-loading-${autoTitled}`)).toHaveCount(0);
  });
});

test("agents: conversations list the most recently active first, and the reader can reverse it", async ({
  page,
}) => {
  const lastActive = page.getByRole("columnheader", { name: "Last active" });
  // `ready` was last active a day after `idle`, so their order shows the direction.
  const order = () =>
    page
      .getByTestId("conversations-table")
      .locator('a[data-testid^="conversation-link-"]')
      .evaluateAll((links) => links.map((link) => link.getAttribute("data-testid")));
  const newestFirst = [`conversation-link-${instances.ready}`, `conversation-link-${instances.idle}`];
  await loadPage(page, conversationsTab(agents.k8s));
  await expectSettled(page);

  await test.step("1. with no sort in the address, newest activity is on top", async () => {
    await expect(lastActive).toHaveAttribute("aria-sort", "descending");
    await expect.poll(order).toEqual(newestFirst);
    await expect(page).not.toHaveURL(/sort=/);
  });

  await test.step("2. one click reverses it, and the address says so", async () => {
    await lastActive.click();
    await expect(lastActive).toHaveAttribute("aria-sort", "ascending");
    await expect.poll(order).toEqual([...newestFirst].reverse());
    await expect(page).toHaveURL(/sort=updatedAt/);
  });

  await test.step("3. another click returns to the default", async () => {
    await lastActive.click();
    await expect(lastActive).toHaveAttribute("aria-sort", "descending");
    await expect.poll(order).toEqual(newestFirst);
    await expect(page).not.toHaveURL(/sort=/);
  });
});

/**
 * The list always asks for `all_creators`, and shows the reader's own conversations
 * until the "Show only your conversations" toggle is turned off.
 *
 * The hard part is that an
 * instance is scoped to its creator on *read* — `GetAgentInstance` resolves through
 * `WHERE id = $1 AND user_id = $2`, and the A2A gateway reads it
 * through that same call — so a conversation somebody else started is listable and
 * genuinely not openable. This is what that has to look like.
 */
test("agents: somebody else's conversation is listed, and plainly cannot be opened", async ({
  page,
}) => {
  await loadPage(page, conversationsTab(agents.k8s));
  await expectSettled(page);

  const toggle = page.getByTestId("conversations-own-only-toggle");

  await test.step("1. by default only the reader's own are shown, with no alert", async () => {
    await expect(toggle).toHaveAttribute("aria-checked", "true");
    await expect(dataRows(page)).toHaveCount(2);
    await expect(page.getByTestId(`conversation-unopenable-${instances.someoneElses}`)).toHaveCount(0);
    await expect(page.getByTestId("conversations-others-note")).toHaveCount(0);
  });

  await test.step("2. turning the toggle off lists everyone's", async () => {
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-checked", "false");
    await expect(page).toHaveURL(/[?&]show=all/);
    // Four: two the caller started and two somebody else did.
    await expect(dataRows(page)).toHaveCount(4);
    await expect(page.getByTestId("conversations-table")).toContainText(
      "bob@example.com",
    );
  });

  await test.step("3. and the ones that are not the reader's carry no link", async () => {
    // The point of the whole step: no anchor, so nothing invites a click into a conversation
    // that will answer NotFound. A link here would be worse than not listing the row.
    await expect(
      page.getByTestId(`conversation-link-${instances.someoneElses}`),
    ).toHaveCount(0);
    await expect(
      page.getByTestId(`conversation-unopenable-${instances.someoneElses}`),
    ).toBeVisible();
    // Still named, so it reads as a conversation rather than as a row that failed to
    // render.
    await expect(
      page.getByTestId(`conversation-unopenable-${instances.someoneElses}`),
    ).toHaveText("Search relevance spike");
    // Nor does the row: no pointer, hover or press promising an open that cannot happen.
    await expect(rowNamed(page, "Search relevance spike")).not.toHaveClass(/clickable-table-row/);
  });

  await test.step("4. the page says why, once, so the missing link reads as a rule", async () => {
    const note = page.getByTestId("conversations-others-note");
    await expect(note).toBeVisible();
    await expect(note).toContainText("started by somebody else");
    // The mechanism, in the words a reader can act on: a share link is the way in.
    await expect(note).toContainText("share link");
  });

  await test.step("5. renaming and deleting are not offered for the same reason", async () => {
    // Both writes resolve the instance through the creator exactly as the read does,
    // so that row has no actions menu.
    await expect(page.getByTestId(`row-actions-${instances.someoneElses}`)).toHaveCount(0);
    await expect(page.getByTestId(`row-actions-${instances.ready}`)).toBeVisible();
  });

  await test.step("6. and opening one directly says so in the same terms", async () => {
    // The claim above is only worth making if it is what the backend actually does.
    // This is the same conversation, addressed directly.
    await loadPage(page, agentDetail(instances.someoneElses), { scenario: "ok" });
    const missing = page.getByTestId("conversation-details-modal").getByTestId("instance-not-found");
    await expect(missing).toBeVisible();
    await expect(missing).toContainText("started by someone else");
  });
});

/**
 * Item 3: navigation between an agent, its template and its conversations.
 *
 * As originally written the item asked for "the agents page filtered by that
 * template", which is circular under this shape — that filter *is* what an agent's
 * page shows. So what is left is a chain of links, and this walks it in both
 * directions.
 */
test("agents: an agent links to its template, and a conversation links up to its agent", async ({
  page,
}) => {
  await test.step("1. an agent's page links to the template it is cut from", async () => {
    await loadPage(page, agentPage(agents.k8s));
    await expectSettled(page);

    // To the template itself, because a template is a real object a reader may want
    // to change — and it is the half of the pair that this build can edit.
    await expect(page.getByTestId("agent-template-link")).toHaveAttribute(
      "href",
      `/agent-templates/kagent/${agents.k8s.template}`,
    );
    // Each node says what it is on the node itself, not behind an info icon.
    await expect(page.getByTestId("structure-template")).toContainText(
      "Agents built from it share these settings",
    );
  });

  await test.step("2. a conversation's row opens its conversation", async () => {
    await page.getByRole("tab", { name: /Conversations/ }).click();
    // The state tag, away from the name's link: the whole row opens it, as on the schedules tab.
    await page.getByTestId(`state-${instances.ready}`).click();
    await expect(page).toHaveURL(new RegExp(`/agents/${instances.ready}/conversation$`));
    // Arrived somewhere a message can be typed, which is what opening a conversation
    // is for. A route that resolved but rendered no composer would pass a URL check.
    await expect(page.getByTestId("conversation-input")).toBeEditable();
  });

  await test.step("3. and links back up to its agent from the rail", async () => {
    await page.getByTestId("agent-nav-agent-conversations").click();
    await expect(page).toHaveURL(new RegExp(`${agentPage(agents.k8s)}$`));
    await expectSettled(page);
    await page.getByRole("tab", { name: /Conversations/ }).click();
    // The reader's own two; somebody else's sit behind the toggle.
    await expect(dataRows(page)).toHaveCount(2);
  });

  await test.step("4. the conversation's own record links up too", async () => {
    await loadPage(page, `/agents/${instances.ready}`, { scenario: "ok" });
    await expectSettled(page);

    await expect(page.getByTestId("instance-agent-link")).toHaveAttribute(
      "href",
      agentPage(agents.k8s),
    );
  });
});

/**
 * Starting a conversation, which is what "New conversation" on an agent does.
 *
 * The whole story in one journey, because a create verified against anything but the
 * list is a create that passes with a broken backend: make it, come back, count.
 */
test("agents: a conversation is created by its first message, not by the click", async ({
  page,
}) => {
  /*
   * The behaviour this inverts, and why.
   *
   * "New conversation" used to call `CreateAgentInstance` and navigate to the result, so an
   * instance existed the moment somebody clicked — and every visit that changed its mind
   * left an empty conversation behind for good. That is measured, not feared: the live
   * cluster accumulated nine of them, all unnamed, none with a single message, and the
   * worker pool ran out twice in one afternoon because of it. An instance is not free —
   * it holds a prepared revision, and deleting the last instance referencing a revision
   * does not collect it.
   *
   * So the click opens a page, and the first message creates the conversation.
   */
  let before = 0;

  await test.step("1. the list is read first, so the count means something", async () => {
    await loadPage(page, conversationsTab(agents.k8s));
    await expect(dataRows(page).first()).toBeVisible({ timeout: 30_000 });
    await expectSettled(page);
    before = await dataRows(page).count();
    expect(before).toBeGreaterThan(0);
  });

  await test.step("2. the click opens a conversation that does not exist yet", async () => {
    await page.getByTestId("rail-new-conversation").click();
    // Addressed by the *agent*, because there is no instance to address it by — which
    // is the whole point. An id in this URL would mean something had been created.
    await page.waitForURL(new RegExp(`${agentNewConversation(agents.k8s)}$`), { timeout: 30_000 });
    await expect(page.getByTestId("new-conversation-empty")).toBeVisible();
    await expect(page.getByTestId("conversation-input")).toBeEditable();
  });

  await test.step("3. leaving without sending creates nothing", async () => {
    // The assertion the old behaviour could not pass, and the reason for the change.
    // Back through the rail, which is how a reader who changed their mind leaves.
    await page.getByTestId("agent-nav-agent-conversations").click();
    await expectSettled(page);
    await page.getByRole("tab", { name: /Conversations/ }).click();
    await expect(dataRows(page)).toHaveCount(before, { timeout: 30_000 });
  });

  await test.step("4. sending creates it, and lands in it", async () => {
    await page.getByTestId("rail-new-conversation").click();
    await page.waitForURL(new RegExp(`${agentNewConversation(agents.k8s)}$`), { timeout: 30_000 });
    await page.getByTestId("conversation-input").fill("Why is checkout crashlooping?");
    await page.getByTestId("conversation-send").click();

    // Now there is an id, because now there is a conversation.
    await page.waitForURL(/\/agents\/[0-9a-f-]{36}\/conversation$/, { timeout: 30_000 });
    await expect(page.getByTestId("new-conversation-error")).toHaveCount(0);
    // And the message that created it is in the transcript rather than lost in the
    // navigation — it is handed to the conversation page and sent there, so the reader sees
    // their own words in the conversation they are going to keep reading.
    await expect(page.getByTestId("conversation-message").first()).toContainText(
      "Why is checkout crashlooping?",
      { timeout: 30_000 },
    );
  });

  await test.step("5. and the message is not left behind for a reload to send again", async () => {
    /*
     * The opening message is handed over in memory, so nothing in the history entry can
     * send it again on a reload, Back or forward. Asserted against the entry rather than
     * by reloading, because a reload starts a fixture backend that has never heard of this
     * conversation.
     */
    const entry = await page.evaluate(() => JSON.stringify(window.history.state ?? null));
    expect(
      entry,
      "the opening message must not survive in the history entry",
    ).not.toContain("crashlooping");
  });

  await test.step("6. and the agent's list is the proof, with one more row", async () => {
    // Back through the rail rather than by reloading: the fixture backend keeps writes
    // in the page's own memory, so a full page load would start a backend that has
    // never heard of this conversation.
    await page.getByTestId("agent-nav-agent-conversations").click();
    await expectSettled(page);
    await page.getByRole("tab", { name: /Conversations/ }).click();
    // One more, not "at least one more" — and one, not two, which is what a request id
    // minted per send rather than per draft would have produced.
    await expect(dataRows(page)).toHaveCount(before + 1, { timeout: 30_000 });
  });

  await test.step("7. an agent with no ready revision cannot start one, and says why", async () => {
    await loadPage(page, conversationsTab(agents.preparing));
    await expectSettled(page);

    // `CreateAgentInstance` answers FailedPrecondition for a pair with no successful
    // revision. That used to be a tooltip on a disabled button, which is a reason a
    // reader only finds by hovering the thing they were about to give up on; it is an
    // alert on the page now, carrying the controller's own words.
    const blocked = page.getByTestId("agent-cannot-start");
    await expect(blocked).toBeVisible();
    await expect(blocked).toHaveAttribute("data-blocked-reason", /golden snapshot/);
  });
});

test("agents: a failed edit says why on the agent's page, not only in a tooltip", async ({ page }) => {
  /*
   * A typo in a Harness image used to surface only as "Update failed" with the
   * controller's message on hover. Nothing is blocked, because conversations keep the
   * last good revision, so `agent-cannot-start` never appears; this alert is the
   * only place on the page that says what went wrong.
   */
  await loadPage(page, agentPage(agents.updateFailed));
  await expectSettled(page);

  const failed = page.getByTestId("agent-update-failed");
  await expect(failed).toBeVisible();
  await expect(failed).toContainText("could not pull image ghcr.io/kagent-dev/kagent/claude-harnes:0.9.0");
  await expect(failed).toContainText("last good revision");
  await expect(page.getByTestId("agent-cannot-start")).toHaveCount(0);
  await expect(page.getByTestId("agent-revision-state")).toHaveAttribute("data-revision-state", "updateFailed");
});

test("agents: a ready agent shows no failure alert", async ({ page }) => {
  await loadPage(page, agentPage(agents.k8s));
  await expectSettled(page);
  await expect(page.getByTestId("agent-revision-state")).toHaveAttribute("data-revision-state", "ready");
  await expect(page.getByTestId("agent-update-failed")).toHaveCount(0);
});

test("agents: deleting an Agent preserves shared resources and conversations", async ({ page }) => {
  await loadPage(page, conversationsTab(agents.k8s));
  await expect(dataRows(page).first()).toBeVisible({ timeout: 30_000 });
  await pressOnce(page.getByTestId(`delete-${agents.k8s.name}`));
  await expect(dialog(page)).toContainText("Existing conversations keep their prepared revisions");
  await pressOnce(dialog(page).getByRole("button", { name: "Delete" }));
  await page.waitForURL(/\/agents(\?|$)/, {timeout: 30_000});
  await expect(rowNamed(page, agents.k8s.name)).toHaveCount(0);
  await loadPage(page, `/agent-templates/kagent/${agents.k8s.template}`);
  await expect(page.getByTestId("template-edit")).toBeVisible();
  await loadPage(page, `/agents/${instances.ready}/conversation`);
  await expect(page.getByTestId("conversation-input")).toBeVisible();
});

test("agents: conversations can be picked and deleted together from the table too", async ({
  page,
}) => {
  /*
   * The rail offers this, so the table does too: a reader clearing out an agent does it
   * from whichever surface they are on, and one that offers it while the other does not
   * is a difference they have to learn.
   */
  // Everyone's, so the rows the reader cannot tick are on screen too.
  await loadPage(page, `${conversationsTab(agents.k8s)}&show=all`);
  await expect(dataRows(page).first()).toBeVisible({ timeout: 30_000 });
  const selectAll = page.getByTestId("conversations-select-all");
  const count = page.getByTestId("conversations-selection-count");
  const ownBoxes = page.locator("tbody tr td.ant-table-selection-column input:not(:disabled)");

  await test.step("1. somebody else's conversation cannot be ticked", async () => {
    // An instance is scoped to its creator on write as well as read, so a checkbox
    // beside somebody else's would be offering a delete that is refused.
    const disabled = page.locator(
      "tbody tr td.ant-table-selection-column input:disabled",
    );
    await expect(disabled.first()).toBeVisible();
    await expect(count).toHaveText("Select all");
  });

  await test.step("2. picking one offers the bulk action, counted, and stays on the page", async () => {
    // The corner of the box's padded label, not the box: a near miss ticks it rather than opening the row.
    const label = page.locator("tbody tr td.ant-table-selection-column label:not(.ant-checkbox-wrapper-disabled)").first();
    await label.click({ position: { x: 2, y: 2 } });
    await expect(ownBoxes.first()).toBeChecked();
    await expect(page).toHaveURL(/[?&]tab=conversations/);
    await expect(count).toHaveText("1 selected");
    await expect(page.locator(".ant-checkbox-indeterminate")).toHaveCount(1);
  });

  await test.step("3. select all ticks every own row, and a second press clears them", async () => {
    await selectAll.click();
    await expect(count).toHaveText("2 selected");
    await expect(ownBoxes.nth(1)).toBeChecked();
    await selectAll.click();
    await expect(count).toHaveText("Select all");
    await expect(page.getByTestId("delete-2 selected")).toHaveCount(0);
  });

  await test.step("4. the page size is a choice, and Show all appears only past one page", async () => {
    await selectOption(page, "conversations-page-size", "10");
    await expect(page).toHaveURL(/[?&]size=10/);
    await page.getByTestId("conversations-page-size").click();
    // Four rows fit on one page of ten, so there is nothing more to show.
    await expect(page.getByTitle("Show all")).toHaveCount(0);
    await page.keyboard.press("Escape");
  });

  await test.step("5. deleting says what goes with it, and removes only the reader's rows", async () => {
    await selectAll.click();
    await expect(count).toHaveText("2 selected");
    const prompt = dialog(page);
    await page.getByTestId("delete-2 selected").click();
    await expect(prompt).toBeVisible();
    await expect(prompt).toContainText("can be recovered");
    // The reason it matters here rather than only being tidy.
    await expect(prompt).toContainText("workers they hold");
    await pressOnce(prompt.getByRole("button", { name: "Delete" }));
    // Somebody else's two stay; the list is the proof.
    await expect(dataRows(page)).toHaveCount(2);
    await expect(ownBoxes).toHaveCount(0);
    await expect(count).toHaveText("Select all");
  });
});

/**
 * The schedules that run this agent.
 *
 * A `ScheduledRun` names a harness and an agent template, which is the pair this page
 * is — so the section belongs here rather than on a conversation or on the template.
 * Two things are worth pinning, and neither is visible in a screenshot:
 *
 * - **The narrowing is the browser's, and it narrows on both halves of the pair.**
 *   `ListScheduledRuns` takes only a page, so the filter is client-side; keyed on the
 *   template alone it would show one agent's schedules under its twin.
 * - **A failed read is not an empty list.** The section must not offer "nothing runs
 *   this agent yet" when the truth is that it could not find out.
 */
test.describe(() => {
  // A zone without daylight saving, so the fixtures' 09:00 UTC always reads 6:00 PM.
  test.use({ timezoneId: "Asia/Tokyo", locale: "en-US" });

  test("agents: an agent lists the schedules that run it, and offers one when it has none", async ({
    page,
  }) => {
    await test.step("1. the schedules targeting this agent are listed", async () => {
      // The tab is in the address, so it opens straight onto the schedules.
      await loadPage(page, `${agentPage(agents.k8s)}?tab=schedules`);
      await expect(page.getByRole("tab", { name: "Schedules (3)" })).toHaveAttribute("aria-selected", "true");
      await expect(page.getByTestId("agent-schedules")).toBeVisible();
      await expectSettled(page);

      const list = page.getByTestId("agent-schedules-list");
      await expect(list.locator("tbody tr.ant-table-row")).toHaveCount(3);
      // Named and dated, not a bare UUID: a row saying only "Daily cluster report" does
      // not say when, and the id says nothing at all.
      await expect(list).toContainText("Daily cluster report");
      await expect(list).toContainText("Every day at 09:00");
      // The same columns the schedules page carries; the next run names the reader's zone.
      for (const column of ["Name", "Schedule", "Status", "Next run (GMT+9)", "Prompt"]) {
        await expect(list.getByRole("columnheader", { name: column, exact: true })).toBeVisible();
      }
      // The zone sits under the cadence, abbreviated.
      await expect(list.getByTestId("schedule-zone").first()).toHaveText("UTC");
      const nextRuns = list.locator("tbody tr.ant-table-row td:nth-child(4)");
      // Row 2 is the yearly schedule, Jan 1 at 06:00 UTC.
      for (const row of [0, 2]) {
        await expect(nextRuns.nth(row)).toHaveText(/^\d{1,2}\/\d{1,2}\/\d{4}, 6:00:00\sPM$/);
      }
      await expect(nextRuns.nth(1)).toHaveText(/^1\/1\/\d{4}, 3:00:00\sPM$/);
    });

    await test.step("2. each row leads to that schedule's page", async () => {
      const first = page
        .getByTestId("agent-schedules-list")
        .locator('[data-testid^="agent-schedule-link-"]')
        .first();
      const id = (await first.getAttribute("data-testid"))?.replace(
        "agent-schedule-link-",
        "",
      );
      await expect(first).toHaveAttribute("href", `/schedules/${id ?? ""}`);

      await first.click();
      await expect(page).toHaveURL(new RegExp(`/schedules/${id ?? ""}$`));
      // The schedule's own page, so the link is navigation rather than a URL that
      // happens to parse.
      await expect(pageTitle(page)).toHaveText("Schedule: Daily cluster report");
    });

    await test.step("2b. so does the rest of the row, without the link firing twice", async () => {
      await loadPage(page, agentPage(agents.k8s));
      await page.getByRole("tab", { name: /Schedules/ }).click();
      const row = page
        .getByTestId("agent-schedules-list")
        .locator("tbody tr.ant-table-row")
        .filter({ hasText: "Daily cluster report" })
        .first();
      // The cadence text, which is as far from the link as the row gets.
      await row.getByText("Every day at 09:00").click();
      await expect(page).toHaveURL(/\/schedules\/[0-9a-f-]+$/);
      await expect(pageTitle(page)).toHaveText("Schedule: Daily cluster report");
    });

    await test.step("3. an agent nothing schedules offers to create one", async () => {
      // The same template's twin on another harness has none, which is also the
      // assertion the client-side filter exists for: keyed on the template alone, the
      // three above would appear here too.
      await loadPage(page, `${agentPage(agents.sharedOnK8s)}?tab=schedules`);
      await expect(page.getByTestId("agent-schedules-empty")).toBeVisible();
      await expect(page.getByTestId("agent-schedules-list")).toHaveCount(0);

      const create = page.getByTestId("agent-schedules-create");
      await expect(create).toHaveAttribute("href", "/schedules/new");
      await expect(create).toContainText("New schedule");
    });

    await test.step("4. a failed read says so, and does not claim there are none", async () => {
      await loadPage(page, `${agentPage(agents.k8s)}?tab=schedules`, { scenario: "error" });

      const alert = page.getByTestId("agent-schedules-error");
      await expect(alert).toBeVisible();
      await expect(alert).toContainText("Could not load this agent's schedules");
      // The backend's own account of it, so the reader knows which call broke.
      await expect(alert).toContainText("asked to fail");
      // The specific bug this step exists for: a failure reported as an empty state.
      await expect(page.getByTestId("agent-schedules-empty")).toHaveCount(0);
      await expect(page.getByTestId("agent-schedules-create")).toHaveCount(0);
    });
  });
});

/**
 * What the agent is made of, shown as a tree on the overview tab.
 *
 * `shared-brain` exercises every branch: a server with a mix of tools that ask first,
 * a server with one all-tools binding, and an agent template used as a tool that itself uses one.
 */
test("agents: the page shows the agent's structure, and templates used as tools expand one level", async ({ page }) => {
  await loadPage(page, agentPage(agents.sharedOnK8s));
  await expectSettled(page);
  const structure = page.getByTestId("agent-structure");

  await test.step("1. the harness and the shared template head the tree", async () => {
    await expect(structure.getByTestId("structure-harness")).toContainText("kagent runtime");
    // Each section names its kind beside an icon.
    for (const node of ["structure-harness", "structure-template"]) {
      await expect(structure.getByTestId(node).locator("svg.lucide").first()).toBeVisible();
    }
    await expect(page.getByTestId("agent-template-link")).toHaveText("kagent/shared-brain");
    // Three agents reference the template: this one, the mirror and the twin.
    await expect(page.getByTestId("agent-template-shared")).toHaveText("Shared by 3 agents");
    await expect(page.getByTestId("agent-revision")).toHaveText("rev-shared-b…");
  });

  await test.step("2. tools open into one group per server, and mark the ones that ask first", async () => {
    const tools = structure.getByTestId("structure-tools").first();
    await expect(tools).toContainText("2 MCP servers");
    await expect(tools.locator('[data-testid^="structure-tool-server-"][data-testid$="-toggle"]')).toHaveCount(0);

    await tools.getByTestId("structure-tools-toggle").click();
    await expect(tools.getByTestId("structure-tools-toggle")).toHaveAttribute("aria-expanded", "true");

    // Two bindings on one server become one group, so there are two groups for two servers.
    const mixed = tools.getByTestId("structure-tool-server-kagent/kagent-tool-server");
    const allAsk = tools.getByTestId("structure-tool-server-kagent/ticket-tracker");
    await expect(mixed).toContainText("3 tools");
    await expect(allAsk).toContainText("All of its tools");

    const toggle = mixed.getByTestId("structure-tool-server-kagent/kagent-tool-server-toggle");
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(mixed.getByTestId("structure-tool-row-k8s_get_pods")).toHaveCount(0);
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await expect(mixed.getByRole("listitem")).toHaveCount(3);

    // Only the tool that asks first carries the icon.
    await expect(mixed.getByTestId("structure-tool-approval")).toHaveCount(1);
    await expect(
      mixed.getByTestId("structure-tool-row-k8s_describe_resource").getByRole("img", { name: "Asks before running" }),
    ).toBeVisible();
    await expect(mixed.getByTestId("structure-tool-row-k8s_get_pods").getByRole("img")).toHaveCount(0);

    // The server icon gives the counts when approval is mixed.
    await mixed.getByTestId("structure-tool-server-approval").hover();
    await expect(
      page.getByRole("tooltip").filter({ hasText: "1/3 tools in this server requires user approval to run" }),
    ).toBeVisible();

    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(mixed.getByTestId("structure-tool-row-k8s_get_pods")).toHaveCount(0);

    // An all-tools binding is one row, and its server asks first on every call.
    await expect(allAsk.getByTestId("structure-tool-server-approval")).toHaveAccessibleName("All tools in this server require user approval to run");
    await allAsk.getByTestId("structure-tool-server-kagent/ticket-tracker-toggle").click();
    await expect(allAsk.getByRole("listitem")).toHaveCount(1);
    await expect(allAsk.getByTestId("structure-tool-row-all")).toContainText(
      "Every tool on this server, including ones added later.",
    );
    await expect(allAsk.getByTestId("structure-tool-row-all").getByTestId("structure-tool-approval")).toBeVisible();
  });

  await test.step("3. an unreadable template warns in its own row and its sibling still expands", async () => {
    await expect(structure.getByTestId("structure-subagents")).toContainText("Agent templates as tools");
    const missing = structure.getByTestId("structure-subagent-reviewer");
    const warning = missing.getByTestId("structure-subagent-error");
    await expect(warning).toHaveCount(0);
    await missing.getByTestId("structure-subagent-reviewer-toggle").click();
    await expect(warning).toBeVisible();
    await expect(warning).toContainText("Could not read this agent template");
    await expect(warning).toContainText("kagent/retired-reviewer");

    const noteTaker = structure.getByTestId("structure-subagent-note-taker");
    await expect(noteTaker.getByTestId("structure-subagent-note-taker-when")).toHaveText(
      "When to call it: Writes up what was decided.",
    );
    // The title is the link to the template.
    await expect(noteTaker.getByTestId("structure-subagent-note-taker-link")).toHaveAttribute(
      "href",
      "/agent-templates/kagent/note-taker",
    );
    await noteTaker.getByTestId("structure-subagent-note-taker-toggle").click();
    await expect(noteTaker.getByTestId("structure-model").first()).toContainText("kagent/default-model-config");
    await expect(noteTaker.getByTestId("structure-subagent-error")).toHaveCount(0);
    await expect(warning).toBeVisible();
  });

  await test.step("4. only one level is shown: the nested template lists no templates as tools", async () => {
    // `note-taker` uses `triage` as a tool, but the backend runs one level only.
    const noteTaker = structure.getByTestId("structure-subagent-note-taker");
    await expect(noteTaker.getByTestId("structure-tools")).toBeVisible();
    await expect(noteTaker.getByTestId("structure-subagents")).toHaveCount(0);
    await expect(structure.getByTestId("structure-subagent-triage")).toHaveCount(0);
  });

});

test("agents: the structure links to the harness, the MCP server and a tool, and each leads back", async ({ page }) => {
  const overview = agentPage(agents.sharedOnK8s);
  await loadPage(page, overview);
  await expectSettled(page);

  await test.step("1. the harness opens its page, and back returns to the agent", async () => {
    await page.getByTestId("agent-structure-harness-link").click();
    await expect(page).toHaveURL(/\/harnesses\/kagent\/k8s-agent$/);
    await page.getByTestId("harness-back").click();
    await expect(page).toHaveURL(new RegExp(`${overview}(\\?|$)`));
  });

  await test.step("1b. the model opens its page, and back returns to the agent", async () => {
    await page.getByTestId("agent-structure-model-link").first().click();
    await expect(page).toHaveURL(/\/models\/kagent\/default-model-config\/edit/);
    await page.getByTestId("form-back-link").click();
    await expect(page).toHaveURL(new RegExp(`${overview}(\\?|$)`));
  });

  await test.step("2. an MCP server opens its page, and back returns to the agent", async () => {
    const tools = page.getByTestId("structure-tools").first();
    await tools.getByTestId("structure-tools-toggle").click();
    await tools.getByTestId("structure-tool-server-kagent/kagent-tool-server-link").click();
    await expect(page).toHaveURL(/\/mcp-servers\/kagent\/kagent-tool-server\?/);
    await page.getByTestId("mcp-server-back").click();
    await expect(page).toHaveURL(new RegExp(`${overview}(\\?|$)`));
  });

  await test.step("3. a tool opens its server searched to that tool", async () => {
    const tools = page.getByTestId("structure-tools").first();
    await tools.getByTestId("structure-tools-toggle").click();
    const server = tools.getByTestId("structure-tool-server-kagent/kagent-tool-server");
    await server.getByTestId("structure-tool-server-kagent/kagent-tool-server-toggle").click();
    await server.getByTestId("structure-tool-link-kagent/kagent-tool-server-k8s_get_pods").click();
    await expect(page).toHaveURL(/\/mcp-servers\/kagent\/kagent-tool-server\?.*k8s_get_pods/);
    await expect(page.getByTestId("mcp-server-search-input")).toHaveValue("k8s_get_pods");
    await page.getByTestId("mcp-server-back").click();
    await expect(page).toHaveURL(new RegExp(`${overview}(\\?|$)`));
  });

  await test.step("4. an agent template tool's title opens the template, and back returns to the agent", async () => {
    await page.getByTestId("structure-subagent-note-taker-link").click();
    await expect(page).toHaveURL(/\/agent-templates\/kagent\/note-taker$/);
    await page.getByTestId("form-back-link").click();
    await expect(page).toHaveURL(new RegExp(`${overview}(\\?|$)`));
  });
});

test("agents: overview is the default tab, and every tab is reachable by click and by address", async ({ page }) => {
  await loadPage(page, agentPage(agents.sharedOnK8s));
  await expectSettled(page);
  const tab = (name: string | RegExp) => page.getByRole("tab", { name });

  await test.step("1. the overview opens first and shows the structure, with counts on the others", async () => {
    await expect(tab("Overview")).toHaveAttribute("aria-selected", "true");
    await expect(page.getByTestId("agent-structure")).toBeVisible();
    await expect(tab("Conversations (1)")).toBeVisible();
    await expect(tab("Schedules (0)")).toBeVisible();
    for (const name of ["Overview", "Conversations (1)", "Schedules (0)"]) {
      await expect(tab(name).locator("svg")).toHaveCount(1);
    }
    await expect(page.getByTestId("conversations-table")).toBeHidden();
    await expect(page).not.toHaveURL(/[?&]tab=/);
  });

  await test.step("2. clicking a tab selects it and keeps it in the address", async () => {
    await tab("Schedules (0)").click();
    await expect(page.getByTestId("agent-schedules-empty")).toBeVisible();
    await expect(page).toHaveURL(/[?&]tab=schedules/);
    await tab("Conversations (1)").click();
    await expect(page.getByTestId("conversations-table")).toBeVisible();
    await expect(page).toHaveURL(/[?&]tab=conversations/);
    await tab("Overview").click();
    await expect(page.getByTestId("agent-structure")).toBeVisible();
    await expect(page).not.toHaveURL(/[?&]tab=/);
  });

  await test.step("3. each address opens its own tab", async () => {
    for (const [key, name] of [
      ["overview", "Overview"],
      ["conversations", "Conversations (1)"],
      ["schedules", "Schedules (0)"],
    ] as const) {
      await loadPage(page, `${agentPage(agents.sharedOnK8s)}?tab=${key}`);
      await expect(tab(name)).toHaveAttribute("aria-selected", "true");
    }
  });
});

test("agents: the header puts New conversation last, and keeps Delete well apart from Edit", async ({ page }) => {
  // Wide enough for the title and all four actions on one row; narrower widths wrap them.
  await page.setViewportSize({ width: 1680, height: 900 });
  await loadPage(page, agentPage(agents.k8s));
  await expectSettled(page);
  const title = page.getByTestId("agent-name");
  const remove = page.getByTestId(`delete-${agents.k8s.name}`);
  const edit = page.getByTestId("agent-edit");
  const newChat = page.getByTestId("agent-new-chat");

  await test.step("1. the actions share the title's row, in the order Delete, New agent from this, Edit, New conversation", async () => {
    await expect(remove).toBeVisible();
    await expect(edit).toBeVisible();
    await expect(newChat).toBeVisible();
    const [t, d, e, n] = await Promise.all([title, remove, edit, newChat].map((l) => l.boundingBox()));
    if (!t || !d || !e || !n) throw new Error("header controls are not laid out");
    expect(Math.abs(t.y + t.height / 2 - (d.y + d.height / 2))).toBeLessThan(t.height);
    const copy = await page.getByTestId("agent-copy").boundingBox();
    if (!copy) throw new Error("the copy button is not laid out");
    expect(d.x + d.width).toBeLessThan(copy.x);
    expect(copy.x + copy.width).toBeLessThan(e.x);
    expect(e.x + e.width).toBeLessThan(n.x);
    // Far enough from Edit that a slip does not land on Delete.
    expect(e.x - (d.x + d.width)).toBeGreaterThanOrEqual(24);
  });

  await test.step("2. Delete still asks first", async () => {
    await remove.click();
    await expect(dialog(page)).toContainText("Existing conversations keep their prepared revisions");
    await dialog(page).getByRole("button", { name: "Cancel" }).click();
    await expect(dialog(page)).toBeHidden();
    await expect(remove).toBeVisible();
  });

  // Last, so no click follows the resize: Firefox applies it after the call returns.
  await test.step("3. a narrow window wraps the header without a sideways scroll", async () => {
    await page.setViewportSize({ width: 600, height: 900 });
    await expect(newChat).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
      .toBe(true);
  });
});

test("agents: the header labels its fields, and the revision's tooltip is on its text only", async ({ page }) => {
  await loadPage(page, agentPage(agents.sharedOnK8s));
  await expectSettled(page);
  const header = page.getByTestId("agent-header");
  const revision = page.getByTestId("agent-revision");
  const fullRevision = page.getByRole("tooltip").filter({ hasText: "rev-shared-brain" });

  await test.step("1. status, namespace and revision are labelled", async () => {
    for (const label of ["Status", "Namespace", "Revision"]) {
      await expect(header.getByText(label, { exact: true })).toBeVisible();
    }
  });

  await test.step("2. hovering the shortened revision shows it in full", async () => {
    await revision.getByText("rev-shared-b…").hover();
    await expect(fullRevision).toBeVisible();
  });

  await test.step("3. hovering the copy button shows only its own tooltip", async () => {
    await revision.getByRole("button").hover();
    // The copy tooltip appearing first means the hover landed before the absence is checked.
    await expect(page.getByRole("tooltip").filter({ hasText: "Copy" })).toBeVisible();
    await expect(fullRevision).toBeHidden();
  });
});

test("agents: an inline template is shown as part of the agent", async ({ page }) => {
  await loadPage(page, agentPage({ name: "release-notes", template: "", harness: "" }));
  await expectSettled(page);
  await expect(page.getByTestId("agent-template-inline")).toHaveText("Inline");
  await expect(page.getByTestId("agent-template-link")).toHaveCount(0);
  await expect(page.getByTestId("structure-tools")).toContainText("This agent answers from the model alone.");
});
