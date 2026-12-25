import type { Page } from "@playwright/test";
import { test, expect } from "../../fixtures/test";
import { dataRows, loadPage, rowNamed, routes } from "../../helpers/app";
import { LIFECYCLE_TIMEOUT, optionNamed, selectOption } from "../../helpers/resource";

/** The egress gateway's catalog, beside the models and MCP servers of the cluster. */

test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

const yamlLines = (page: Page) => page.getByTestId("catalog-form-yaml").locator(".view-lines");

/** Replaces the editor's text at once, so nothing is completed on the way. One line only: Firefox repeats part of a text with more. */
async function writeYaml(page: Page, text: string) {
  await yamlLines(page).click();
  // Monaco reads the platform from the user agent, which is the Windows one of the test devices.
  await page.keyboard.press("Control+A");
  await page.keyboard.insertText(text);
  // The form gets the text a moment after the keyboard sends it.
  await expect(yamlLines(page)).toHaveText(text);
}

/** Replaces the editor's text with a pasted one, which can have several lines. */
async function pasteYaml(page: Page, text: string) {
  await page.evaluate((copied) => {
    const source = document.body.appendChild(document.createElement("textarea"));
    source.id = "paste-source";
    source.value = copied;
    source.select();
  }, text);
  // The browser's own shortcuts follow the machine's platform, unlike Monaco's.
  await page.keyboard.press("ControlOrMeta+C");
  await page.evaluate(() => document.getElementById("paste-source")?.remove());
  await yamlLines(page).click();
  await page.keyboard.press("Control+A");
  await page.keyboard.press("ControlOrMeta+V");
}

