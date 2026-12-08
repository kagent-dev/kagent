import { createElement } from "react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  applyExtensionBranding,
  applyExtensionFieldValues,
  buildSidebarSections,
  defineExtensionFormField,
  extensionAgentLinks,
  extensionAgentPageTabs,
  extensionBranding,
  extensionConversationPartRenderers,
  extensionFormFields,
  extensionNavItems,
  extensionNavOverrides,
  extensionProviderIcons,
  extensionShell,
  extensionRowActions,
  extensionTableColumns,
  initialExtensionFieldValues,
  activeKeyFor,
  activeSidebarKey,
  mergeExtensionNavOverrides,
  applyNavOverrides,
  isNavPathActive,
  installExtensionApi,
  installExtensionApis,
  readExtensionFieldValues,
  validateAppExtensions,
  validateExtensionConfig,
  validateExtensionFieldValues,
} from "./index";
import type { AppExtensionConfig } from "./index";
import { apiBaseUrl, clearApiExtensions, invoke } from "@/api";
// The two appliers are internal to the data layer — the HTTP client is their
// only production caller — so they come from the module rather than the barrel.
import {
  applyRequestTransforms,
  applyResponseTransforms,
} from "@/api/extensionPoints";
import type { ApiCallId, ApiRequestContext, ApiResponseContext } from "@/api";
import { coreNavItems } from "@/components/Structure/navItems";
import type { NavItem } from "@/components/Structure/navItems";
import { reservedRoutePaths } from "@/router/router";

// These capabilities — payload mapping, sidebar
// ordering and config validation — have no rendered surface of their own, so
// this is where they are checked.

const noopIcon = (() => null) as unknown as NavItem["icon"];

function coreItem(key: string, order: number, path = `/${key}`): NavItem {
  return { key, label: key, path, icon: noopIcon, order };
}

function extensionItem(key: string, order: number) {
  return { key, order, Component: () => null };
}

describe("installExtensionApi", () => {
  afterEach(() => clearApiExtensions());

  const requestContext = (
    call: ApiCallId,
    url = `${apiBaseUrl}/kagent.api.v1.ModelService/ListModelConfigs`,
  ): ApiRequestContext => ({ endpoint: call, method: "POST", url, headers: {} });

  const responseContext = (call: ApiCallId): ApiResponseContext => ({
    endpoint: call,
    status: 200,
    url: "/api/kagent.api.v1.ModelService/ListModelConfigs",
  });

  it("installs nothing and undoes cleanly when there is no extension", () => {
    const undo = installExtensionApi(undefined);
    expect(() => undo()).not.toThrow();
  });

  // The gRPC replacement for a path override: the extension answers the operation
  // itself, and `invoke` — which is the only way the client reaches an operation —
  // uses its implementation instead of the RPC.
  it("answers an operation from the extension's own implementation", async () => {
    installExtensionApi({
      operations: { "namespaces.list": async () => [{ name: "extension", status: "Active" }] },
    });

    await expect(invoke("namespaces.list", {})).resolves.toEqual([
      { name: "extension", status: "Active" },
    ]);
  });

  it("undoes an operation override", async () => {
    const undo = installExtensionApi({
      operations: { "namespaces.list": async () => [{ name: "extension", status: "Active" }] },
    });
    undo();

    // Back to the default implementation, so the point is only that the answer is no
    // longer the extension's.
    //
    // Asserted as "not the extension's answer" rather than as a rejection, because the
    // default implementation reaches the network: this spec used to require the call
    // to *fail*, which held only while nothing was listening on the dev API address.
    // With a port-forward up it succeeded and returned the cluster's real namespaces,
    // and the suite failed for a reason that had nothing to do with overrides.
    await expect(
      invoke("namespaces.list", {}).catch(() => "the default implementation failed"),
    ).resolves.not.toEqual([{ name: "extension", status: "Active" }]);
  });

  it("rewrites the base URL prefix of a request", async () => {
    installExtensionApi({ baseUrl: "https://example.test/v1/" });
    const result = await applyRequestTransforms(requestContext("models.list"));
    expect(result.url).toBe(
      "https://example.test/v1/kagent.api.v1.ModelService/ListModelConfigs",
    );
  });

  it("leaves a URL that is not under the app's base alone", async () => {
    installExtensionApi({ baseUrl: "https://example.test" });
    const result = await applyRequestTransforms(
      requestContext("models.list", "https://elsewhere.test/models"),
    );
    expect(result.url).toBe("https://elsewhere.test/models");
  });

  it("applies a per-call request transform only to its own call", async () => {
    installExtensionApi({
      transforms: {
        "models.list": {
          request: (context) => ({
            ...context,
            headers: { ...context.headers, "x-example": "1" },
          }),
        },
      },
    });

    const matched = await applyRequestTransforms(requestContext("models.list"));
    expect(matched.headers).toEqual({ "x-example": "1" });

    const other = await applyRequestTransforms(requestContext("namespaces.list"));
    expect(other.headers).toEqual({});
  });

  it("applies a global request hook to every call", async () => {
    installExtensionApi({
      request: (context) => ({
        ...context,
        headers: { ...context.headers, authorization: "Bearer t" },
      }),
    });

    for (const call of ["models.list", "namespaces.list"] as const) {
      const result = await applyRequestTransforms(requestContext(call, "/x"));
      expect(result.headers).toEqual({ authorization: "Bearer t" });
    }
  });

  // The hook's whole value is deciding on the strength of where the request is
  // finally going, so it has to run after the base URL has been rewritten. If it
  // ran first it would see the application's own URL and could not tell a call
  // bound for the extension's own backend from any other.
  it("runs the global hook after the base URL rewrite", async () => {
    let seen = "";
    installExtensionApi({
      baseUrl: "https://example.test/v1",
      request: (context) => {
        seen = context.url;
        return context;
      },
    });

    await applyRequestTransforms(requestContext("models.list"));
    expect(seen).toBe(
      "https://example.test/v1/kagent.api.v1.ModelService/ListModelConfigs",
    );
  });

  it("reshapes a response for its own call and no other", async () => {
    installExtensionApi({
      transforms: {
        "models.list": {
          response: (body) => (body as { items: unknown }).items,
        },
      },
    });

    expect(
      await applyResponseTransforms({ items: [1, 2] }, responseContext("models.list")),
    ).toEqual([1, 2]);
    // A different call's payload passes through untouched.
    expect(
      await applyResponseTransforms({ items: [1, 2] }, responseContext("namespaces.list")),
    ).toEqual({ items: [1, 2] });
  });
});

