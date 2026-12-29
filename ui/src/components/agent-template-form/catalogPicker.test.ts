import { describe, expect, it } from "vitest";
import type { CatalogEntry } from "@/api";
import { catalogOptions, pickerValue, referenceFromPicker } from "./catalogPicker";
import { draftFromSpec, specFromDraft } from "./agentTemplateDraft";

const entry = (name: string): CatalogEntry => ({ kind: "Model", name, spec: {} });

describe("picker values", () => {
  it.each([
    [{ kind: "Model", name: "gpt-5" }, "catalog:gpt-5"],
    [{ name: "gpt", namespace: "shared" }, "shared/gpt"],
  ])("round-trips %o", (ref, value) => {
    expect(pickerValue(ref, "kagent")).toBe(value);
    expect(referenceFromPicker(value, "Model")).toEqual(ref);
  });

  it("is empty when nothing is chosen", () => {
    expect(pickerValue(undefined, "kagent")).toBeUndefined();
    expect(pickerValue({ name: "" }, "kagent")).toBeUndefined();
  });

  it("saves a catalog choice with its kind and no namespace, and reads it back unchanged", () => {
    const draft = draftFromSpec({}, "kagent");
    draft.modelConfig = referenceFromPicker("catalog:gpt-5", "Model");
    draft.mcpTools = [{ serverRef: referenceFromPicker("catalog:github", "MCPServer"), tools: ["issues_list"] }];
    const spec = specFromDraft(draft);
    expect(spec.modelConfig).toEqual({ kind: "Model", name: "gpt-5" });
    expect(spec.tools).toEqual([{ mcp: { server: { kind: "MCPServer", name: "github" }, tools: ["issues_list"] } }]);
    expect(specFromDraft(draftFromSpec(spec, "kagent"), spec)).toEqual(spec);
  });
});

describe("catalog options", () => {
  const titles = (options: ReturnType<typeof catalogOptions>) => options.filter((o) => !o.disabled).map((o) => o.title);

  it("offers a wildcard entry only through a typed name it covers", () => {
    const entries = [entry("gpt-5"), entry("claude-*")];
    expect(titles(catalogOptions(entries))).toEqual(["gpt-5"]);
    expect(titles(catalogOptions(entries, { search: "claude-opus" }))).toEqual(["gpt-5", "claude-opus"]);
    expect(titles(catalogOptions(entries, { search: "llama" }))).toEqual(["gpt-5"]);
    expect(titles(catalogOptions(entries, { search: "gpt-5" }))).toEqual(["gpt-5"]);
  });

  it("disables a name an Agent cannot hold", () => {
    expect(catalogOptions([entry("meta/Llama-4")])[0].disabled).toBeTruthy();
  });

  it("keeps the current choice listed when the catalog lacks it", () => {
    expect(titles(catalogOptions([], { selected: { kind: "Model", name: "gone" } }))).toEqual(["gone"]);
    expect(catalogOptions([], { selected: { name: "a-model-config" } })).toEqual([]);
  });
});
