import { test, expect } from "../../fixtures/test";
import {
  dataRows,
  expectSettled,
  loadPage,
  rowNamed,
  routes,
} from "../../helpers/app";
import {
  LIFECYCLE_TIMEOUT,
  expectLoading,
  chooseFilter,
  clickRefresh,
  confirmDelete,
  dialog,
  expectRequired,
  rowAction,
  selectOption,
} from "../../helpers/resource";
import { operationCalls, rpc } from "../../helpers/mockCalls";

/**
 * Model configurations — the whole life of one, in a single journey.
 *
 * One test, because a video and a trace are recorded per *test* — see
 * `playwright/README.md` for the shape and the trade it makes.
 *
 * The fixture backend records writes (`src/mocks/state.ts`) so the reads afterwards
 * can contradict the form, which is what steps 6, 8 and 10 rely on. Three claims that
 * would otherwise each cost their own page load are steps here rather than files of
 * their own: the required-field marks (5), the refresh confirmation (3) and the
 * filter in the address (4).
 */

/** The four seeded configurations, which is what "nothing narrowed" has to mean. */
const SEEDED = [
  "default-model-config",
  "anthropic-model-config",
  "ollama-local",
  "bedrock-haiku",
];

/** The one this journey makes, reads, renames the model on, and removes. */
const CREATED = "browser-made-model";

/*
 * A lifecycle is longer than a journey, so it gets its own budget — see
 * `LIFECYCLE_TIMEOUT`. Set per file rather than across the suite, so the tight default
 * keeps doing its job everywhere else.
 */
test.describe.configure({ timeout: LIFECYCLE_TIMEOUT });