describe("buildSidebarSections", () => {
  const core = [coreItem("agents", 200), coreItem("models", 300)];

  it("groups consecutive core items into one run", () => {
    const sections = buildSidebarSections(core, []);
    expect(sections).toHaveLength(1);
    expect(sections[0].kind).toBe("core");
  });

  it("splits the core run so an extension item lands at its order", () => {
    const sections = buildSidebarSections(core, [extensionItem("example", 250)]);
    expect(sections.map((section) => section.kind)).toEqual([
      "core",
      "extension",
      "core",
    ]);
  });

  it("puts an extension item ordered before everything first", () => {
    const sections = buildSidebarSections(core, [extensionItem("example", 50)]);
    expect(sections.map((section) => section.kind)).toEqual(["extension", "core"]);
  });

  it("matches nav paths by prefix, except the root", () => {
    expect(isNavPathActive("/agents", "/agents/foo/conversation")).toBe(true);
    expect(isNavPathActive("/", "/agents")).toBe(false);
    expect(isNavPathActive("/", "/")).toBe(true);
  });
});

describe("active nav entry", () => {
  const item = (key: string, path: string, activePaths?: string[]): NavItem => ({
    key,
    label: key,
    path,
    activePaths,
    icon: (() => null) as unknown as NavItem["icon"],
    order: 0,
  });

  it("highlights Agents on template and harness pages, which live outside /agents", () => {
    for (const pathname of [
      "/agents",
      "/agent-templates/kagent/k8s",
      "/harnesses/new",
      "/harnesses/kagent/default/edit",
      // A page that does not exist yet, so a future harness page needs no nav change.
      "/harnesses/kagent/default",
    ]) {
      expect(activeKeyFor(pathname, coreNavItems), pathname).toEqual(["agents"]);
    }
    expect(activeKeyFor("/models", coreNavItems)).toEqual(["models"]);
  });

  it("prefers the longest prefix across paths and activePaths", () => {
    const items = [item("broad", "/x", ["/y"]), item("narrow", "/y/z")];
    expect(activeKeyFor("/y/z/1", items)).toEqual(["narrow"]);
    expect(activeKeyFor("/y/1", items)).toEqual(["broad"]);
    expect(activeKeyFor("/q", items)).toEqual([]);
  });

  it("appends an override's activePaths to the entry's own", () => {
    const [agents] = applyNavOverrides([item("agents", "/agents", ["/agent-templates"])], {
      agents: { activePaths: ["/builder"] },
    });
    expect(agents.activePaths).toEqual(["/agent-templates", "/builder"]);
  });

  it("keeps every extension's activePaths when overrides merge", () => {
    const merged = mergeExtensionNavOverrides([
      { agents: { activePaths: ["/builder"] } },
      { agents: { activePaths: ["/gallery"], label: "Bots" } },
    ]);
    expect(merged.agents).toEqual({ activePaths: ["/builder", "/gallery"], label: "Bots" });
  });

  it("highlights one entry across sections, extension items included", () => {
    const ext = { ...extensionItem("catalog", 250), path: "/harnesses/catalog" };
    const sections = buildSidebarSections(coreNavItems, [ext]);
    expect(sections.filter((s) => s.kind === "core").length).toBeGreaterThan(1);
    expect(activeSidebarKey("/harnesses/catalog/x", sections)).toBe("extension-catalog");
    expect(activeSidebarKey("/harnesses/new", sections)).toBe("agents");
    expect(activeSidebarKey("/models", sections)).toBe("models");
  });
});

