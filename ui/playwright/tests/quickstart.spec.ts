import { expect, test } from "../fixtures/test";
import { loadPage, rowNamed } from "../helpers/app";
import { clickNav } from "../helpers/nav";
import { confirmDelete, LIFECYCLE_TIMEOUT, selectOption } from "../helpers/resource";
import type { Page } from "@playwright/test";

/**
 * The Quickstart wizard creates the chart's example harness, templates and agents. The
 * mock backend records each create, so the lists afterwards can contradict the wizard.
 */
test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

/** Monaco loads the bash grammar on demand; leaving the page mid-load logs an uncaught import error in Firefox. */
async function waitForCommandBlock(page: Page) {
  // A token with its own colour class means the grammar has loaded and highlighted the command.
  await expect(page.getByTestId("quickstart-no-skills").locator(".monaco-editor .view-line [class*='mtk']:not(.mtk1)").first()).toBeVisible();
}

const item = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}`);
const status = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}-status`);
const pickedModel = (page: Page) => page.getByTestId("quickstart-model-select").locator(".ant-select-content");
const selectedCount = (page: Page) => page.getByTestId("quickstart-selected-count");

/** The Agents page reaches the Quickstart through its Create dialog. */
async function openFromCreate(page: Page) {
  await page.getByTestId("agents-create").click();
  await page.getByTestId("agents-create-quickstart").click();
  await expect(page.getByTestId("quickstart-step-harness")).toBeVisible();
}