test("models: a configuration is created, read, changed and deleted", async ({
  page,
}) => {
  await test.step("1. a loading state precedes the data", async () => {
    await expectLoading(page, routes.models);
  });

  await test.step("2. every configuration is listed, with its ref taken apart", async () => {
    for (const name of SEEDED) {
      await expect(rowNamed(page, name), `"${name}" is missing`).toHaveCount(1);
    }
    await expect(dataRows(page)).toHaveCount(SEEDED.length);
    await expectSettled(page);

    // The API returns one `namespace/name` string; the list has to take it apart to
    // fill two columns, which is the part worth pinning.
    const openai = rowNamed(page, "default-model-config");
    await expect(openai).toContainText("kagent");
    await expect(openai).toContainText("OpenAI");
    await expect(openai).toContainText("gpt-4.1");

    const ollama = rowNamed(page, "ollama-local");
    await expect(ollama).toContainText("platform");
    await expect(ollama).toContainText("Ollama");
    // No API key secret on a local provider — the column shows a dash, not blank.
    await expect(ollama).toContainText("—");
  });

  await test.step("3. refreshing re-reads the list, and says that it did", async () => {
    /*
     * Back on `ok` first, and that is the point rather than housekeeping: the scenario
     * persists for the browsing session, so a refresh clicked while `slow` is still in
     * force waits 2.5 seconds per call before it can confirm anything — which reads as
     * a missing feature rather than a slow one. The prompts journey failed exactly that
     * way, on both engines, because its list fans out one call per namespace.
     */
    await loadPage(page, routes.models, { scenario: "ok", title: "Models" });
    await expectSettled(page);

    // Operations, not requests: under the substituted transport a working refresh
    // makes no HTTP request for `page.on("request")` to see.
    const before = await operationCalls(page, rpc.listModelConfigs);

    await clickRefresh(page);
    await expect
      .poll(() => operationCalls(page, rpc.listModelConfigs), { timeout: 10_000 })
      .toBeGreaterThan(before);

    await expectSettled(page);
    await expect(dataRows(page)).toHaveCount(SEEDED.length);
  });

  await test.step("4. narrowing the list is an address, so it survives a reload", async () => {
    await expect(page.getByTestId("models-filters-pills")).toHaveCount(0);

    await chooseFilter(page, "models-filters-filter-ns", "kagent");
    // The wiring, in one assertion: a page that rendered the bar and never passed the
    // selection to its own read would keep all four rows.
    await expect(dataRows(page)).toHaveCount(2);
    await expect(page).toHaveURL(/[?&]ns=kagent(&|$)/);

    await page.getByTestId("models-filters-search").fill("config");
    await expect(page).toHaveURL(/[?&]q=config(&|$)/);
    // Both writes survived each other. They landed in one tick once and the second
    // read the address as it was before the first, which put the cleared filter back.
    await expect(page).toHaveURL(/[?&]ns=kagent(&|$)/);

    // Sorting goes into the address too. Ascending is the default direction and is
    // deliberately not written, so the address carries a direction only where one was
    // chosen.
    await page.getByRole("columnheader", { name: "Name", exact: true }).click();
    await expect(page).toHaveURL(/sort=name/);
    await expect(page).not.toHaveURL(/dir=/);

    await page.reload();
    await expectSettled(page);
    // The controls, not just the parameters: a page that kept the URL and rendered the
    // unfiltered list would pass a URL-only assertion and be broken.
    await expect(page.getByTestId("models-filters-search")).toHaveValue("config");
    await expect(page.getByTestId("models-filters-pill-ns-kagent")).toBeVisible();
    await expect(dataRows(page)).toHaveCount(2);
    await expect(
      page.locator("th.ant-table-column-sort").filter({ hasText: "Name" }),
    ).toHaveCount(1);

    // And the same address typed fresh gives the same view, which is what a link is.
    // Opened cold rather than reloaded, so nothing in memory can be carrying the state.
    await page.goto("/models?mock=ok&q=config&ns=kagent&sort=namespace&dir=desc");
    await expectSettled(page);
    await expect(page.getByTestId("models-filters-search")).toHaveValue("config");
    await expect(page.getByTestId("models-filters-pill-ns-kagent")).toBeVisible();
    await expect(dataRows(page)).toHaveCount(2);
  });

  await test.step("5. the create form marks what it will not submit without", async () => {
    await loadPage(page, routes.models, { title: "Models" });
    await page.getByTestId("models-new").click();
    await page.waitForURL(/\/models\/new(\?|$)/);
    await expectSettled(page);

    /*
     * The mark and the gate are two separate statements about the same field: antd
     * draws the asterisk from `required` on a `Form.Item`, while `modelDraftIssues`
     * gates the submit in code. Nothing but this keeps them agreeing, and they had
     * already come apart — the API key was required to create with nothing on screen
     * saying so.
     *
     * Asserted as a pair, marked *and* unmarked: a test that only checked the marks
     * would pass on a form that marked every field.
     */
    await expectRequired(page, {
      marked: ["Provider", "Provider model", "Namespace", "Authentication", "API key"],
      unmarked: ["Display name"],
    });
    await expect(page.getByTestId("model-namespace")).toHaveClass(/ant-select/);

    // Create is held back; an empty required field is flagged once it is left.
    await expect(page.getByTestId("model-submit")).toHaveAttribute("aria-disabled", "true");
    await page.getByTestId("model-provider").getByRole("combobox").focus();
    await page.getByTestId("model-provider").getByRole("combobox").blur();
    await expect(page.locator(".ant-form-item-explain-error").getByText("Choose a provider.")).toBeVisible();

    // Refresh is an icon-only button, named by its label and its tooltip.
    const refresh = page.getByTestId("model-fetch");
    await expect(refresh).toHaveAccessibleName("Refresh models");
    await refresh.hover();
    await expect(page.getByRole("tooltip", { name: "Refresh models" })).toBeVisible();
    await refresh.click();
    await expect(page.getByTestId("model-provider")).toBeEnabled();
  });

  await test.step("6. a filled-in configuration is created and appears on the list", async () => {
    // The provider is picked by the name a reader sees, which is not the enum the
    // draft stores: `providerDisplayName` turns `AmazonBedrock` into "AWS Bedrock".
    await selectOption(page, "model-provider", "Anthropic");
    // The chosen provider keeps its logo beside its name.
    await expect(page.getByTestId("model-provider").getByTestId("provider-logo")).toBeVisible();
    await expect(page.getByTestId("model-provider")).toContainText("Anthropic");

    // The model is an AutoComplete, not a Select — the test id is on the wrapper and
    // the caret goes in the input inside it. Typed rather than picked, because the
    // field exists to accept a model the catalogue has not heard of.
    const model = page.getByTestId("model-model").locator("input");
    await model.fill("claude-sonnet-4");

    await page.getByTestId("model-name").fill(CREATED);
    // The namespace is half the ref, so a configuration created without one is
    // addressed as `/name` and never appears on the list — which is why the form
    // marks it required and why this step chooses one rather than leaving the
    // default.
    await selectOption(page, "model-namespace", "kagent");
    await page.getByTestId("model-api-key").fill("sk-not-a-real-key");

    // Headers are a compact two-column list: column titles once, no per-row title.
    await page.getByTestId("model-advanced").getByText("Advanced (headers, TLS)").click();
    await page.getByTestId("model-headers-add").click();
    const headers = page.getByTestId("model-headers");
    await expect(headers.getByRole("textbox", { name: "Header name 1" })).toBeFocused();
    await expect(headers.getByRole("textbox", { name: "Value 1" })).toHaveAttribute("placeholder", "Value");
    await expect(headers.getByText("Header 1", { exact: true })).toHaveCount(0);
    await headers.getByRole("textbox", { name: "Header name 1" }).fill("X-Team");
    await headers.getByRole("button", { name: "Remove header X-Team" }).click();
    await expect(headers.getByTestId("model-headers-row")).toHaveCount(0);

    await page.getByTestId("model-submit").click();
    await page.waitForURL(/\/models(\?|$)/, { timeout: 30_000 });

    // Read back off the list rather than from a toast or a closed form: those two
    // only prove the app believes it worked.
    const row = rowNamed(page, CREATED);
    await expect(row).toHaveCount(1, { timeout: 30_000 });
    await expect(row).toContainText("Anthropic");
    await expect(row).toContainText("claude-sonnet-4");
    await expect(dataRows(page)).toHaveCount(SEEDED.length + 1);
  });

  await test.step("7. the edit form opens on what was saved, not on a blank draft", async () => {
    await rowAction(page, `kagent/${CREATED}`, "edit");
    await page.waitForURL(new RegExp(`/models/kagent/${CREATED}/edit$`));
    await expectSettled(page);

    await expect(page.getByTestId("model-name")).toHaveValue(CREATED);
    /*
     * The identity and the provider are the ref and what the ref means, so an edit
     * changes neither: a configuration cannot be renamed, moved to another namespace,
     * or repointed at a different provider's model. Asserted here because it is the
     * boundary between "edit" and "make a new one", and a form that quietly allowed
     * it would write a resource nothing else in the cluster is pointing at.
     */
    await expect(page.getByTestId("model-name")).toBeDisabled();
    await expect(page.getByTestId("model-namespace")).toHaveClass(/ant-select-disabled/);
    await expect(page.getByTestId("model-model").locator("input")).toBeDisabled();

    /*
     * And the key is not asked for again, because the cluster already holds it. The
     * label says so in words; the mark has to agree, or the form is demanding a
     * credential in order to change anything else.
     *
     * The radio is clicked first because the field is not on screen until it is: a
     * key is write-only, so the configuration comes back carrying no credential to
     * seed the draft from, and the form opens on the mode that matches what it was
     * given rather than on the one it was created with.
     */
    await page
      .getByTestId("model-auth-type")
      .getByText("API key", { exact: true })
      .click();
    await expectRequired(page, {
      marked: ["Namespace"],
      unmarked: ["Display name"],
    });
  });

  await test.step("8. a change is saved, and the list shows it", async () => {
    // The credential moves from one the controller minted to a Secret the cluster
    // already holds — the one change on this form the list has a column for, which is
    // what makes the save checkable from outside the form.
    await page
      .getByTestId("model-auth-type")
      .getByText("Existing secret", { exact: true })
      .click();
    await page.getByTestId("model-api-key-secret").fill("kagent-anthropic");

    await page.getByTestId("model-submit").click();
    await page.waitForURL(/\/models(\?|$)/, { timeout: 30_000 });

    const row = rowNamed(page, CREATED);
    await expect(row).toContainText("kagent-anthropic", { timeout: 30_000 });
    // Changed, not duplicated — which a create dressed as an update would be.
    await expect(row).toHaveCount(1);
    await expect(dataRows(page)).toHaveCount(SEEDED.length + 1);
  });

  await test.step("8a. a row opens a read-only details page, and Edit opens the form", async () => {
    await page.getByTestId(`model-link-${CREATED}`).click();
    await page.waitForURL(new RegExp(`/models/kagent/${CREATED}$`));
    await expectSettled(page);

    const details = page.getByTestId("model-details");
    await expect(details).toContainText("claude-sonnet-4");
    await expect(page.getByTestId("model-detail-secret")).toHaveText("kagent-anthropic");
    // Nothing to type into, and no Save waiting.
    await expect(details.locator("input, textarea")).toHaveCount(0);
    await expect(page.getByTestId("model-submit")).toHaveCount(0);

    await page.getByTestId("model-edit").click();
    await page.waitForURL(new RegExp(`/models/kagent/${CREATED}/edit$`));
    await expect(page.getByTestId("model-name")).toHaveValue(CREATED);
    // Cancel returns to the details page it came from, not the list.
    await page.getByTestId("model-cancel").click();
    await page.waitForURL(new RegExp(`/models/kagent/${CREATED}$`));
    await expect(page.getByTestId("form-back-link")).toHaveText("Models");
    await page.getByTestId("form-back-link").click();
    await page.waitForURL(/\/models(\?|$)/);
    await expect(rowNamed(page, CREATED)).toHaveCount(1);
  });

  await test.step("8b. create from this opens the form filled from the row, under a new name", async () => {
    await rowAction(page, `kagent/${CREATED}`, "copy");
    await page.waitForURL(new RegExp(`/models/new\\?from=kagent%2F${CREATED}$`));
    await expect(page.getByTestId("model-name")).toHaveValue(`${CREATED}-copy`);
    await expect(page.getByTestId("model-api-key-secret")).toHaveValue("kagent-anthropic");
    await page.getByTestId("model-cancel").click();
    await page.waitForURL(/\/models(\?|$)/);
    await expect(rowNamed(page, CREATED)).toHaveCount(1);
  });

  await test.step("9. deleting asks first, and Cancel leaves it alone", async () => {
    await page.getByTestId(`row-actions-kagent/${CREATED}`).click();
    await page.getByTestId(`row-delete-kagent/${CREATED}`).click();
    const prompt = dialog(page);
    // The confirmation names the row. "Delete this model configuration?" is no help
    // in a table of five of them, and *which* is the one question the reader has.
    await expect(prompt).toContainText(CREATED);
    await prompt.getByRole("button", { name: "Cancel" }).click();
    await expect(rowNamed(page, CREATED)).toHaveCount(1);
    // Waited out rather than assumed gone: the dialog stays visible while it animates
    // away, and the next step's click would land on it.
    await expect(prompt).toHaveCount(0);
  });

  await test.step("10. confirming removes that row and leaves the rest", async () => {
    await confirmDelete(page, `kagent/${CREATED}`, { fromMenu: true });

    await expect(rowNamed(page, CREATED)).toHaveCount(0, { timeout: 30_000 });
    // "Gone" has to mean that one rather than the read: a list that failed to reload
    // is also a list the row is missing from.
    await expect(dataRows(page)).toHaveCount(SEEDED.length);
    await expect(rowNamed(page, "default-model-config")).toHaveCount(1);
  });

  await test.step("11. OpenAI's enum parameters are chosen from their values, and saved", async () => {
    const name = "responses-model";
    await loadPage(page, routes.modelNew, { title: "New model" });
    await selectOption(page, "model-provider", "OpenAI");
    await page.getByTestId("model-model").locator("input").fill("gpt-5");
    await page.getByTestId("model-name").fill(name);
    await selectOption(page, "model-namespace", "kagent");
    await page.getByTestId("model-api-key").fill("sk-not-a-real-key");

    await page.getByTestId("model-optional-params").getByText(/Optional parameters/).click();
    // Selects, because the CRD admits only these values and a typo would be refused.
    await expect(page.getByText("Codex requires responses.", { exact: false })).toBeVisible();
    await selectOption(page, "model-param-apiFormat", "responses");
    await selectOption(page, "model-param-reasoningEffort", "low");

    await page.getByTestId("model-submit").click();
    await page.waitForURL(/\/models(\?|$)/, { timeout: 30_000 });
    await rowAction(page, `kagent/${name}`, "edit");
    await page.waitForURL(new RegExp(`/models/kagent/${name}/edit$`));
    await expectSettled(page);

    await page.getByTestId("model-optional-params").getByText(/Optional parameters/).click();
    await expect(page.getByTestId("model-param-apiFormat")).toContainText("responses");
    await expect(page.getByTestId("model-param-reasoningEffort")).toContainText("low");
  });

  await test.step("12. an empty result says so instead of showing a bare table", async () => {
    await loadPage(page, routes.models, { scenario: "empty", title: "Models" });
    await expect(page.getByText("No model configurations yet.")).toBeVisible();
    await expect(dataRows(page)).toHaveCount(0);
  });

  await test.step("13. a failed load is reported, not disguised as an empty list", async () => {
    await loadPage(page, routes.models, { scenario: "error", title: "Models" });

    const alert = page.getByTestId("models-error");
    await expect(alert).toBeVisible();
    await expect(alert).toContainText("Could not load model configurations");
    // The backend's own account of the failure reaches the reader rather than a
    // generic message, and it names the call that failed — which an HTTP status never
    // did. Asserted as that property rather than as a literal status: a gRPC error is
    // an HTTP 200, so there is no status to report.
    await expect(alert).toContainText("asked to fail");
    await expect(alert).toContainText("ModelService/ListModelConfigs");

    // The distinction this step exists for: "there are none" and "we could not find
    // out" lead a reader to opposite conclusions, and only one of them is true.
    await expect(page.getByText("No model configurations yet.")).toHaveCount(0);
    await expect(dataRows(page)).toHaveCount(0);
  });

  await test.step("14. retrying asks the backend again, and it recovers", async () => {
    const before = await operationCalls(page, rpc.listModelConfigs);

    await page.getByRole("button", { name: "Try again" }).click();
    await expect
      .poll(() => operationCalls(page, rpc.listModelConfigs), { timeout: 10_000 })
      .toBeGreaterThan(before);
    // Still failing, so the message stays put rather than flickering away.
    await expect(page.getByTestId("models-error")).toBeVisible();

    // A failure that cannot clear is indistinguishable from a broken page, so the
    // recovery is as much a part of the contract as the message.
    await loadPage(page, routes.models, { scenario: "ok", title: "Models" });
    await expect(page.getByTestId("models-error")).toHaveCount(0);
    await expect(rowNamed(page, "default-model-config")).toHaveCount(1);
  });
});