describe("form field payload mapping", () => {
  // A field whose value lives somewhere quite unlike its own id, which is the
  // case the contract exists for.
  const tierField = defineExtensionFormField<string>({
    id: "tier",
    formId: "app_agents_agentNew_agentForm",
    Component: () => null,
    defaultValue: "standard",
    fromPayload: (payload) => {
      const metadata = payload.metadata as
        | { annotations?: Record<string, string> }
        | undefined;
      return metadata?.annotations?.["example/tier"] ?? "standard";
    },
    toPayload: (payload, value) => ({
      ...payload,
      metadata: { annotations: { "example/tier": value } },
    }),
    validate: (value) => (value === "" ? "Pick a tier" : undefined),
  });

  const fields = [tierField];

  it("seeds a blank form from the declared defaults", () => {
    expect(initialExtensionFieldValues(fields)).toEqual({ tier: "standard" });
  });

  it("writes the value into the extension's own payload shape", () => {
    const payload = applyExtensionFieldValues(fields, { kind: "Agent" }, {
      tier: "regulated",
    });
    expect(payload).toEqual({
      kind: "Agent",
      metadata: { annotations: { "example/tier": "regulated" } },
    });
  });

  it("round-trips a value back out of a payload", () => {
    const payload = applyExtensionFieldValues(fields, {}, { tier: "restricted" });
    expect(readExtensionFieldValues(fields, payload)).toEqual({
      tier: "restricted",
    });
  });

  it("reports validation messages by field id", () => {
    expect(validateExtensionFieldValues(fields, { tier: "" })).toEqual({
      tier: "Pick a tier",
    });
    expect(validateExtensionFieldValues(fields, { tier: "standard" })).toEqual({});
  });
});

