import { test, expect } from "../../fixtures/test";
import { dataRows, loadPage, rowNamed, routes } from "../../helpers/app";
import { LIFECYCLE_TIMEOUT, optionNamed, selectOption } from "../../helpers/resource";

/** The egress gateway's catalog, beside the models and MCP servers of the cluster. */

test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

test("catalog: entries are listed and opened, and an agent template uses them", async ({ page }) => {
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
