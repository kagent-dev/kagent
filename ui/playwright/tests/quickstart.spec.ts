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

const item = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}`);
const status = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}-status`);
const createRow = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}-create`);
const rowCreateButtons = (page: Page) => page.locator("[data-testid^='quickstart-item-'][data-testid$='-create']");
/** A pickable row, itself a radio, on the Existing tab and on the New tab. */
const existingRadio = (page: Page, name: string) => page.getByTestId(`quickstart-existing-${name}`);
const newRadio = (page: Page, name: string) => page.getByTestId(`quickstart-item-${name}`);
const existingRows = (page: Page) => page.locator("[data-testid^='quickstart-existing-'][data-state]");
const toolbarHelp = (page: Page) => page.getByTestId("quickstart-toolbar-help");
const width = async (locator: ReturnType<Page["getByTestId"]>) => (await locator.boundingBox())?.width;
/** The Harness or Model step's Existing and New tabs. */
const tab = (page: Page, step: "harness" | "model", name: "Existing" | "New") =>
  page.getByTestId(`quickstart-${step}-tabs`).getByRole("tab", { name, exact: true });
/** The Harness step's New tab: Preset (the chart's harness) or Custom (the form). */
const harnessKind = (page: Page, name: "Preset" | "Custom") =>
  page.getByTestId("quickstart-harness-kind").getByRole("radio", { name, exact: true });
const pickHarnessKind = (page: Page, name: "Preset" | "Custom") =>
  page.getByTestId("quickstart-harness-kind").getByText(name, { exact: true }).click();
/** A step in the stepper that opens on click; later steps are not buttons. */
const stepButton = (page: Page, name: string) => page.getByTestId("quickstart-steps").getByRole("button", { name });

/** Back and Next, in page coordinates, so a scroll does not count as a move. */
const footerBoxes = (page: Page) =>
  Promise.all(["quickstart-previous", "quickstart-next"].map((id) =>
    page.getByTestId(id).evaluate((el) => {
      const box = el.getBoundingClientRect();
      return { x: box.x + window.scrollX, y: box.y + window.scrollY, width: box.width, height: box.height };
    })));

/** Create all sits on its own row above Back and Next, right-aligned, and comes first in tab order. */
async function expectCreateAboveFooter(page: Page, label: string) {
  const create = page.getByTestId("quickstart-create");
  await expect(create).toHaveText(label);
  const [createBox, nextBox] = [await create.boundingBox(), await page.getByTestId("quickstart-next").boundingBox()];
  expect(createBox!.y + createBox!.height).toBeLessThanOrEqual(nextBox!.y);
  expect(Math.round(createBox!.x + createBox!.width)).toBe(Math.round(nextBox!.x + nextBox!.width));
  expect(
    await create.evaluate(
      (el, other) => Boolean(el.compareDocumentPosition(other!) & Node.DOCUMENT_POSITION_FOLLOWING),
      await page.getByTestId("quickstart-previous").elementHandle(),
    ),
  ).toBe(true);
}

/** The Agents page reaches the Quickstart through its Create dialog. */
async function openFromCreate(page: Page) {
  await page.getByTestId("agents-create").click();
  // Its row has an icon, like the rows above it.
  await expect(page.getByTestId("agents-create-quickstart").locator("svg.lucide-rocket")).toBeVisible();
  await page.getByTestId("agents-create-quickstart").click();
  await expect(page.getByTestId("quickstart-step-harness")).toBeVisible();
}

test("quickstart: a fresh install gets example templates and agents, and lands on the agent", async ({ page }) => {
  await loadPage(page, "/agents/quickstart", { scenario: "fresh", title: "Quickstart" });

  await test.step("1. the chart renders no harness by default, so the step opens on New, on Preset, and creates it", async () => {
    await expect(page.getByTestId("quickstart-step-harness")).toBeVisible();
    await expect(page.getByTestId("quickstart-steps").locator(".ant-steps-item")).toHaveCount(5);
    // Nothing to pick yet: Existing shows but is disabled, and later steps can't be skipped to.
    await expect(tab(page, "harness", "New")).toHaveAttribute("aria-selected", "true");
    await expect(tab(page, "harness", "Existing")).toHaveAttribute("aria-disabled", "true");
    await expect(stepButton(page, "Model")).toHaveCount(0);
    // Preset offers only the chart's harness; Custom holds the form.
    await expect(harnessKind(page, "Preset")).toBeChecked();
    await expect(page.getByTestId("quickstart-preset-help")).toHaveText("Create the harness kagent ships with");
    await expect(item(page, "kagent-default")).toContainText("on the kagent-default worker pool");
    await expect(page.getByTestId("quickstart-new-harness-open")).toHaveCount(0);
    await pickHarnessKind(page, "Custom");
    await expect(harnessKind(page, "Custom")).toBeChecked();
    // One harness per step, so Custom has no group label, just a line above its button.
    await expect(toolbarHelp(page)).toHaveText("Create a new harness for the agents");
    await expect(item(page, "kagent-default")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-group-available")).toHaveCount(0);
    await pickHarnessKind(page, "Preset");
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "kagent-default")).toHaveText("Created");
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    // The created harness is the selected one.
    await expect(newRadio(page, "kagent-default")).toBeChecked();
    // The new harness doesn't move the reader off New and Preset.
    await expect(tab(page, "harness", "New")).toHaveAttribute("aria-selected", "true");
    await expect(harnessKind(page, "Preset")).toBeChecked();
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("1b. the Model step picks the chart's model, and only Next moves on", async () => {
    await expect(page.getByTestId("quickstart-step-model")).toBeVisible();
    await expect(tab(page, "model", "Existing")).toHaveAttribute("aria-selected", "true");
    await expect(existingRadio(page, "default-model-config")).toBeChecked();
    await expect(page.getByTestId("quickstart-model-form")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("2. with skills on, each specialist shows its skill and its own create button", async () => {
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
    await expect(createRow(page, "platform-helm")).toHaveText("Create");
    await expect(rowCreateButtons(page)).toHaveCount(6);
    // Next waits until at least one template exists, and says so.
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-next").hover({ force: true });
    await expect(page.getByRole("tooltip")).toHaveText("Create a template to continue.");
    await page.mouse.move(0, 0);
    await expectCreateAboveFooter(page, "Create all templates");
  });

  await test.step("2a. the kagent skill pill says it is built in, on hover and on keyboard focus", async () => {
    const skill = page.getByTestId("quickstart-item-platform-helm-skill");
    // The pill's own tooltip: the disabled Next button's can still be closing when the pointer moves here.
    const tip = page.getByRole("tooltip").filter({ hasText: "Built into kagent." });
    await skill.hover();
    await expect(tip).toHaveText("Built into kagent. The kagent-tools image ships this skill, so there's nothing to install.");
    await page.mouse.move(0, 0);
    await expect(tip).toBeHidden();
    await skill.focus();
    await expect(tip).toBeVisible();
    await skill.blur();
  });

  await test.step("2b. the info banner closes and leaves the templates alone", async () => {
    await page.getByTestId("quickstart-info-dismiss").click();
    await expect(page.getByTestId("quickstart-template-info")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create all templates");
  });

  await test.step("2c. a row's own button creates just that row, and a status of the same width takes its place", async () => {
    const buttonWidth = await width(createRow(page, "platform-kubernetes"));
    await createRow(page, "platform-kubernetes").click();
    await expect(status(page, "platform-kubernetes")).toHaveText("Created");
    await expect(createRow(page, "platform-kubernetes")).toHaveCount(0);
    expect(await width(status(page, "platform-kubernetes"))).toBe(buttonWidth);
    await expect(status(page, "platform-helm")).toHaveCount(0);
    // One template exists now, so the step can move on.
    await expect(page.getByTestId("quickstart-next")).toBeEnabled();
  });

  await test.step("2d. Details shows the template Create would make in disabled fields, with no sideways scroll", async () => {
    await page.getByTestId("quickstart-item-platform-helm-details").click();
    const details = page.getByTestId("quickstart-details-template");
    await expect(details.getByTestId("template-form-model")).toHaveClass(/ant-select-disabled/);
    await expect(details.getByTestId("template-form-model").locator(".ant-select-content")).toHaveAttribute("title", "kagent/default-model-config");
    await expect(details.getByTestId("template-form-description")).toBeDisabled();
    await expect(details.getByTestId("template-submit")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-details-unshown")).toHaveText("The prompt also pulls in text from kagent-builtin-prompts. This view doesn't show it.");
    // The long prompt line scrolls inside its field; the dialog itself never scrolls sideways.
    const prompt = details.getByTestId("template-form-prompt");
    await expect.poll(() => prompt.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
    // No element from the form up to the page overflows sideways, so only the prompt field scrolls.
    const overflowing = await details.evaluate((el) => {
      for (let node: Element | null = el; node; node = node.parentElement) {
        if (node.scrollWidth > node.clientWidth) return node.tagName;
      }
      return null;
    });
    expect(overflowing).toBeNull();
    await page.getByTestId("quickstart-details-close").click();
    await expect(details).toHaveCount(0);
  });

  await test.step("3. Create all creates every row left, the row buttons go, and Back and Next stay put", async () => {
    const before = await footerBoxes(page);
    await page.getByTestId("quickstart-create").click();
    for (const name of ["platform-kubernetes", "platform-helm", "platform-istio", "platform-argo-rollouts", "platform-kubescape", "platform-prometheus"]) {
      await expect(status(page, name)).toHaveText("Created");
    }
    await expect(rowCreateButtons(page)).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-failures")).toHaveCount(0);
    expect(await footerBoxes(page)).toEqual(before);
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
    await expect
      .poll(() => page.locator("[data-testid^='quickstart-item-'][data-state]").first().getAttribute("data-testid"))
      .toBe("quickstart-item-my-template");
    // A create clears the form.
    await page.getByTestId("quickstart-new-template-open").click();
    await expect(form.getByTestId("template-form-name")).toHaveValue("");
    await form.getByTestId("template-form-name").fill("discarded-template");
    await form.getByTestId("template-cancel").click();
    await expect(form).toBeHidden();
    // Browser Back asks first too, and Keep editing stays on the step with the draft.
    await page.goBack();
    await expect(page.getByTestId("quickstart-keep-editing")).toBeVisible();
    await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
    await expect(page).toHaveURL(/step=templates/);
    await page.getByTestId("quickstart-keep-editing").click();
    await expect(form.getByTestId("template-form-name")).toHaveValue("discarded-template");
    await form.getByTestId("template-cancel").click();
    await expect(form).toBeHidden();
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-discard").click();
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
  });

  await test.step("4. Back keeps what was done, and the stepper opens any step up to the furthest reached", async () => {
    await page.getByTestId("quickstart-previous").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await stepButton(page, "Harness").click();
    await expect(status(page, "kagent-default")).toHaveText("Created");
    // Going back leaves the later steps open up to Agents; Summary was never reached.
    for (const name of ["Model", "Templates", "Agents"]) await expect(stepButton(page, name)).toBeEnabled();
    await expect(stepButton(page, "Summary")).toHaveCount(0);
    await stepButton(page, "Model").click();
    await expect(page.getByTestId("quickstart-step-model")).toBeVisible();
    await expect(existingRadio(page, "default-model-config")).toBeChecked();
    await stepButton(page, "Agents").click();
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
    await stepButton(page, "Templates").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("5. the agents step offers the platform agent and one per template, each with its own button", async () => {
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
    await expect(createRow(page, "platform-agent")).toHaveText("Create");
    await expect(rowCreateButtons(page)).toHaveCount(7);
    await expectCreateAboveFooter(page, "Create all agents");
    await expect(item(page, "helm-agent")).toBeVisible();
    await expect(item(page, "kubescape-agent")).toBeVisible();
    await expect(item(page, "prometheus-agent")).toBeVisible();
    await createRow(page, "istio-agent").click();
    await expect(status(page, "istio-agent")).toHaveText("Created");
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
    await expect(status(page, "istio-agent")).toHaveText("Created");
  });

  await test.step("6. Next leads to the summary: each resource links to its page, and each agent can be opened or chatted with", async () => {
    await createRow(page, "platform-agent").click();
    await expect(status(page, "platform-agent")).toHaveText("Created");
    // The agents step has no chat buttons; they live on the summary.
    await expect(page.getByTestId("quickstart-done-platform-agent-chat")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-step-summary")).toBeVisible();
    await expect(page.getByTestId("quickstart-step-title")).toContainText("Summary of created resources");
    await expect(page.getByTestId("quickstart-next")).toHaveCount(0);
    for (const name of ["platform-agent", "istio-agent", "my-agent"]) {
      await expect(page.getByTestId(`quickstart-done-${name}-status`)).toHaveAttribute("data-revision-state", "ready");
      await expect(page.getByTestId(`quickstart-done-${name}-chat`)).toBeEnabled();
      await expect(page.getByTestId(`quickstart-done-${name}-chat`)).toHaveText("New conversation");
    }
    await expect(page.getByTestId("quickstart-done").locator("[data-testid^='quickstart-done-'][data-testid$='-open']")).toHaveCount(3);
    await expect(page.getByTestId("quickstart-summary-harness").getByRole("link", { name: "kagent-default" })).toHaveAttribute("href", "/harnesses/kagent/kagent-default");
    await expect(page.getByTestId("quickstart-summary-model").getByRole("link", { name: "default-model-config" })).toHaveAttribute("href", "/models/kagent/default-model-config");
    await expect(page.getByTestId("quickstart-summary-templates").getByRole("link", { name: "my-template" })).toHaveAttribute("href", "/agent-templates/kagent/my-template");
    await expect(page.getByTestId("quickstart-done-my-agent-link")).toHaveAttribute("href", "/agents/kagent/my-agent");
  });

  // The mock backend forgets what was created on reload, so only the ok test reloads.
  await test.step("6b. browser Back returns to the agents step, Forward to the summary, and a template link leads back to it", async () => {
    await page.goBack();
    await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
    await expect(status(page, "platform-agent")).toHaveText("Created");
    await page.goForward();
    await page.getByTestId("quickstart-summary-templates").getByRole("link", { name: "platform-helm" }).click();
    await expect(page).toHaveURL(/\/agent-templates\/kagent\/platform-helm$/);
    await page.goBack();
    await expect(page.getByTestId("quickstart-step-summary")).toBeVisible();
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
    await expect(rowCreateButtons(page)).toHaveCount(1);
    await expect(page.getByTestId("quickstart-create")).toHaveText("Create all templates");
    await page.getByTestId("quickstart-create").click();
    await expect(status(page, "platform-argo-rollouts")).toHaveText("Created");
    await clickNav(page, "agents", /\/agents$/);
  });

  await test.step("9. back in the wizard, everything made shows as already there", async () => {
    await openFromCreate(page);
    // A harness exists now, so the step opens on Existing with it picked, and New offers no Preset.
    await expect(existingRadio(page, "kagent-default")).toBeChecked();
    await tab(page, "harness", "New").click();
    await expect(toolbarHelp(page)).toBeVisible();
    await expect(page.getByTestId("quickstart-harness-kind")).toHaveCount(0);
    await expect(item(page, "kagent-default")).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-next").click();
    await expect(status(page, "platform-helm")).toHaveText("Already exists");
    // Every template was there on arrival, so there is nothing left to create.
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
  });

  await test.step("10. the summary lists the agent just made beside the ones already there", async () => {
    await page.getByTestId("quickstart-next").click();
    await expect(status(page, "platform-agent")).toHaveText("Already exists");
    await createRow(page, "helm-agent").click();
    await expect(status(page, "helm-agent")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-done-helm-agent-status")).toHaveAttribute("data-revision-state", "ready");
    await expect(page.getByTestId("quickstart-done-platform-agent")).toBeVisible();
    // New conversation is the main action, so the way out is a plain button.
    await expect(page.getByTestId("quickstart-close")).toHaveText("Return to the Agents list");
    await expect(page.getByTestId("quickstart-close")).not.toHaveClass(/ant-btn-primary/);
    await expect(page.getByTestId("quickstart-done-helm-agent-chat")).toHaveClass(/ant-btn-primary/);
    await page.getByTestId("quickstart-close").click();
    await expect(page).toHaveURL(/\/agents\?tab=agents$/);
    await expect(rowNamed(page, "helm-agent")).toHaveCount(1);
  });
});

test("quickstart: the picked harness and model reach every agent and template it creates", async ({ page }) => {
  await loadPage(page, "/agents/quickstart", { scenario: "ok", title: "Quickstart" });

  await test.step("0. with harnesses there, the Harness step opens on Existing with kagent-default picked; New has only Custom", async () => {
    await expect(page.getByTestId("quickstart-step-title")).toContainText("Choose a harness");
    await expect(tab(page, "harness", "Existing")).toHaveAttribute("aria-selected", "true");
    await expect(existingRadio(page, "kagent-default")).toBeChecked();
    await tab(page, "harness", "New").click();
    await expect(page.getByTestId("quickstart-harness-kind")).toHaveCount(0);
    await expect(toolbarHelp(page)).toHaveText("Create a new harness for the agents");
    await expect(item(page, "kagent-default")).toHaveCount(0);
  });

  await test.step("0b. a harness made in New is selected on both tabs; picking another moves the one selection", async () => {
    await page.getByTestId("quickstart-new-harness-open").click();
    const form = page.getByTestId("quickstart-new-harness");
    await expect(form.getByTestId("harness-namespace")).toHaveClass(/ant-select-disabled/);
    await form.getByTestId("harness-name").fill("my-harness");
    await form.getByTestId("harness-submit").click();
    await expect(form).toBeHidden();
    await expect(status(page, "my-harness")).toHaveText("Created");
    await expect(newRadio(page, "my-harness")).toBeChecked();
    await tab(page, "harness", "Existing").click();
    await expect(existingRadio(page, "my-harness")).toBeChecked();
    await expect(existingRadio(page, "kagent-default")).not.toBeChecked();
    await existingRadio(page, "codex-default").click();
    await expect(existingRadio(page, "codex-default")).toBeChecked();
    await expect(existingRadio(page, "my-harness")).not.toBeChecked();
    await tab(page, "harness", "New").click();
    await expect(newRadio(page, "my-harness")).not.toBeChecked();
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("1. New model opens the form in a modal; Cancel closes it and keeps the pick", async () => {
    await expect(existingRadio(page, "default-model-config")).toBeChecked();
    await tab(page, "model", "New").click();
    await expect(toolbarHelp(page)).toHaveText("Create a new model for the agents");
    await page.getByTestId("quickstart-new-model-open").click();
    await expect(page.getByTestId("quickstart-model-form")).toBeVisible();
    await expect(page.getByTestId("model-namespace")).toHaveClass(/ant-select-disabled/);
    await page.getByTestId("model-cancel").click();
    await expect(page.getByTestId("quickstart-model-form")).toBeHidden();
    await tab(page, "model", "Existing").click();
    await expect(existingRadio(page, "default-model-config")).toBeChecked();
  });

  await test.step("2. another model shows a note, since the existing template keeps its own", async () => {
    // The keyboard picks a row too.
    await existingRadio(page, "anthropic-model-config").press(" ");
    await expect(existingRadio(page, "anthropic-model-config")).toBeChecked();
    await expect(existingRadio(page, "default-model-config")).not.toBeChecked();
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
    await expect(existingRadio(page, "anthropic-model-config")).toBeChecked();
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
    await expect(template.getByTestId("template-form-model").locator(".ant-select-content")).toHaveAttribute("title", "kagent/default-model-config");
    await page.getByTestId("quickstart-details-close").click();
    await expect(template).toHaveCount(0);
  });

  await test.step("3. the templates it creates reference the picked model, and the agents the picked harness", async () => {
    // Templates already exist, so the step can be skipped with picks left uncreated.
    await expect(page.getByTestId("quickstart-next")).toBeEnabled();
    await createRow(page, "platform-helm").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await expect(item(page, "kubernetes-agent")).toContainText("on the codex-default harness");
    // A template that was skipped blocks its agent. The row, its pill's tooltip and its Details all say why, in the same words.
    const reason = "Create the platform-kubescape template first, in the Templates step.";
    await expect(page.getByTestId("quickstart-item-kubescape-agent-reason")).toHaveText(reason);
    await expect(createRow(page, "kubescape-agent")).toHaveCount(0);
    await status(page, "kubescape-agent").hover();
    await expect(page.getByRole("tooltip")).toHaveText(reason);
    await page.mouse.move(0, 0);
    await page.getByTestId("quickstart-item-kubescape-agent-details").click();
    await expect(page.getByTestId("quickstart-details-reason")).toContainText(reason);
    await page.getByTestId("quickstart-details-close").click();
    await expect(page.getByTestId("quickstart-details-reason")).toHaveCount(0);
    // Available agents come first, A to Z with the platform agent leading; the blocked one sits in its own group.
    const titles = (group: string) =>
      page.getByTestId(`quickstart-group-${group}`).locator("[data-state]").evaluateAll((rows) => rows.map((row) => row.getAttribute("data-testid")));
    await expect.poll(() => titles("available")).toEqual(expect.arrayContaining(["quickstart-item-platform-agent"]));
    await expect.poll(async () => (await titles("available"))[0]).toBe("quickstart-item-platform-agent");
    await expect.poll(async () => { const t = (await titles("available")).slice(1); return t.join() === [...t].sort((a, b) => (a ?? "").localeCompare(b ?? "")).join(); }).toBe(true);
    await expect.poll(() => titles("unavailable")).toContain("quickstart-item-kubescape-agent");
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

  await test.step("2. an empty install has no worker pool for the preset harness, and creates a model in the Model step", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "empty", title: "Quickstart" });
    // The preset names the chart's pool, which this cluster lacks, so it can't be created and Next waits.
    await expect(status(page, "kagent-default")).toHaveText("Not available");
    await expect(page.getByTestId("quickstart-item-kagent-default-reason")).toHaveText(
      "The kagent-default worker pool isn't in kagent. Create it, or use Custom.",
    );
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await loadPage(page, "/agents/quickstart?step=model", { scenario: "empty", title: "Quickstart" });
    // With no models the step opens on New, and Existing has nothing to offer.
    await expect(tab(page, "model", "New")).toHaveAttribute("aria-selected", "true");
    await expect(tab(page, "model", "Existing")).toHaveAttribute("aria-disabled", "true");
    await expect(page.getByTestId("quickstart-no-models")).toBeVisible();
    await expect(existingRows(page)).toHaveCount(0);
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
    await expect(newRadio(page, "quickstart-model")).toBeChecked();
    await tab(page, "model", "Existing").click();
    await expect(existingRadio(page, "quickstart-model")).toBeChecked();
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
    await expect(page.getByTestId("quickstart-enable-command")).toContainText("--set kagent-tools.enabled=true");
    await expect(page.getByTestId("quickstart-no-skills")).toContainText("examples.enabled and kagent-tools.enabled");
    await expect(item(page, "platform-helm")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await page.getByTestId("quickstart-next").hover({ force: true });
    await expect(page.getByRole("tooltip")).toContainText("examples.enabled and kagent-tools.enabled");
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
      .toContain("--set examples.enabled=true --set kagent-tools.enabled=true --set examples.platformAgent.enabled=false");
  });


  await test.step("3. a refused create names each failure; templates exist, so the step can still be skipped", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "denied", title: "Quickstart" });
    await page.getByTestId("quickstart-next").click();
    // A models list the caller may not read falls back to the chart's model rather than blocking.
    // The step opens on New with the form; Existing stays open and says why it lists nothing.
    await expect(tab(page, "model", "New")).toHaveAttribute("aria-selected", "true");
    await expect(page.getByTestId("quickstart-new-model-open")).toBeVisible();
    await expect(page.getByTestId("quickstart-no-models")).toHaveCount(0);
    await expect(page.getByTestId("quickstart-model-denied")).toBeHidden();
    await expect(tab(page, "model", "Existing")).not.toHaveAttribute("aria-disabled", "true");
    await tab(page, "model", "Existing").click();
    const existing = page.getByTestId("quickstart-model-tabs").getByRole("tabpanel", { name: "Existing" });
    await expect(existing.getByTestId("quickstart-model-denied")).toContainText("Your account can't list models in this cluster.");
    await expect(existing.getByTestId("quickstart-model-denied")).toContainText("default-model-config");
    await expect(existingRows(page)).toHaveCount(0);
    await page.getByTestId("quickstart-next").click();
    await page.getByTestId("quickstart-create").click();
    await expect(page.getByTestId("quickstart-denied")).toBeVisible();
    // A failed row offers its own retry, with the error under its description.
    await expect(item(page, "platform-helm")).toHaveAttribute("data-state", "failed");
    await expect(createRow(page, "platform-helm")).toHaveText("Retry");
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
});

test("quickstart: with skills off, a template of the reader's own still lets the Templates step move on", async ({ page }) => {
  await loadPage(page, "/agents?skills=off", { scenario: "ok", title: "Agents" });
  await page.getByRole("tab", { name: "Templates" }).click();
  await confirmDelete(page, "kagent/platform-kubernetes", { fromMenu: true });
  await expect(rowNamed(page, "platform-kubernetes")).toHaveCount(0);
  await openFromCreate(page);
  await page.getByTestId("quickstart-next").click();
  await page.getByTestId("quickstart-next").click();
  await expect(page.getByTestId("quickstart-no-skills")).toBeVisible();
  await expect(page.locator("[data-testid^='quickstart-item-'][data-state]")).toHaveCount(0);
  await expect(page.getByTestId("quickstart-next")).toBeEnabled();
  await page.getByTestId("quickstart-next").click();
  await expect(page.getByTestId("quickstart-step-agents")).toBeVisible();
});

test("quickstart: the failure summary counts only the last Create click", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?step=templates&fail=create:platform-istio,platform-helm", { scenario: "fresh", title: "Quickstart" });
  await createRow(page, "platform-kubernetes").click();
  await expect(status(page, "platform-kubernetes")).toHaveText("Created");
  await page.getByTestId("quickstart-create").click();
  await expect(item(page, "platform-helm")).toHaveAttribute("data-state", "failed");
  await expect(status(page, "platform-argo-rollouts")).toHaveText("Created");
  await expect(page.getByTestId("quickstart-failures")).toContainText("2 of 5 failed. The rest were created.");
});

test("quickstart: a failed model read is shown and holds the wizard on the Model step", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?fail=models", { scenario: "ok", title: "Quickstart" });
  await page.getByTestId("quickstart-next").click();
  await expect(page.getByTestId("quickstart-model-error")).toBeVisible();
  await expect(existingRows(page)).toHaveCount(0);
  await expect(page.getByTestId("quickstart-next")).toBeDisabled();
});

test("quickstart: with no templates, the Agents step sends the reader back to Templates", async ({ page }) => {
  await loadPage(page, "/agents/quickstart?step=agents", { scenario: "fresh", title: "Quickstart" });
  await expect(page.getByTestId("quickstart-no-templates")).toBeVisible();
  await expect(page.getByTestId("quickstart-toolbar")).toHaveCount(0);
  await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
  await page.getByTestId("quickstart-go-templates").click();
  await expect(page.getByTestId("quickstart-step-templates")).toBeVisible();
});

test("quickstart: the release's namespace, name and chart version from the chart reach the reads, the creates and the helm command", async ({ page }) => {
  // What the chart's kagent-ui ConfigMap passes for a release `rel` in `ops` whose resources go to `team-a`.
  // Merged into whatever the page's own settings script assigns, as the container would render it.
  await page.addInitScript(() => {
    const install = {
      INSTALL_NAMESPACE: "team-a",
      TOOL_SERVER: "rel-tool-server",
      RELEASE_NAME: "rel",
      RELEASE_NAMESPACE: "ops",
      CHART_VERSION: "1.2.3",
    };
    let settings: Record<string, string | undefined> = { ...install };
    Object.defineProperty(window, "environmentVariables", {
      configurable: true,
      get: () => settings,
      set: (value: Record<string, string | undefined>) => {
        settings = { ...value, ...install };
      },
    });
  });

  await test.step("1. team-a has no worker pool for the preset, so a custom harness and a model are made there", async () => {
    await loadPage(page, "/agents/quickstart", { scenario: "fresh", title: "Quickstart" });
    // The chart's kagent namespace has a pool and a model; team-a has neither.
    await expect(tab(page, "harness", "New")).toHaveAttribute("aria-selected", "true");
    await expect(status(page, "kagent-default")).toHaveText("Not available");
    await expect(page.getByTestId("quickstart-item-kagent-default-reason")).toHaveText(
      "The kagent-default worker pool isn't in team-a. Create it, or use Custom.",
    );
    await expect(page.getByTestId("quickstart-next")).toBeDisabled();
    await pickHarnessKind(page, "Custom");
    await page.getByTestId("quickstart-new-harness-open").click();
    const form = page.getByTestId("quickstart-new-harness");
    await expect(form.getByTestId("harness-namespace")).toContainText("team-a");
    await form.getByTestId("harness-name").fill("team-harness");
    await form.getByTestId("harness-worker-pool").click();
    await page.keyboard.type("team-pool");
    await page.keyboard.press("Enter");
    await expect(form.getByTestId("harness-worker-pool")).toContainText("team-pool");
    await form.getByTestId("harness-submit").click();
    await expect(form).toBeHidden();
    await expect(status(page, "team-harness")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await expect(tab(page, "model", "New")).toHaveAttribute("aria-selected", "true");
    await page.getByTestId("quickstart-new-model-open").click();
    await expect(page.getByTestId("model-namespace")).toContainText("team-a");
    await selectOption(page, "model-provider", "OpenAI");
    await page.getByTestId("model-model").locator("input").fill("gpt-4.1");
    await page.getByTestId("model-name").fill("team-model");
    await page.getByTestId("model-api-key").fill("sk-not-a-real-key");
    await page.getByTestId("model-submit").click();
    await expect(status(page, "team-model")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
  });

  await test.step("2. templates use the release's tool server, and agents land in the install namespace", async () => {
    await expect(page.getByTestId("quickstart-template-info")).toContainText("rel-tool-server");
    await createRow(page, "platform-helm").click();
    await expect(status(page, "platform-helm")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await createRow(page, "helm-agent").click();
    await expect(status(page, "helm-agent")).toHaveText("Created");
    await page.getByTestId("quickstart-next").click();
    await expect(page.getByTestId("quickstart-summary-harness").getByRole("link", { name: "team-harness" })).toHaveAttribute("href", "/harnesses/team-a/team-harness");
    await expect(page.getByTestId("quickstart-summary-model").getByRole("link", { name: "team-model" })).toHaveAttribute("href", "/models/team-a/team-model");
    await expect(page.getByTestId("quickstart-summary-templates").getByRole("link", { name: "platform-helm" })).toHaveAttribute("href", "/agent-templates/team-a/platform-helm");
    await expect(page.getByTestId("quickstart-done-helm-agent-link")).toHaveAttribute("href", "/agents/team-a/helm-agent");
  });

  await test.step("3. with skills off, the command upgrades this release at its installed chart version", async () => {
    await loadPage(page, "/agents/quickstart?step=templates&skills=off", { scenario: "fresh", title: "Quickstart" });
    await expect(page.getByTestId("quickstart-enable-command")).toContainText(
      "helm upgrade rel oci://ghcr.io/kagent-dev/kagent/helm/kagent -n ops --version 1.2.3 --reuse-values",
    );
  });
});

test("quickstart: agents cannot be made until the harness exists", async ({ page }) => {
  // Straight to the Model step, so the Harness step is skipped.
  await loadPage(page, "/agents/quickstart?step=model", { scenario: "empty", title: "Quickstart" });

  await page.getByTestId("quickstart-new-model-open").click();
  await selectOption(page, "model-provider", "OpenAI");
  await page.getByTestId("model-model").locator("input").fill("gpt-4.1");
  await page.getByTestId("model-name").fill("quickstart-model");
  await page.getByTestId("model-api-key").fill("sk-not-a-real-key");
  await page.getByTestId("model-submit").click();
  await page.getByTestId("quickstart-next").click();

  await createRow(page, "platform-helm").click();
  await expect(status(page, "platform-helm")).toHaveText("Created");
  await page.getByTestId("quickstart-next").click();

  await expect(page.getByTestId("quickstart-no-harness")).toBeVisible();
  await expect(status(page, "platform-agent")).toHaveText("Not available");
  await expect(rowCreateButtons(page)).toHaveCount(0);
  await expect(page.getByTestId("quickstart-create")).toHaveCount(0);
});

test("quickstart: the chart ref, tools hint and docs link settings reach the command, the note and the links", async ({ page }) => {
  await page.addInitScript(() => {
    const quickstart = {
      CHART_REF: "oci://registry.example.com/charts/kagent",
      ENABLE_TOOLS_HINT: "false",
      DOCS_URL: "https://docs.example.com/kagent",
    };
    let settings: Record<string, string | undefined> = { ...quickstart };
    Object.defineProperty(window, "environmentVariables", {
      configurable: true,
      get: () => settings,
      set: (value: Record<string, string | undefined>) => {
        settings = { ...value, ...quickstart };
      },
    });
  });

  await loadPage(page, "/agents/quickstart?skills=off", { scenario: "fresh", title: "Quickstart" });
  await page.getByTestId("quickstart-create").click();
  await expect(status(page, "kagent-default")).toHaveText("Created");
  await page.getByTestId("quickstart-next").click();
  await page.getByTestId("quickstart-next").click();

  await expect(page.getByTestId("quickstart-enable-command")).toContainText(
    "helm upgrade kagent oci://registry.example.com/charts/kagent -n kagent --reuse-values --set examples.enabled=true --set examples.platformAgent.enabled=false",
  );
  await expect(page.getByTestId("quickstart-enable-command")).not.toContainText("kagent-tools.enabled");
  await expect(page.getByTestId("quickstart-tools-note")).toHaveText(
    "The example skills need the tool server. If it is off, add --set kagent-tools.enabled=true to turn it on. By default, that gives its service account cluster-admin. You can narrow it with kagent-tools.rbac.readOnly, kagent-tools.rbac.namespaces or global.watchNamespaces.",
  );
  await expect(page.getByTestId("quickstart-no-skills")).toContainText(
    "Turn on examples.enabled with this command. The skills also need the tool server. Then reload.",
  );
  await page.getByTestId("quickstart-next").hover({ force: true });
  await expect(page.getByRole("tooltip")).toContainText(
    "Needs built-in skills. Set examples.enabled and turn on the tool server (kagent-tools.enabled).",
  );
  await expect(page.getByTestId("quickstart-no-skills").getByRole("link", { name: "docs" })).toHaveAttribute(
    "href",
    "https://docs.example.com/kagent",
  );
  await expect(page.getByTestId("sidebar-docs")).toHaveAttribute("href", "https://docs.example.com/kagent");
});