describe("composing several installed extensions", () => {
  const noopComponent = () => null;

  function extension(
    id: string,
    parts: Partial<AppExtensionConfig> = {},
  ): AppExtensionConfig {
    return { id, name: id, ...parts };
  }

  /*
   * The rule the whole array rests on, stated once per capability below: additive
   * contributions all take effect in order, singular ones are merged with the later
   * entry winning. Anything that got this backwards would mean installing a second
   * extension silently switched off part of the first.
   */

  it("concatenates nav items from every extension and re-sorts them", () => {
    const items = extensionNavItems([
      extension("a", { navItems: [extensionItem("late", 400)] }),
      extension("b", { navItems: [extensionItem("early", 150)] }),
    ]);

    expect(items.map((item) => item.key)).toEqual(["early", "late"]);
  });

  it("concatenates agent page tabs from every extension and re-sorts them", () => {
    const tab = (key: string, order: number) => ({ key, order, label: key, Component: noopComponent });
    const tabs = extensionAgentPageTabs([
      extension("a", { agentPageTabs: [tab("late", 400)] }),
      extension("b", { agentPageTabs: [tab("early", 150)] }),
    ]);

    expect(tabs.map((item) => item.key)).toEqual(["early", "late"]);
  });

  it("concatenates form fields for the form they target", () => {
    const field = (id: string) =>
      defineExtensionFormField<string>({
        id,
        formId: "app_agents_agentNew_agentForm",
        Component: noopComponent,
        defaultValue: "",
        fromPayload: () => "",
        toPayload: (payload) => payload,
      });

    const fields = extensionFormFields(
      [
        extension("a", { formFields: [field("one")] }),
        extension("b", { formFields: [field("two")] }),
      ],
      "app_agents_agentNew_agentForm",
    );

    expect(fields.map((f) => f.id)).toEqual(["one", "two"]);
  });

  it("concatenates table columns for the table they target", () => {
    const column = (id: string) => ({
      id,
      tableId: "app_agents_agentsList_table" as const,
      title: id,
      render: () => null,
    });

    const columns = extensionTableColumns(
      [
        extension("a", { tableColumns: [column("region")] }),
        extension("b", { tableColumns: [column("cluster")] }),
      ],
      "app_agents_agentsList_table",
    );

    expect(columns.map((c) => c.id)).toEqual(["region", "cluster"]);
  });

  it("concatenates row actions for the menu they target", () => {
    const rowAction = (id: string, menuId: "app_agents_agentsList_rowMenu" | "app_agents_harnessesList_rowMenu") =>
      ({ id, menuId, label: id, onClick: () => {} });

    const actions = extensionRowActions(
      [
        extension("a", { rowActions: [rowAction("one", "app_agents_agentsList_rowMenu")] }),
        extension("b", { rowActions: [rowAction("other", "app_agents_harnessesList_rowMenu"), rowAction("two", "app_agents_agentsList_rowMenu")] }),
      ],
      "app_agents_agentsList_rowMenu",
    );

    expect(actions.map((a) => a.id)).toEqual(["one", "two"]);
  });

  it("merges shell regions, later extensions winning per region", () => {
    const firstHeader = noopComponent;
    const secondHeader = () => null;

    const shell = extensionShell([
      extension("a", { shell: { Header: firstHeader, Sidebar: noopComponent } }),
      extension("b", { shell: { Header: secondHeader } }),
    ]);

    expect(shell.Header).toBe(secondHeader);
    // The first extension still owns the region the second said nothing about.
    expect(shell.Sidebar).toBe(noopComponent);
  });

  it("merges branding field by field", () => {
    const branding = extensionBranding([
      extension("a", { branding: { appName: "First", AppIcon: noopComponent } }),
      extension("b", { branding: { appName: "Second" } }),
    ]);

    expect(branding.appName).toBe("Second");
    expect(branding.AppIcon).toBe(noopComponent);
  });

  it("merges agent links, so a partial redirect keeps the other links", () => {
    const conversation = () => "/conversation";
    const details = () => "/details";

    const links = extensionAgentLinks([
      extension("a", { agentLinks: { conversation, details } }),
      extension("b", { agentLinks: { details: () => "/other" } }),
    ]);

    expect(links.conversation).toBe(conversation);
    expect(links.details).not.toBe(details);
  });

  it("merges provider icons, later extensions replacing a shared key", () => {
    const icons = extensionProviderIcons([
      extension("a", { providerIcons: { OpenAI: noopComponent, Anthropic: noopComponent } }),
      extension("b", { providerIcons: { OpenAI: () => null } }),
    ]);

    expect(Object.keys(icons).sort()).toEqual(["Anthropic", "OpenAI"]);
    expect(icons.OpenAI).not.toBe(noopComponent);
  });

  it("merges conversation part renderers, later extensions replacing a shared key", () => {
    const later = () => null;
    const renderers = extensionConversationPartRenderers([
      extension("a", { conversationPartRenderers: { text: noopComponent, tool_call: noopComponent } }),
      extension("b", { conversationPartRenderers: { text: later } }),
    ]);

    expect(Object.keys(renderers).sort()).toEqual(["text", "tool_call"]);
    expect(renderers.text).toBe(later);
  });

  /*
   * Two levels deep, unlike the merges above, because an override is itself a table
   * of independent choices: one extension hiding an entry and another renaming it
   * should produce a hidden, renamed entry rather than whichever spoke last.
   */
  it("merges nav overrides per entry and per field", () => {
    const overrides = extensionNavOverrides([
      extension("a", { navOverrides: { agents: { hidden: true } } }),
      extension("b", { navOverrides: { agents: { label: "Workloads" } } }),
    ]);

    expect(overrides.agents).toEqual({ hidden: true, label: "Workloads" });
  });

  it("installs each extension's API config in order, so transforms compose", async () => {
    const undo = installExtensionApis([
      extension("a", {
        api: {
          request: (context) => ({
            ...context,
            headers: { ...context.headers, "x-first": "1" },
          }),
        },
      }),
      extension("b", {
        api: {
          request: (context) => ({
            ...context,
            headers: { ...context.headers, "x-second": "2" },
          }),
        },
      }),
    ]);

    const result = await applyRequestTransforms(
      { endpoint: "models.list", method: "POST", url: "/x", headers: {} },
    );

    expect(result.headers).toEqual({ "x-first": "1", "x-second": "2" });
    undo();
    clearApiExtensions();
  });
});