test("quickstart: a fresh install gets example templates and agents, and lands on the agent", async ({ page }) => {
  await loadPage(page, "/agents/quickstart", { scenario: "fresh", title: "Quickstart" });

  await test.step("1. the chart renders no harness by default, so the step creates it", async () => {
    await expect(page.getByTestId("quickstart-step-harness")).toBeVisible();
    await expect(item(page, "kagent-default").getByRole("checkbox")).toBeChecked();
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "kagent-default")).toHaveText("Created");
    // A made row stays ticked, and locked.
    await expect(item(page, "kagent-default").getByRole("checkbox")).toBeDisabled();
    await expect(item(page, "kagent-default").getByRole("checkbox")).toBeChecked();
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("1b. the Model step picks the chart's model, and only Next moves on", async () => {
    await expect(page.getByTestId("quickstart-step-model")).toBeVisible();
    await expect(pickedModel(page)).toHaveAttribute("title", "default-model-config");
    await expect(page.getByTestId("quickstart-model-form")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("2. with skills on, each specialist shows its skill and the picked ones are offered", async () => {
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
    await expect(page.getByTestId("quickstart-template-info")).toContainText("kagent-tool-server");
    await expect(page.getByTestId("quickstart-template-model")).toHaveText("default-model-config");
    // The info box defines a template in the order the header names its parts.
    await expect(page.getByTestId("quickstart-template-info")).toHaveText(/Model\..*Prompt\..*Tools\..*Skills\./s);
    await expect(page.getByTestId("quickstart-model-mismatch")).toHaveCount(0);
    await expect
      .poll(() => page.locator("[data-testid^='quickstart-item-'][data-state]").evaluateAll((els) => els.map((el) => el.getAttribute("data-testid"))))
      .toEqual(["argo-rollouts", "helm", "istio", "kubernetes", "kubescape", "prometheus"].map((name) => `quickstart-item-platform-${name}`));
    await expect(page.getByTestId("quickstart-no-skills")).toHaveCount(0);
    await expect(item(page, "platform-helm")).toContainText("helm-release-management");
    await expect(item(page, "platform-kubescape").getByRole("checkbox")).not.toBeChecked();
    // Next waits until the picked templates exist or are unpicked.
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 4 templates");
    await expect(selectedCount(page)).toHaveText("4 of 6 selected");
  });

  await test.step("2b. the info banner closes and leaves the templates alone", async () => {
    await page.getByTestId("quickstart-info-dismiss").click();
    await expect(page.getByTestId("quickstart-template-info")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 4 templates");
  });

  await test.step("2c. one box selects all, shows the count, then clears", async () => {
    const toggleAll = page.getByTestId("quickstart-select-all");
    await toggleAll.click();
    await expect(selectedCount(page)).toHaveText("6 of 6 selected");
    await toggleAll.click();
    await expect(selectedCount(page)).toHaveText("Select all");
    await expect(page.getByTestId("quickstart-create")).toBeDisabled();
    await toggleAll.click();
    await expect(selectedCount(page)).toHaveText("6 of 6 selected");
  });

  await test.step("2d. Details shows, read-only, the template Create would make", async () => {
    await page.getByTestId("quickstart-item-platform-helm-details").click();
    const details = page.getByTestId("quickstart-details-template");
    await expect(details.getByTestId("template-form-model-link")).toHaveText("kagent/default-model-config");
    await expect(details.getByTestId("template-submit")).toHaveCount(0);
    await page.getByTestId("quickstart-details-close").click();
    await expect(details).toHaveCount(0);
    await expect(selectedCount(page)).toHaveText("6 of 6 selected");
  });

  await test.step("3. creating them reports each one", async () => {
    await item(page, "platform-kubescape").click();
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 5 templates");
    await item(page, "platform-kubescape").click();
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 6 templates");
    await page.getByTestId("quickstart-create").click();
    for (const name of ["platform-kubernetes", "platform-helm", "platform-istio", "platform-argo-rollouts", "platform-kubescape", "platform-prometheus"]) {
      await expect(status(page, name)).toHaveText("Created");
    }
    await expect(page.getByTestId("quickstart-failures")).toHaveCount(0);
  });

  await test.step("3b. New agent template opens in a modal that keeps its draft; leaving asks first; Create lists it first", async () => {
    await page.getByTestId("quickstart-new-template-open").click();
    const form = page.getByTestId("quickstart-new-template");
    await expect(form.getByTestId("template-form-model").locator(".ant-select-content")).toHaveAttribute("title", "kagent/default-model-config");
    await expect(form.getByTestId("template-form-namespace")).toHaveClass(/ant-select-disabled/);
    await form.getByTestId("template-form-name").fill("my-template");
    await form.getByTestId("template-cancel").click();
    await expect(form).toBeHidden();
    await page.getByTestId("quickstart-new-template-open").click();
    await expect(form.getByTestId("template-form-name")).toHaveValue("my-template");
    await form.getByTestId("template-cancel").click();
    await expect(form).toBeHidden();
    // Next with a half-filled form asks; Keep editing stays on the step and reopens the form.
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-keep-editing").click();
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
    await expect(form.getByTestId("template-form-name")).toHaveValue("my-template");
    await form.getByTestId("template-submit").click();
    await expect(form).toBeHidden();
    await expect(status(page, "my-template")).toHaveText("Created");
    await expect(item(page, "my-template").getByRole("checkbox")).toBeChecked();
    await expect(item(page, "my-template").getByRole("checkbox")).toBeDisabled();
    await expect
      .poll(() => page.locator("[data-testid^='quickstart-item-'][data-state]").first().getAttribute("data-testid"))
      .toBe("quickstart-item-my-template");
    // A create clears the form.
    await page.getByTestId("quickstart-new-template-open").click();
    await expect(form.getByTestId("template-form-name")).toHaveValue("");
    await form.getByTestId("template-form-name").fill("discarded-template");
    await form.getByTestId("template-cancel").click();
    await expect(form).toBeHidden();
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-discard").click();
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
  });

  await test.step("4. Back keeps what was done, and Next returns", async () => {
    await page.getByTestId("quickstart-previous").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await page.getByTestId("quickstart-previous").click();
    await expect(pickedModel(page)).toHaveAttribute("title", "default-model-config");
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("5. the agents step offers the platform agent and one per template", async () => {
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
    // Only the platform agent starts picked; it calls the other templates as tools.
    await expect(item(page, "platform-agent").getByRole("checkbox")).toBeChecked();
    await expect(selectedCount(page)).toHaveText("1 of 7 selected");
    await expect(item(page, "helm-agent")).toBeVisible();
    await expect(item(page, "kubescape-agent")).toBeVisible();
    await expect(item(page, "prometheus-agent")).toBeVisible();
    await item(page, "istio-agent").click();
    await expect(item(page, "istio-agent").getByRole("checkbox")).toBeChecked();
  });

  await test.step("5b. Details shows, read-only, the agent Create would make", async () => {
    await page.getByTestId("quickstart-item-helm-agent-details").click();
    const details = page.getByTestId("quickstart-details-agent");
    await expect(details.getByTestId("agent-form-template-ref")).toHaveClass(/ant-select-disabled/);
    await expect(details.getByTestId("agent-form-template-ref").locator(".ant-select-content")).toHaveAttribute("title", "platform-helm");
    await expect(details.getByTestId("agent-form-harness-ref").locator(".ant-select-content")).toHaveAttribute("title", "kagent-default");
    await expect(details.getByTestId("agent-form-submit")).toHaveCount(0);
    await page.getByTestId("quickstart-details-close").click();
    await expect(details).toHaveCount(0);
  });

  await test.step("5c. New agent opens the agent form on a made template and the harness; Create closes it and lists the agent", async () => {
    await page.getByTestId("quickstart-new-agent-open").click();
    const form = page.getByTestId("quickstart-new-agent");
    await expect(form.getByTestId("agent-form-template-ref").locator(".ant-select-content")).toHaveAttribute("title", "platform-kubernetes");
    await expect(form.getByTestId("agent-form-harness-ref").locator(".ant-select-content")).toHaveAttribute("title", "kagent-default");
    await expect(form.getByTestId("agent-form-namespace")).toHaveClass(/ant-select-disabled/);
    await form.getByTestId("agent-form-name").fill("my-agent");
    await form.getByTestId("agent-form-submit").click();
    await expect(form).toBeHidden();
    await expect(status(page, "my-agent")).toHaveText("Created");
    // The picks made before the form opened are kept.
    await expect(item(page, "istio-agent").getByRole("checkbox")).toBeChecked();
  });

  await test.step("6. Create agents shows every agent with its status, a way to open or chat with each, and a summary", async () => {
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 2 agents");
    await page.getByTestId("quickstart-create").click();
    await expect(page.getByTestId("quickstart-step-done")).toBeVisible();
    for (const name of ["platform-agent", "istio-agent", "my-agent"]) {
      await expect(page.getByTestId(`quickstart-done-${name}-status`)).toHaveAttribute("data-revision-state", "ready");
      await expect(page.getByTestId(`quickstart-done-${name}-chat`)).toBeEnabled();
      await expect(page.getByTestId(`quickstart-done-${name}-chat`)).toHaveText("New conversation");
    }
    await expect(page.getByTestId("quickstart-done").locator("[data-testid^='quickstart-done-'][data-testid$='-open']")).toHaveCount(3);
    await expect(page.getByTestId("quickstart-summary-harness")).toContainText("kagent-default");
    await expect(page.getByTestId("quickstart-summary-model")).toContainText("default-model-config");
    await expect(page.getByTestId("quickstart-summary-templates")).toContainText("my-template");
    await expect(page.getByTestId("quickstart-summary-agents")).toContainText("my-agent");
  });

  // The mock backend forgets what was created on reload, so only the ok test reloads.
  await test.step("6b. browser Back returns to the list, and Forward to the finished view", async () => {
    await page.goBack();
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
    await expect(status(page, "platform-agent")).toHaveText("Created");
    await page.goForward();
    await page.getByTestId("quickstart-done-platform-agent-open").click();
    await expect(page).toHaveURL(/\/agents\/kagent\/platform-agent$/);
  });

  await test.step("7. the agents list holds what the wizard made", async () => {
    await clickNav(page, "agents", /\/agents$/);
    for (const name of ["platform-agent", "istio-agent", "my-agent"]) {
      await expect(rowNamed(page, name), `${name} is missing`).toHaveCount(1);
    }
    await expect(page.getByTestId("agents-table").locator("tbody tr.ant-table-row")).toHaveCount(3);
  });

  await test.step("8. the templates list holds the specialists, the platform template and the one made in the form", async () => {
    await page.getByRole("tab", { name: "Templates" }).click();
    for (const name of ["platform-agent", "platform-kubernetes", "platform-helm", "platform-istio", "platform-argo-rollouts", "platform-kubescape", "platform-prometheus", "my-template"]) {
      await expect(rowNamed(page, name), `${name} is missing`).toHaveCount(1);
    }
    await expect(page.getByTestId("templates-table").locator("tbody tr.ant-table-row")).toHaveCount(8);
  });

  await test.step("8b. deleting a template brings the Create button back on the next visit", async () => {
    await confirmDelete(page, "kagent/platform-argo-rollouts", { fromMenu: true });
    await expect(rowNamed(page, "platform-argo-rollouts")).toHaveCount(0);
    await openFromCreate(page);
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-next").click();
    await expect(item(page, "platform-argo-rollouts")).toHaveAttribute("data-state", "new");
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create 1 template");
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "platform-argo-rollouts")).toHaveText("Created");
    await clickNav(page, "agents", /\/agents$/);
  });

  await test.step("9. back in the wizard, everything made shows as already there", async () => {
    await openFromCreate(page);
    await expect(status(page, "kagent-default")).toHaveText("Already exists");
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-next").click();
    await expect(status(page, "platform-helm")).toHaveText("Already exists");
    // Every template was there on arrival, so there is nothing left to create.
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
  });

  await test.step("10. Create agent lists the agent it just made beside the ones already there", async () => {
    await page.getByTestId("quickstart-next").click();
    await expect(status(page, "platform-agent")).toHaveText("Already exists");
    await item(page, "helm-agent").click();
    await page.getByTestId("quickstart-create").click();
    await expect(page.getByTestId("quickstart-done-helm-agent-status")).toHaveAttribute("data-revision-state", "ready");
    await expect(page.getByTestId("quickstart-done-platform-agent")).toBeVisible();
    await expect(page.getByTestId("quickstart-close")).toHaveText("Close Quickstart");
    await page.getByTestId("quickstart-close").click();
    await expect(page).toHaveURL(/\/agents\?tab=agents$/);
    await expect(rowNamed(page, "helm-agent")).toHaveCount(1);
  });
});

test("quickstart: the picked harness and model reach every agent and template it creates", async ({ page }) => {
  await loadPage(page, "/agents/quickstart", { scenario: "ok", title: "Quickstart" });

  await test.step("0. with other harnesses there, the Harness step picks one; kagent-default exists, so there is no create option", async () => {
    await expect(page.getByTestId("quickstart-step-title")).toContainText("Choose a harness");
    await expect(page.getByTestId("quickstart-harness-mode")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-harness-select").locator(".ant-select-content")).toHaveAttribute("title", "kagent-default");
  });

  await test.step("0b. New harness creates one in a modal, lists it and picks it", async () => {
    await page.getByTestId("quickstart-new-harness-open").click();
    const form = page.getByTestId("quickstart-new-harness");
    await expect(form.getByTestId("harness-namespace")).toHaveClass(/ant-select-disabled/);
    await form.getByTestId("harness-name").fill("my-harness");
    await form.getByTestId("harness-submit").click();
    await expect(form).toBeHidden();
    await expect(status(page, "my-harness")).toHaveText("Created");
    await expect(page.getByTestId("quickstart-harness-select").locator(".ant-select-content")).toHaveAttribute("title", "my-harness");
    await selectOption(page, "quickstart-harness-select", "codex-default");
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("1. New model opens the form in a modal; Cancel closes it and keeps the pick", async () => {
    await expect(pickedModel(page)).toHaveAttribute("title", "default-model-config");
    await page.getByTestId("quickstart-new-model-open").click();
    await expect(page.getByTestId("quickstart-model-form")).toBeVisible();
    await expect(page.getByTestId("model-namespace")).toHaveClass(/ant-select-disabled/);
    await page.getByTestId("model-cancel").click();
    await expect(page.getByTestId("quickstart-model-form")).toBeHidden();
    await expect(pickedModel(page)).toHaveAttribute("title", "default-model-config");
  });

  await test.step("2. another model shows a note, since the existing template keeps its own", async () => {
    await selectOption(page, "quickstart-model-select", "anthropic-model-config");
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-template-model")).toHaveText("anthropic-model-config");
    await expect(page.getByTestId("quickstart-model-mismatch")).toBeVisible();
    await expect(status(page, "platform-kubernetes")).toHaveText("Already exists");
  });

  await test.step("2b. reload keeps the step and model, and browser Back returns to the Model step", async () => {
    await page.reload();
    await expect(page.getByTestId("quickstart-template-model")).toHaveText("anthropic-model-config");
    await page.goBack();
    await expect(page.getByTestId("quickstart-step-model")).toBeVisible();
    await expect(pickedModel(page)).toHaveAttribute("title", "anthropic-model-config");
    await page.goForward();
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
  });

  await test.step("2c. the MCP Servers link leaves the wizard, and browser Back resumes the same step", async () => {
    await page.getByTestId("quickstart-mcp-link").click();
    await expect(page).toHaveURL(/\/mcp-servers$/);
    await page.goBack();
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
    await expect(page.getByTestId("quickstart-template-model")).toHaveText("anthropic-model-config");
  });

  await test.step("2d. an existing template's Details shows it as it is", async () => {
    await page.getByTestId("quickstart-item-platform-kubernetes-details").click();
    const template = page.getByTestId("quickstart-details-template");
    await expect(template.getByTestId("template-form-model-link")).toHaveText("kagent/default-model-config");
    await page.getByTestId("quickstart-details-close").click();
    await expect(template).toHaveCount(0);
  });

  await test.step("3. the templates it creates reference the picked model, and the agents the picked harness", async () => {
    // Templates already exist, so the step can be skipped with picks left uncreated.
    await expect(page.getByTestId("quickstart-next")).toBeEnabled();
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await expect(item(page, "kubernetes-agent")).toContainText("on the codex-default harness");
    // A template that was skipped blocks its agent, and the row says why.
    await expect(page.getByTestId("quickstart-item-kubescape-agent-reason")).toContainText("Needs the platform-kubescape template");
    // Available agents come first, A to Z with the platform agent leading; the blocked one sits in its own group.
    const titles = (group: string) =>
      page.getByTestId(`quickstart-group-${group}`).locator("[data-state]").evaluateAll((rows) => rows.map((row) => row.getAttribute("data-testid")));
    await expect.poll(() => titles("available")).toEqual(expect.arrayContaining(["quickstart-item-platform-agent"]));
    await expect.poll(async () => (await titles("available"))[0]).toBe("quickstart-item-platform-agent");
    await expect.poll(async () => (await titles("available")).slice(1)).toEqual(
      (await titles("available")).slice(1).slice().sort((a, b) => (a ?? "").localeCompare(b ?? "")),
    );
    await expect.poll(() => titles("unavailable")).toContain("quickstart-item-kubescape-agent");
    await expect(item(page, "kubescape-agent").getByRole("checkbox")).toBeDisabled();
    await page.getByTestId("quickstart-item-kubernetes-agent-details").click();
    const agent = page.getByTestId("quickstart-details-agent");
    await expect(agent.getByTestId("agent-form-harness-ref").locator(".ant-select-content")).toHaveAttribute("title", "codex-default");
    await page.getByTestId("quickstart-details-close").click();
    await clickNav(page, "agents", /\/agents$/);
    await page.getByRole("tab", { name: "Templates" }).click();
    await expect(rowNamed(page, "platform-helm")).toContainText("kagent/anthropic-model-config");
    await expect(rowNamed(page, "platform-kubernetes")).toContainText("kagent/default-model-config");
  });
});

test("quickstart: skills show where attached, and what cannot be created is said", async ({ page }) => {
  await test.step("1. with skills on, each template shows the skill it brings", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "ok", title: "Quickstart" });
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-next").click();
    await expect(item(page, "platform-helm")).toContainText("helm-release-management");
    await expect(page.getByTestId("quickstart-no-skills")).toHaveCount(0);
  });

  await test.step("2. an empty install creates the harness, then a model in the Model step", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "empty", title: "Quickstart" });
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "kagent-default")).toHaveText("Created");
    // Once the harness exists, its Create button goes.
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-no-models")).toBeVisible();
    await expect(page.getByTestId("quickstart-model-select")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-next").hover({ force: true });
    await expect(page.getByRole("tooltip")).toContainText("Pick or create a model first.");

    await page.getByTestId("quickstart-new-model-open").click();
    await selectOption(page, "model-provider", "OpenAI");
    await page.getByTestId("model-model").locator("input").fill("gpt-4.1");
    await page.getByTestId("model-name").fill("quickstart-model");
    await page.getByTestId("model-api-key").fill("sk-not-a-real-key");
    await page.getByTestId("model-submit").click();
    await expect(page.getByTestId("quickstart-model-form")).toBeHidden();
    await expect(status(page, "quickstart-model")).toHaveText("Created");
    await expect(pickedModel(page)).toHaveAttribute("title", "quickstart-model");
    await expect(page.getByTestId("quickstart-next")).toBeEnabled();

    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-template-model")).toHaveText("quickstart-model");
    await expect(item(page, "platform-helm")).toHaveAttribute("data-state", "new");
    await expect(page.getByTestId("quickstart-create")).toBeEnabled();
  });

  await test.step("2b. with skills off, there is no Create button and Next says why", async () => {
    await loadPage(page, "/agents/quickstart?skills=off", { scenario: "fresh", title: "Quickstart" });
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "kagent-default")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-enable-command")).toContainText("--set examples.platformAgent.enabled=false");
    await expect(item(page, "platform-helm")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-next").hover({ force: true });
    await expect(page.getByRole("tooltip")).toContainText("examples.enabled");
    // The banner has no close button, and the command copies.
    await expect(page.getByTestId("quickstart-no-skills").getByRole("button", { name: "Dismiss" })).toHaveCount(0);
    // Firefox can't grant clipboard reads, so record what the page writes instead.
    await page.evaluate(() => {
      Object.defineProperty(navigator.clipboard, "writeText", {
        configurable: true,
        value: async (text: string) => {
          (window as unknown as { copiedText?: string }).copiedText = text;
        },
      });
    });
    await page.getByTestId("quickstart-enable-command-copy").click();
    await expect
      .poll(() => page.evaluate(() => (window as unknown as { copiedText?: string }).copiedText))
      .toContain("--set examples.enabled=true --set examples.platformAgent.enabled=false");
    await waitForCommandBlock(page);
  });


  await test.step("3. a refused create names each failure; templates exist, so the step can still be skipped", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "denied", title: "Quickstart" });
    await page.getByTestId("quickstart-next").click();
    // A models list the caller may not read falls back to the chart's model rather than blocking.
    await expect(page.getByTestId("quickstart-model-denied")).toContainText("default-model-config");
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-create").click();
    await expect(page.getByTestId("quickstart-denied")).toBeVisible();
    await expect(status(page, "platform-helm")).toHaveText("Could not create");
    await expect(page.getByTestId("quickstart-item-platform-helm-error")).toContainText("Not authorized");
    await expect(page.getByTestId("quickstart-create")).toHaveText("Retry failed");
    await expect(page.getByTestId("quickstart-next")).toBeEnabled();
  });

  await test.step("4. a failed read shows the error, not an empty wizard", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "error", title: "Quickstart" });
    await expect(page.getByTestId("quickstart-error")).toBeVisible();
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-step-harness")).toHaveCount(0);
  });
});