test("catalog: entries are listed, opened, written and deleted, and an agent template uses them", async ({ page }) => {
  await loadPage(page, routes.models);
  await page.getByRole("tab", { name: "Catalog" }).click();
  await expect(page).toHaveURL(/tab=catalog/);

  await test.step("each entry shows its provider, model and policies", async () => {
    await expect(dataRows(page)).toHaveCount(4);
    await expect(rowNamed(page, "gpt-5-2026-08-01")).toContainText("Authorization, Request headers");
    await expect(rowNamed(page, "claude-*")).toContainText("Config file");
    await expect(rowNamed(page, "smart")).toContainText("Virtual model");
  });

  await test.step("a search narrows the catalog only, and does not follow to the other tab", async () => {
    await page.getByRole("textbox", { name: "Search catalog models" }).fill("smart");
    await expect(page.getByTestId("catalog-summary")).toHaveText("1 of 4 models");
    await page.getByRole("tab", { name: "Model configurations" }).click();
    await expect(page.getByTestId("models-summary")).toHaveText("4 of 4 configurations");
    await page.getByRole("tab", { name: "Catalog" }).click();
  });

  await test.step("a virtual model leads to the models it routes to, wildcards included", async () => {
    await page.getByTestId("catalog-model-link-smart").click();
    const targets = page.getByTestId("catalog-model-targets");
    await expect(targets.locator("tbody tr").first()).toContainText("gpt-5");
    await targets.getByRole("link", { name: "claude-sonnet-5-6" }).click();
    await expect(page.getByTestId("catalog-entry-details")).toContainText("claude-*");
  });

  await test.step("the back link of a page opened directly leads to the catalog tab", async () => {
    await loadPage(page, "/catalog/models/gpt-5");
    await page.getByTestId("form-back-link").click();
    await expect(page).toHaveURL(/\/models\?tab=catalog$/);
  });

  await test.step("a name with a slash has a page, and a missing one says so", async () => {
    await loadPage(page, "/catalog/models/meta%2FLlama-4");
    await expect(page.getByTestId("catalog-entry-details")).toContainText("shared-vllm");
    await loadPage(page, "/catalog/models/gone");
    await expect(page.getByTestId("catalog-entry-not-found")).toContainText('"gone" is not in the catalog');
  });

  await test.step("an MCP server shows the servers behind it", async () => {
    await loadPage(page, `${routes.mcpServers}?tab=catalog`);
    await page.getByTestId("catalog-mcp-server-link-github").click();
    const servers = page.getByTestId("catalog-mcp-server-targets");
    await expect(servers).toContainText("https://api.githubcopilot.com/mcp/");
    await expect(servers).toContainText("github-search --read-only");
  });

  await test.step("an entry with a server in the gateway's file is not editable here", async () => {
    await expect(page.getByText("only be changed there")).toBeVisible();
    await expect(page.getByTestId("catalog-entry-edit")).toHaveCount(0);
    await page.goBack();
    await expect(page.getByTestId("row-actions-github")).toHaveCount(0);
  });

  await test.step("a new model starts from an example, and the schema flags a field it does not know", async () => {
    await loadPage(page, `${routes.models}?tab=catalog`);
    await page.getByTestId("catalog-models-new").click();
    await page.getByRole("menuitem", { name: "Catalog model" }).click();
    await page.getByTestId("catalog-form-name").fill("gemini-3");
    await expect(yamlLines(page)).toContainText("provider: openAI");
    await expect(page.getByTestId("catalog-form-hints")).toHaveCount(0);
    await pasteYaml(page, "provider: gemini\nvisibility: hidden");
    await expect(page.getByTestId("catalog-form-hints")).toContainText("Line 2:");
  });

  await test.step("the editor offers the schema's fields and their values", async () => {
    await writeYaml(page, "prov");
    await page.keyboard.press("Control+Space");
    await expect(page.locator(".suggest-widget")).toContainText("provider");
    await page.keyboard.press("Escape");
  });

  await test.step("broken YAML holds Create back, and a refusal of the gateway is shown", async () => {
    await writeYaml(page, "provider: ]");
    await expect(page.getByTestId("catalog-form-submit")).toHaveAttribute("aria-disabled", "true");
    await writeYaml(page, "params: {}");
    await page.getByTestId("catalog-form-submit").click();
    await expect(page.getByTestId("catalog-form-error")).toContainText("missing field");
  });

  await test.step("the model is created, edited and deleted", async () => {
    // A notice opens over the form's buttons, and stays while the mouse is on it.
    await page.addStyleTag({ content: "[data-rht-toaster] * { pointer-events: none !important; }" });
    await writeYaml(page, "provider: gemini");
    await page.getByTestId("catalog-form-submit").click();
    await page.waitForURL(/\/catalog\/models\/gemini-3$/);
    await expect(page.getByTestId("catalog-entry-details")).toContainText("Gemini");
    await page.getByTestId("catalog-entry-edit").click();
    await writeYaml(page, "provider: anthropic");
    await page.getByTestId("catalog-form-submit").click();
    await page.waitForURL(/\/catalog\/models\/gemini-3$/);
    await expect(page.getByTestId("catalog-entry-details")).toContainText("Anthropic");
    await page.getByTestId("delete-gemini-3").click();
    await page.getByRole("dialog").getByRole("button", { name: "Delete" }).click();
    await page.waitForURL(/\/models\?tab=catalog$/);
    await expect(page.getByTestId("catalog-summary")).toHaveText("4 of 4 models");
  });

  await test.step("leaving an edited entry asks first", async () => {
    await page.getByTestId("row-actions-smart").click();
    await page.getByTestId("row-edit-smart").click();
    await expect(yamlLines(page)).toContainText("failover:");
    await writeYaml(page, "routing: {}");
    await page.getByTestId("catalog-form-cancel").click();
    await page.getByTestId("catalog-form-discard-modal").getByRole("button", { name: "Discard" }).click();
    await page.waitForURL(/\/catalog\/models\/smart$/);
  });

  await test.step("a new template offers the catalog", async () => {
    await loadPage(page, "/agent-templates/new");
    await page.getByTestId("template-form-name").fill("catalog-user");
  });

  await test.step("a wildcard entry offers the full name typed", async () => {
    await page.getByTestId("template-form-model").click();
    await page.keyboard.type("claude-opus-5-6");
    await optionNamed(page, "claude-opus-5-6").click();
    await expect(page.getByTestId("template-form-model")).toContainText("claude-opus-5-6");
  });

  await test.step("an MCP server from the catalog is bound, and the template saves", async () => {
    await page.getByRole("button", { name: "Add an MCP server" }).click();
    await selectOption(page, "template-form-mcp-server-0", "github");
    await page.getByTestId("template-submit").click();
  });

  await test.step("the list links the model to its catalog page", async () => {
    // Not a fresh load: the mock backend's saved resources live in the page.
    await page.waitForURL(/\/agents\?.*tab=templates/);
    const model = page.getByTestId("template-model-catalog-user");
    await expect(model).toHaveText("claude-opus-5-6");
    await expect(model).toHaveAttribute("href", "/catalog/models/claude-opus-5-6");
  });

  await test.step("the template keeps both references", async () => {
    await page.getByTestId("template-link-catalog-user").click();
    await expect(page.getByTestId("template-form-model-link")).toHaveText("claude-opus-5-6");
    await expect(page.getByTestId("template-form-mcp-server-0")).toContainText("github");
  });

  await test.step("an empty catalog and one that cannot be read look different", async () => {
    await loadPage(page, `${routes.models}?tab=catalog`, { scenario: "empty" });
    await expect(page.getByText("The catalog has no models yet.")).toBeVisible();
    await loadPage(page, `${routes.models}?tab=catalog`, { scenario: "error" });
    await expect(page.getByTestId("catalog-error")).toBeVisible();
    await expect(page.getByText("The catalog has no models yet.")).toHaveCount(0);
  });
});