describe("applyExtensionBranding", () => {
  const favicon = () => document.querySelector<HTMLLinkElement>("link[data-app-favicon]");

  beforeEach(() => {
    // Head first: replacing its contents drops the <title> element with everything else,
    // which resets `document.title` to "".
    document.head.innerHTML = '<link rel="icon" data-app-favicon href="/favicon.svg" />';
    document.title = "kagent";
  });

  it("leaves the application's own title and icon alone when an extension sets neither", () => {
    applyExtensionBranding({});

    // Not reset to a default: every extension would otherwise have to restate the
    // branding it was perfectly happy with.
    expect(document.title).toBe("kagent");
    expect(favicon()?.getAttribute("href")).toBe("/favicon.svg");
  });

  it("retargets the shipped link rather than adding a second one", () => {
    applyExtensionBranding({ appName: "My Product", faviconUrl: "/my-mark.svg" });

    expect(document.title).toBe("My Product");
    expect(document.querySelectorAll("link[data-app-favicon]")).toHaveLength(1);
    expect(favicon()?.href).toContain("/my-mark.svg");
  });

  it("still applies the icon when the host page shipped no link to retarget", () => {
    document.head.innerHTML = "";

    applyExtensionBranding({ faviconUrl: "/my-mark.svg" });
    // Twice: the link it creates carries the marker, so the second call retargets the
    // first rather than leaving two icons for the browser to choose between.
    applyExtensionBranding({ faviconUrl: "/other-mark.svg" });

    expect(document.querySelectorAll('link[rel="icon"]')).toHaveLength(1);
    expect(favicon()?.href).toContain("/other-mark.svg");
  });

  it("does not advertise SVG for an icon that is not one", () => {
    applyExtensionBranding({ faviconUrl: "/my-mark.png" });

    expect(favicon()?.getAttribute("type")).toBe("");
  });
});

describe("validateAppExtensions", () => {
  const page = { path: "/insights", element: createElement("div") };

  it("accepts an install of several extensions that do not collide", () => {
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A", navItems: [extensionItem("a", 10)] },
        { id: "b", name: "B", navItems: [extensionItem("b", 20)] },
      ]),
    ).not.toThrow();
  });

  it("rejects the same extension installed twice", () => {
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A" },
        { id: "a", name: "A" },
      ]),
    ).toThrow(/installed more than once/);
  });

  /*
   * Two individually valid configs that cannot be installed together. React Router
   * takes the first match and React warns about the duplicate key and carries on, so
   * without this the second extension's page is simply unreachable and nothing says
   * so — which is the whole class of failure the array introduces.
   */
  it("rejects two extensions contributing the same agent page tab key", () => {
    const tab = { key: "diagram", order: 150, label: "Diagram", Component: () => null };
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A", agentPageTabs: [tab] },
        { id: "b", name: "B", agentPageTabs: [tab] },
      ]),
    ).toThrow(/agent page tab key "diagram" is contributed by more than one extension/);
  });

  it("rejects two extensions claiming the same route path", () => {
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A", routes: [page] },
        { id: "b", name: "B", routes: [page] },
      ]),
    ).toThrow(/contributed by more than one extension/);
  });

  it("rejects two extensions contributing the same row action to one menu", () => {
    const action = { id: "trace", menuId: "app_agents_agentsList_rowMenu" as const, label: "Trace", onClick: () => {} };
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A", rowActions: [action] },
        { id: "b", name: "B", rowActions: [action] },
      ]),
    ).toThrow(/row action "app_agents_agentsList_rowMenu:trace" is contributed by more than one extension/);
  });

  it("reports a row action repeated inside one extension once, and one with no label", () => {
    const action = { id: "trace", menuId: "app_agents_agentsList_rowMenu" as const, label: "Trace", onClick: () => {} };
    let thrown = "";
    try {
      validateAppExtensions([{ id: "a", name: "A", rowActions: [action, action, { ...action, id: "x", label: "" }] }]);
    } catch (error) {
      thrown = String(error);
    }
    expect(thrown).toMatch(/declared twice/);
    expect(thrown).toMatch(/needs an id, a label and exactly one of link or onClick/);
    expect(thrown).not.toMatch(/more than one extension/);
  });

  it("rejects two extensions contributing the same nav key", () => {
    expect(() =>
      validateAppExtensions([
        { id: "a", name: "A", navItems: [extensionItem("insights", 10)] },
        { id: "b", name: "B", navItems: [extensionItem("insights", 20)] },
      ]),
    ).toThrow(/contributed by more than one extension/);
  });

  it("names the extension a per-config problem came from", () => {
    try {
      validateAppExtensions([
        { id: "a", name: "A" },
        {
          id: "broken",
          name: "B",
          navItems: [extensionItem("dup", 10), extensionItem("dup", 20)],
        },
      ]);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect((error as Error).message).toMatch(/broken: nav item key "dup"/);
    }
  });
});