test("quickstart: with skills off, only templates that already exist are listed", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?skills=off", { scenario: "ok", title: "Quickstart" });
  await page.getByTestId("quickstart-next").click();
  await page.getByTestId("quickstart-next").click();
  await expect(status(page, "platform-kubernetes")).toHaveText("Already exists");
  await expect(item(page, "platform-helm")).toHaveCount(0);
  await expect(page.getByTestId("quickstart-next")).toBeEnabled();
  await waitForCommandBlock(page);
});

test("quickstart: a failed model read is shown and holds the wizard on the Model step", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?fail=models", { scenario: "ok", title: "Quickstart" });
  await page.getByTestId("quickstart-next").click();
  await expect(page.getByTestId("quickstart-model-error")).toBeVisible();
  await expect(page.getByTestId("quickstart-model-select")).toHaveCount(0);
  await expect(page.getByTestId("quickstart-next")).toBeDisabled();
});

test("quickstart: with no templates, the Agents step sends the reader back to Templates", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?step=agents", { scenario: "fresh", title: "Quickstart" });
  await expect(page.getByTestId("quickstart-no-templates")).toBeVisible();
  await expect(page.getByTestId("quickstart-selection-bar")).toHaveCount(0);
  await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
  await page.getByTestId("quickstart-go-templates").click();
  await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
});

test("quickstart: agents cannot be made until the harness exists", async ({ page }) => {
  await loadPage(page, "/agents/quickstart", { scenario: "empty", title: "Quickstart" });
  await item(page, "kagent-default").getByRole("checkbox").uncheck();
  await page.getByTestId("quickstart-next").click();

  await page.getByTestId("quickstart-new-model-open").click();
  await selectOption(page, "model-provider", "OpenAI");
  await page.getByTestId("model-model").locator("input").fill("gpt-4.1");
  await page.getByTestId("model-name").fill("quickstart-model");
  await page.getByTestId("model-api-key").fill("sk-not-a-real-key");
  await page.getByTestId("model-submit").click();
  await page.getByTestId("quickstart-next").click();

  await page.getByTestId("quickstart-create").click();
  await expect(status(page, "platform-helm")).toHaveText("Created");
  await page.getByTestId("quickstart-next").click();

  await expect(page.getByTestId("quickstart-no-harness")).toBeVisible();
  await expect(page.getByTestId("quickstart-create")).toBeDisabled();
});
