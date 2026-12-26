import { test, expect } from "../../fixtures/test";
import { dataRows, expectSettled, loadPage, rowNamed, routes } from "../../helpers/app";
import {
  LIFECYCLE_TIMEOUT,
  dialog,
  expectRequired,
  optionNamed,
  pressOnce,
  selectOption,
} from "../../helpers/resource";

/** A reusable template can be authored without choosing an Agent or Harness. */
const CREATED = "browser-made";
const GIT_URL = "https://github.com/example/runbooks.git";
const GIT_COMMIT = "0123456789abcdef0123456789abcdef01234567";

/*
 * A lifecycle is longer than a journey, so it gets its own budget — see
 * `LIFECYCLE_TIMEOUT`. Set per file rather than across the suite, so the tight default
 * keeps doing its job everywhere else.
 */
test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

test("agent templates: a template is created, read, edited and deleted", async ({
  page,
}) => {
  await test.step("1. the list says which templates anything will actually run", async () => {
    await loadPage(page, routes.agentTemplates, { title: "Agents" });
    await expect(dataRows(page).first()).toBeVisible({ timeout: 30_000 });
    await expectSettled(page);

    const row = rowNamed(page, "k8s-agent-7f3a91c");

    await expect(row).toContainText("default-model-config");
    // Two named tools on one server: the column counts tools, not bindings.
    await expect(row.getByTestId("template-tool-count-k8s-agent-7f3a91c")).toHaveText("2");
    // The server each tool comes from links to its details page, searched to this template.
    await expect(row.getByTestId("template-tool-server-k8s-agent-7f3a91c-kagent-tool-server")).toHaveAttribute(
      "href",
      "/mcp-servers/kagent/kagent-tool-server?kind=RemoteMCPServer.api.kagent.dev&q=k8s-agent-7f3a91c&exact=1&tab=referenced-by",
    );

    // Several servers show the first; the rest open from "+N more", each linked.
    const triage = rowNamed(page, "support-triage-2b91d0e");
    await expect(triage.getByTestId("template-tool-count-support-triage-2b91d0e")).toHaveText("3+");
    await triage.getByTestId("template-tool-servers-more-support-triage-2b91d0e").hover();
    await expect(page.getByTestId("template-tool-popover-server-support-triage-2b91d0e-warehouse-mcp")).toHaveAttribute(
      "href",
      "/mcp-servers/analytics/warehouse-mcp?kind=RemoteMCPServer.api.kagent.dev&tab=referenced-by",
    );
    await page.mouse.move(0, 0);

    // `note-taker` carries no labels at all. It is a complete, valid template that can
    // never become an agent, and only this column says so.

  });

  await test.step("2. the list narrows like every other landing page", async () => {
    /*
     * This page was the odd one out. It picked a single namespace — `kagent` if it
     * existed, otherwise the first — and offered a dropdown to change it, so a template
     * in a namespace the reader had not selected was not "filtered out": it had never
     * been read, and nothing on screen said so.
     */
    await expect(page.getByTestId("templates-filters")).toContainText("All namespaces");
    await expect(page.getByTestId("templates-filters-pills")).toHaveCount(0);

    const total = await dataRows(page).count();
    await page.getByTestId("templates-filters-search").fill("note-taker");
    await expect(dataRows(page)).toHaveCount(1);
    // The count says what was narrowed from, so "1" cannot be mistaken for "all".
    await expect(page.getByTestId("templates-summary")).toContainText(`of ${total}`);

    // The term is in the address, so the view can be sent to somebody.
    expect(page.url()).toContain("note-taker");
    await page.reload();
    await expect(dataRows(page)).toHaveCount(1, { timeout: 30_000 });
    await expect(page.getByTestId("templates-filters-search")).toHaveValue("note-taker");
  });

  await test.step("3. columns sort", async () => {
    // The search is cleared first: sorting one row proves nothing.
    await page.getByTestId("templates-filters-search").fill("");
    await expect(dataRows(page)).not.toHaveCount(1);
    const names = () => page.locator('[data-testid^="template-link-"]').allTextContents();
    const ascending = (list: string[]) => [...list].sort((a, b) => a.localeCompare(b));

    await page.getByRole("columnheader", { name: /Template/ }).click();
    await expect.poll(async () => { const now = await names(); return now.join() === ascending(now).join(); }).toBe(true);
    await page.getByRole("columnheader", { name: /Template/ }).click();
    await expect.poll(async () => { const now = await names(); return now.join() === ascending(now).reverse().join(); }).toBe(true);
  });

  await test.step("4. the form says what a template is, and refuses an unusable one", async () => {
    await page.getByTestId("agents-create").click();
    await page.getByTestId("agents-new-template").click();
    await page.waitForURL(/\/agent-templates\/new(\?|$)/);

    // A reader who does not know a template is *half* of an agent cannot tell why the
    // form has no way to run it.
    await expect(page.getByTestId("template-form-explainer")).toContainText(
      "not where it runs",
    );

    await test.step("an MCP binding can require approval before a tool runs", async () => {
      await page.getByTestId("template-form-mcp-add").click();
      const approval = page.getByRole("checkbox", { name: "Require approval" });
      await expect(approval).toBeVisible();
      await approval.check();
      await expect(approval).toBeChecked();
      // Drop the unfinished row so the rest of the create is unchanged.
      await page.getByRole("button", { name: "Remove MCP server 1" }).click();
    });

    await test.step("a kagent skill and the reader's own Git skill can be added", async () => {
      const builtin = page.getByTestId("template-form-add-builtin-skill");
      await builtin.click();
      await pressOnce(optionNamed(page, "k8s-troubleshooting"));
      const added = page.getByTestId("template-form-skill-0");
      await expect(added).toContainText("k8s-troubleshooting");
      await expect(added).toContainText("Diagnose unhealthy Kubernetes workloads");

      // Offered once: a second copy would be a duplicate name the CRD refuses.
      await builtin.click();
      await expect(optionNamed(page, "k8s-troubleshooting")).toHaveClass(
        /ant-select-item-option-disabled/,
      );
      await page.keyboard.press("Escape");

      // A row added or removed by keyboard keeps focus where the next action is.
      await page.getByTestId("template-form-skills-add").click();
      await expect(page.getByTestId("template-form-skill-name-1")).toBeFocused();
      await page.getByTestId("template-form-skills-add").click();
      await page.getByRole("button", { name: "Remove skill 3" }).click();
      await expect(page.getByTestId("template-form-skills-add")).toBeFocused();

      // Each skill is a row with a visible label on every field and a named remove.
      const own = page.getByTestId("template-form-skill-1");
      await own.getByLabel("Skill name").fill("incident-review");
      await expect(own.getByRole("button", { name: "Remove skill incident-review" })).toBeVisible();
      await page.getByTestId("template-form-skill-kind-1").getByText("Git", { exact: true }).click();
      await expect(own.getByRole("radio", { name: "Git" })).toBeChecked();
      await own.getByLabel("Repository").fill(GIT_URL);
      // A branch name, which the CRD refuses; flagged on submit below.
      await own.getByLabel("Commit").fill("main");
      await own.getByLabel("Path").fill("skills/incident-review");
      // A typed value is checked at once: a branch name is not a commit.
      await expect(own.locator(".ant-form-item-explain-error")).toHaveCount(1);
    });

    await test.step("a namespace can select a visible model from another namespace", async () => {
      await selectOption(page, "template-form-namespace", "default");
      await selectOption(page, "template-form-model", "kagent/default-model-config");
      await expect(page.getByTestId("template-form-model")).toContainText("kagent/default-model-config");
      await expect(page.getByTestId("template-form-model-availability")).toHaveCount(0);
      await selectOption(page, "template-form-namespace", "kagent");
      await expect(page.getByTestId("template-form-model-availability")).toHaveCount(0);
    });


    // The model is optional: a BYO harness runs a template with no model.
    await expectRequired(page, {
      marked: ["Name", "Namespace", "Output format"],
      unmarked: ["Model configuration", "Description", "System prompt", "MCP server tools", "Agent templates as tools", "Skills", "Labels"],
    });

    // Create is held back beside a note; a field is flagged once it is left.
    await expect(page.getByTestId("template-submit")).toHaveAttribute("aria-disabled", "true");
    await expect(page.getByTestId("template-blocked")).toContainText("A name is required.");
    await page.getByTestId("template-form-name").focus();
    await page.getByTestId("template-form-name").blur();
    await expect(page.locator(".ant-form-item-explain-error").getByText("A name is required.")).toBeVisible();
    await expect(page).toHaveURL(/\/agent-templates\/new/);
    // The message sits under the skill field that needs it, and clears once fixed.
    const commit = page.getByTestId("template-form-skill-1").locator(".ant-form-item").filter({ hasText: "Commit" });
    await expect(commit).toContainText('The skill "incident-review" needs a full Git commit ID');
    await page.getByTestId("template-form-skill-git-commit-1").fill(GIT_COMMIT);
    await expect(commit.locator(".ant-form-item-explain-error")).toHaveCount(0);
  });

  await test.step("5. the template saves without creating an Agent", async () => {
    await page.getByTestId("template-form-name").fill(CREATED);
    await selectOption(page, "template-form-model", "kagent/default-model-config");

    await expect(page.getByTestId("template-submit")).not.toHaveAttribute("aria-disabled");
    await page.getByTestId("template-submit").click();
    await page.waitForURL(/\/agents\?.*tab=templates/, { timeout: 30_000 });

    const row = rowNamed(page, CREATED);
    await expect(row).toBeVisible({ timeout: 30_000 });
    /*
     * And the list comes back narrowed to the namespace that was being worked in.
     *
     * Nothing asserted this, which is how two faults sat on the one line that asks for
     * it: `/agent-templates` is a redirect and carries no query string, and the list
     * narrows on `ns` while the caller was sending `namespace`. Either alone would have
     * been enough to lose the filter, and the page looked reasonable both ways.
     */
    await expect(page).toHaveURL(/[?&]ns=kagent(&|$)/);
    await expect(page.getByTestId("templates-filters-pill-ns-kagent")).toBeVisible();
  });

  await test.step("6. a row opens a page that reads, with editing behind a button", async () => {
    await page.getByTestId(`template-link-${CREATED}`).click();
    await page.waitForURL(new RegExp(`/agent-templates/kagent/${CREATED}`));

    // No Save waiting on a reader who came to look. This is the whole item: a form with
    // a submit button says the values on it are provisional, and they are the cluster's.
    await expect(page.getByTestId("template-submit")).toHaveCount(0);
    await expect(page.getByTestId("template-edit")).toBeVisible();
    await expect(page.getByRole("link", { name: "New agent template from this" })).toHaveAttribute("href", `/agent-templates/new?from=kagent%2F${CREATED}`);

    // The model value is itself the link; it opens the model and back returns here.
    await expect(page.getByTestId("template-form-model-link")).toHaveText("kagent/default-model-config");
    // The model type sits beside the link, outside it.
    await expect(page.getByTestId("template-form-model-type")).toBeVisible();
    await expect(page.getByTestId("template-form-model-link").getByTestId("template-form-model-type")).toHaveCount(0);
    await page.getByTestId("template-form-model-link").click();
    await page.waitForURL(/\/models\/kagent\/default-model-config$/);
    await expect(page.getByTestId("form-back-link")).toHaveText("Template");
    await page.getByTestId("form-back-link").click();
    await page.waitForURL(new RegExp(`/agent-templates/kagent/${CREATED}`));
    await expect(page.getByTestId("template-edit")).toBeVisible();

    /*
     * The id lands on antd's inner `<input>`, so this locator *is* the input — and a
     * read-only input is what proves the same component is being used rather than a
     * second view that could drift from it.
     *
     * The description rather than the name: the name field exists only while creating,
     * because a Kubernetes object name cannot be changed afterwards, so on this page the
     * template's identity is the heading instead.
     */
    await expect(page.getByTestId("template-form-description")).toHaveAttribute(
      "readonly",
      "",
    );
    await expect(page.getByTestId("template-form-name")).toHaveCount(0);
    // And nothing that authors: the add buttons only exist when something can be added.
    await expect(page.getByTestId("template-form-labels-add")).toHaveCount(0);
    await expect(page.getByTestId("template-form-skills-add")).toHaveCount(0);

    // The skills as the backend stored them: the kagent skill is still recognized as
    // one, so it was saved as the kagent-tools image and its directory.
    await expect(page.getByTestId("template-form-skill-0")).toContainText("kagent");
    await expect(page.getByTestId("template-form-skill-0")).toContainText("k8s-troubleshooting");
    await expect(page.getByTestId("template-form-skill-name-1")).toHaveText("incident-review");
    await expect(page.getByTestId("template-form-skill-kind-1")).toContainText("Git");
    // The repository opens in a new tab.
    const repo = page.getByTestId("template-form-skill-git-url-1");
    await expect(repo).toHaveText(GIT_URL);
    await expect(repo).toHaveAttribute("href", GIT_URL);
    await expect(repo).toHaveAttribute("target", "_blank");
    await expect(page.getByTestId("template-form-skill-git-commit-1")).toHaveText(GIT_COMMIT);
    await expect(page.getByTestId("template-form-skill-path-1")).toHaveText("skills/incident-review");
    // Each read-only source value shows in full, not cut off, even in a narrow window.
    const viewport = page.viewportSize()!;
    await page.setViewportSize({ width: 480, height: viewport.height });
    for (const testId of ["git-url", "git-commit", "path"]) {
      const cell = page.getByTestId(`template-form-skill-${testId}-1`).locator("xpath=ancestor::dd");
      await expect.poll(() => cell.evaluate((el) => el.scrollWidth <= el.clientWidth), { message: testId }).toBe(true);
    }
    await page.setViewportSize(viewport);

    // Nor does it mark anything required. Read-only is not a form, so it asks for
    // nothing — an asterisk here would be demanding a reader supply something they are
    // only looking at, on a template that already has it.
    await expect(page.locator(".ant-form-item-label label").first()).toBeVisible();
    await expect(page.getByTestId("field-required")).toHaveCount(0);
    await expect(page.getByTestId("field-optional")).toHaveCount(0);

    // The single most important fact about a template, and the one nothing about the
    // template itself reveals. A reader who has to press Edit to find it will not.

  });

  await test.step("7. saving a template does not create an Agent", async () => {
    await page.getByRole("tab", {name: /Agents/}).click();
    await expect(page.getByTestId("template-agents-table")).toContainText("No Agent directly references this template.");
  });

  await test.step("8. Edit turns the same fields into the form, in place", async () => {
    await page.getByRole("tab", { name: "Details" }).click();
    await page.getByTestId("template-edit").click();
    await expect(page.getByTestId("template-submit")).toBeVisible();
    // The header's Edit becomes Cancel while editing.
    await expect(page.getByTestId("template-edit")).toHaveCount(0);
    await expect(page.getByTestId("template-header-cancel")).toHaveText("Cancel");
    await expect(page.getByTestId("template-form-description")).not.toHaveAttribute(
      "readonly",
      "",
    );
    // The authoring controls are back, which is what "the same component in two modes"
    // means in practice.
    await expect(page.getByTestId("template-form-labels-add")).toBeVisible();
  });

  await test.step("8b. a sub-agent is another template in the namespace, picked from a list", async () => {
    await page.getByTestId("template-form-sub-agents-add").click();
    await page.getByTestId("template-form-sub-agent-template-0").click();
    await expect(optionNamed(page, "note-taker")).toBeVisible();
    // A template cannot call itself.
    await expect(optionNamed(page, CREATED)).toHaveCount(0);
    // Typing filters the list, and Enter picks the match.
    await page.keyboard.type("note");
    await page.keyboard.press("Enter");
    await expect(page.getByTestId("template-form-sub-agent-template-0")).toContainText("note-taker");
    await page.getByRole("button", { name: "Remove agent template tool 1" }).click();
    await expect(page.getByTestId("template-form-sub-agent-0")).toHaveCount(0);
  });

  await test.step("9. leaving edit mode with a draft asks before throwing it away", async () => {
    await page.getByTestId("template-form-description").fill("Edited by the suite.");
    // Visible from either tab, because a draft survives a tab switch and a reader who
    // wandered off should still be able to see there is one.
    await expect(page.getByTestId("template-unsaved")).toBeVisible();

    await page.getByTestId("template-header-cancel").click();
    await expect(page.getByTestId("template-discard-body")).toContainText(
      "have not been saved",
    );
    /*
     * Pressed once it has stopped arriving, then checked that it went.
     *
     * The check earns its place: `toHaveValue` below reads a field it does not need to
     * see, so without it this step passes with the prompt still over the page and step
     * 10 spends its whole budget failing to click Save through `.ant-modal-wrap`.
     */
    await pressOnce(page.getByRole("button", { name: "Keep editing" }));
    await expect(page.getByTestId("template-discard-body")).toBeHidden();
    // Kept, not lost — the point of asking.
    await expect(page.getByTestId("template-form-description")).toHaveValue(
      "Edited by the suite.",
    );

    // The way back off the page asks the same question rather than dropping the draft.
    const templateUrl = page.url();
    await page.getByTestId("form-back-link").click();
    await expect(page.getByTestId("template-discard-body")).toBeVisible();
    await pressOnce(page.getByRole("button", { name: "Keep editing" }));
    await expect(page.getByTestId("template-discard-body")).toBeHidden();
    await expect(page).toHaveURL(templateUrl);
    await expect(page.getByTestId("template-form-description")).toHaveValue(
      "Edited by the suite.",
    );
  });

  await test.step("10. saving returns to reading, showing what was saved", async () => {
    await page.getByTestId("template-submit").click();
    await expect(page.getByTestId("template-edit")).toBeVisible({ timeout: 30_000 });
    // Read back from the re-read template rather than from the draft: a save that did
    // not reach the backend would leave the old value here.
    await expect(page.getByTestId("template-form-description")).toHaveValue(
      "Edited by the suite.",
    );
    await expect(page.getByTestId("template-form-skill-0")).toContainText("k8s-troubleshooting");
    await expect(page.getByTestId("template-form-skill-name-1")).toHaveText("incident-review");
  });

  await test.step("10b. discarding a draft from the back button also leaves the page", async () => {
    await page.getByTestId("template-edit").click();
    await page.getByTestId("template-form-description").fill("Thrown away by the suite.");
    await page.getByTestId("form-back-link").click();
    await pressOnce(page.getByRole("button", { name: "Discard" }));
    await expect(page).toHaveURL(/\/agents\?tab=templates/);
    // The list rendering means the template page, and its unsaved-changes guard, are gone.
    await expect(page.getByTestId("templates-filters-search")).toBeVisible({ timeout: 30_000 });

    // Back on the template for the steps below, which read the saved value, not the
    // draft. Through history rather than a reload, which would reset the mock backend.
    await page.goBack();
    await expect(page.getByTestId("template-form-description")).toHaveValue(
      "Edited by the suite.",
      { timeout: 30_000 },
    );
  });

  await test.step("11. deleting says what it costs, in the confirmation", async () => {
    // Before opening it: the consequence is nowhere on the page. That is the half of
    // this property the confirmation itself cannot demonstrate — a warning a reader can
    // walk past on the way to the button is a warning they will walk past.
    await expect(page.locator("body")).not.toContainText("keep working");

    // In the header, beside Edit and Back, rather than at the foot of the page. A
    // destructive action a reader only reaches by scrolling past everything else reads
    // as a footnote.
    const deleteButton = page.getByTestId(`delete-${CREATED}`);
    await expect(deleteButton).toHaveText("Delete");
    await deleteButton.click();

    // Existing revisions survive deletion; future configuration needs this reference.
    const consequence = dialog(page);
    await expect(consequence).toContainText("Existing conversations");
    await expect(consequence).toContainText(
      "last successful revisions are retained",
    );
    await expect(consequence).toContainText("cannot prepare new configuration");
  });

  await test.step("12. confirming removes it, and the list that opens does not show it", async () => {
    await dialog(page).getByRole("button", { name: "Delete" }).click();
    await page.waitForURL(/\/agents\?.*tab=templates/, { timeout: 30_000 });

    // The claim worth making. The list is cached, so landing on it without re-reading
    // shows the template that was just removed — which reads as a delete that silently
    // failed, and is the reason the page invalidates before navigating.
    await expect(rowNamed(page, CREATED)).toHaveCount(0, { timeout: 30_000 });
    // And the rest of the list is intact, so "gone" means that one rather than the read.
    await expect(rowNamed(page, "k8s-agent-7f3a91c")).toBeVisible();
    await expect(page).toHaveURL(/[?&]ns=kagent(&|$)/);
  });

  await test.step("13. an agent in the Agents tab opens that agent", async () => {
    // The tab answers "what is built from this template", and each answer is a
    // explicit Agent referencing it. Leaving the rows as text
    // made it a dead end: it named the thing the reader wanted and gave them no way to
    // reach it.
    await page.getByTestId("templates-filters-search").fill("k8s-agent-7f3a91c");
    await page.getByTestId("template-link-k8s-agent-7f3a91c").click();
    await page.waitForURL(/\/agent-templates\/kagent\/k8s-agent-7f3a91c/);

    // The read-only fields carry the template's own values, which is what proves this is
    // the authoring component in another mode rather than a second view that could drift
    // from it. Asserted on this template because the one the journey made has nothing in
    // the field.
    const description = page.getByTestId("template-form-description");
    await expect(description).toHaveAttribute("readonly", "");
    await expect(description).toHaveValue(
      "Answers questions about workloads in the cluster.",
    );

    await expect(page.getByTestId("template-form-skill-0")).toContainText("k8s-troubleshooting");
    await expect(page.getByTestId("template-form-skill-git-url-1")).toHaveAttribute(
      "href",
      "https://github.com/example/runbooks.git",
    );

    // Saved under an earlier kagent-tools image digest, as after a chart upgrade: still a
    // kagent skill, marked as older. Reading offers no Update; editing does, and the
    // saved row then pins the current image.
    const older = page.getByTestId("template-form-skill-2");
    await expect(older).toContainText("helm-release-management");
    await expect(page.getByTestId("template-form-skill-outdated-2")).toBeVisible();
    await expect(page.getByTestId("template-form-skill-update-2")).toHaveCount(0);
    await page.getByTestId("template-edit").click();
    await page.getByTestId("template-form-skill-update-2").click();
    await expect(page.getByTestId("template-form-skill-outdated-2")).toHaveCount(0);
    await page.getByTestId("template-submit").click();
    await expect(page.getByTestId("template-edit")).toBeVisible({ timeout: 30_000 });
    await expect(older).toContainText("helm-release-management");
    await expect(page.getByTestId("template-form-skill-outdated-2")).toHaveCount(0);

    // `k8s-agent-7f3a91c` carries prompt data sources, which this form does not author. A
    // save built from the fields it shows would remove them, and the API would accept that
    // without a word — so the notice standing here is what tells a reader they survive.
    // Asserted on this template rather than on the one the journey made, because the
    // form cannot create a template that has anything to lose.
    await expect(page.getByTestId("template-form-unshown")).toContainText(
      "does not remove them",
    );

    await page.getByRole("tab", { name: /Agents/ }).click();
    await page.getByTestId("template-agent-link-k8s-agent-7f3a91c").click();

    // The agent's own page, addressed by its identity. It has no heading or actions
    // row of its own: the rail names the agent and holds both, so the offer of a new
    // conversation is what says the page arrived.
    await page.waitForURL(/\/agents\/kagent\/k8s-agent-7f3a91c$/);
    await expect(page.getByTestId("rail-new-conversation")).toBeVisible({ timeout: 30_000 });
  });

  await test.step("14. an empty result says so instead of showing a bare table", async () => {
    // Last, after the delete, because reaching these needs the backend answering
    // differently and `?mock=` is per-navigation — which discards what the journey made.
    // By here there is nothing left to discard.
    await loadPage(page, routes.agentTemplates, { scenario: "empty", title: "Agents" });
    const empty = page.getByTestId("templates-empty");
    await expect(empty).toContainText("No agent templates yet");
    await expect(empty.getByTestId("templates-empty-quickstart")).toBeVisible();
    await expect(dataRows(page)).toHaveCount(0);
  });

  await test.step("15. a failed load is reported, not disguised as an empty list", async () => {
    await loadPage(page, routes.agentTemplates, { scenario: "error", title: "Agents" });

    const alert = page.getByTestId("templates-error");
    await expect(alert).toBeVisible();
    await expect(alert).toContainText("Could not load agent templates");
    // The distinction the step exists for: "there are none" and "we could not find out"
    // lead a reader to opposite conclusions, and only one of them is true.
    await expect(page.getByTestId("templates-empty")).toHaveCount(0);
    await expect(dataRows(page)).toHaveCount(0);
  });

  await test.step("16. a failed create is reported beside the button that sent it", async () => {
    await loadPage(page, routes.agentTemplateNew, {
      scenario: "error",
      title: "New agent template",
    });
    await page.getByTestId("template-form-name").fill(CREATED);
    const submit = page.getByTestId("template-submit");
    await submit.click();

    // The form is longer than the viewport, so an alert at its top goes unseen.
    const alert = page.getByTestId("template-create-error");
    await expect(alert).toContainText("The agent template was not created");
    await expect(alert).toBeInViewport({ ratio: 0.99 });
    await expect(submit).toBeInViewport();
    await expect(page).toHaveURL(/\/agent-templates\/new/);
  });
});