describe("validateExtensionConfig", () => {
  const base: AppExtensionConfig = { id: "example", name: "Example" };
  const coreRoutePaths = reservedRoutePaths;

  it("accepts a config that contributes nothing", () => {
    expect(() => validateExtensionConfig(base)).not.toThrow();
  });

  it("rejects a slot naming an unknown extension point", () => {
    const config = {
      ...base,
      // Deliberately bypassing the typed key check, which is what a config
      // deserialised from JSON would do.
      slots: { app_agents_typo_notAPoint: () => null },
    } as unknown as AppExtensionConfig;

    expect(() => validateExtensionConfig(config)).toThrow(
      /not a known extension point/,
    );
  });

  /*
   * The reserved list is derived from the router rather than written out, and this is
   * what keeps it that way. A hardcoded list drifts the moment a core route is added:
   * the new page would answer the address, the contributed one would never render, and
   * the config that collided would still boot clean. Adding an agent details route is
   * exactly how that nearly happened.
   */
  it("reserves every core route, so a new one cannot be collided with silently", () => {
    for (const path of coreRoutePaths) {
      const config: AppExtensionConfig = {
        ...base,
        routes: [{ path, element: createElement("div") }],
      };
      expect(
        () => validateExtensionConfig(config, reservedRoutePaths),
        `a contributed route at "${path}" should be rejected without \`replaces\``,
      ).toThrow(/collides with a core route/);
    }
  });

  it("rejects a route colliding with a core one", () => {
    const config: AppExtensionConfig = {
      ...base,
      routes: [{ path: "/agents", element: createElement("div") }],
    };
    expect(() => validateExtensionConfig(config, ["/agents"])).toThrow(
      /collides with a core route/,
    );
  });

  it("rejects duplicate nav keys", () => {
    const config: AppExtensionConfig = {
      ...base,
      navItems: [extensionItem("dup", 10), extensionItem("dup", 20)],
    };
    expect(() => validateExtensionConfig(config)).toThrow(
      /declared twice/,
    );
  });

  it("rejects duplicate agent rail keys", () => {
    const config: AppExtensionConfig = {
      ...base,
      agentRailItems: [extensionItem("dup", 10), extensionItem("dup", 20)],
    };
    expect(() => validateExtensionConfig(config)).toThrow(/declared twice/);
  });

  it("rejects an agent rail key that is one of the application's own", () => {
    // Contributing `newConversation` would sit a second entry beside the one it was
    // presumably meant to change, and `agentRailOverrides` is how that is done.
    const config: AppExtensionConfig = {
      ...base,
      agentRailItems: [extensionItem("newConversation", 10)],
    };
    expect(() => validateExtensionConfig(config)).toThrow(/agentRailOverrides/);
  });

  it("rejects duplicate agent page tab keys", () => {
    const tab = { key: "dup", order: 400, label: "Dup", Component: () => null };
    const config: AppExtensionConfig = { ...base, agentPageTabs: [tab, tab] };
    expect(() => validateExtensionConfig(config)).toThrow(/agent page tab key "dup" is declared twice/);
  });

  it("rejects an agent page tab key that is one of the application's own", () => {
    const config: AppExtensionConfig = {
      ...base,
      agentPageTabs: [{ key: "overview", order: 50, label: "Mine", Component: () => null }],
    };
    expect(() => validateExtensionConfig(config)).toThrow(/application's own/);
  });

  it("reports every problem in one throw", () => {
    const config = {
      ...base,
      slots: { nope: () => null },
      navItems: [extensionItem("dup", 10), extensionItem("dup", 20)],
    } as unknown as AppExtensionConfig;

    try {
      validateExtensionConfig(config);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect((error as Error).message).toMatch(/not a known extension point/);
      expect((error as Error).message).toMatch(/declared twice/);
    }
  });
});
