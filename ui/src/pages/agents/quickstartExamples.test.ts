import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/api/ApiError";
import type { BuiltinSkillsCatalog } from "@/api/runtimeConfig";
import {
  createEach,
  enableExamplesCommand,
  harnessPoolMissing,
  isPending,
  isPresent,
  itemStatus,
  modelKey,
  modelReference,
  outcomeOfError,
  platformTemplate,
  quickstartAgent,
  quickstartHarness,
  SPECIALISTS,
  specialistTemplate,
  specialistUnavailable,
  usesModel,
} from "./quickstartExamples";

const catalog: BuiltinSkillsCatalog = {
  image: "ghcr.io/kagent-dev/kagent/tools@sha256:abc",
  skills: SPECIALISTS.filter((entry) => entry.key !== "prometheus").map((entry) => ({
    name: entry.skill,
    description: "",
    path: `opt/kagent-tools-skills/skills/${entry.skill}`,
  })),
};
const MODEL = "default-model-config";
const byKey = (key: string) => SPECIALISTS.find((entry) => entry.key === key)!;
const apiError = (code: string, status: number) =>
  new ApiError(`${code} happened`, { kind: "http", url: "rpc", code, status });

describe("quickstart resources", () => {
  it("builds the chart's kagent-default harness", () => {
    expect(quickstartHarness()).toEqual({
      metadata: { name: "kagent-default", namespace: "kagent" },
      spec: {
        kagent: {},
        substrate: { workerPoolRef: { name: "kagent-default" }, snapshotPolicy: { location: "s3://ate-snapshots/kagent/" } },
      },
    });
  });

  it("builds a specialist template with its skill, read tools and approval-gated write tools", () => {
    const helm = specialistTemplate(byKey("helm"), catalog, "anthropic-model-config")!;
    expect(helm.metadata).toEqual({ name: "platform-helm", namespace: "kagent" });
    expect(helm.spec.modelConfig).toEqual({ name: "anthropic-model-config" });
    expect(helm.spec.skills).toEqual([
      { name: "helm-release-management", source: { oci: catalog.image, path: "opt/kagent-tools-skills/skills/helm-release-management" } },
    ]);
    expect(helm.spec.tools).toEqual([
      { mcp: { server: { kind: "RemoteMCPServer", name: "kagent-tool-server" }, tools: ["helm_get_release", "helm_list_releases"] } },
      {
        mcp: {
          server: { kind: "RemoteMCPServer", name: "kagent-tool-server" },
          requireApproval: true,
          tools: ["helm_repo_add", "helm_repo_update", "helm_uninstall", "helm_upgrade"],
        },
      },
    ]);
    expect(helm.spec.systemPrompt).toContain("Load your skill and follow it.");
  });

  it("leaves out the approval binding when a specialist has no write tools", () => {
    expect(specialistTemplate(byKey("kubescape"), catalog, MODEL)!.spec.tools).toHaveLength(1);
  });

  it("offers a specialist only when a present catalog has its skill", () => {
    expect(specialistTemplate(byKey("prometheus"), catalog, MODEL)).toBeUndefined();
    expect(specialistUnavailable(byKey("prometheus"), catalog)).toBe("Needs a Prometheus URL in kagent-tools.");
    expect(specialistUnavailable(byKey("helm"), catalog)).toBeUndefined();
  });

  it("with skills off, offers no specialist", () => {
    for (const specialist of SPECIALISTS) {
      expect(specialistUnavailable(specialist, undefined)).toBe("Needs the built-in skills.");
      expect(specialistTemplate(specialist, undefined, MODEL)).toBeUndefined();
    }
  });

  it("builds the platform template on the chosen model, with one sub-agent per specialist named as the chart does", () => {
    const platform = platformTemplate([byKey("kubernetes"), byKey("istio"), byKey("kubescape")], "anthropic-model-config");
    expect(platform.spec.modelConfig).toEqual({ name: "anthropic-model-config" });
    expect(platform.spec.description).toBe("Platform assistant: sends Kubernetes, Istio and security questions to a specialist.");
    expect(platform.spec.tools?.map((tool) => tool.subAgent?.templateRef.name)).toEqual([
      "platform-kubernetes",
      "platform-istio",
      "platform-kubescape",
    ]);
  });

  it("builds an agent that references its template and the kagent-default harness", () => {
    expect(quickstartAgent("helm-agent", "platform-helm").spec).toEqual({
      template: { ref: { name: "platform-helm" } },
      harnessRef: { name: "kagent-default" },
    });
    expect(quickstartAgent("helm-agent", "platform-helm", "codex-default").spec.harnessRef).toEqual({ name: "codex-default" });
  });
});

describe("quickstart model reference", () => {
  // A `models.list` override can list models of another kind next to the ModelConfigs.
  const other = { group: "models.example.com", kind: "Model", name: "default-model-config" };

  it("saves a ModelConfig as its bare name, as it always has", () => {
    const key = modelKey({ name: "anthropic-model-config" });
    expect(key).toBe("anthropic-model-config");
    expect(specialistTemplate(byKey("helm"), catalog, key)!.spec.modelConfig).toStrictEqual({ name: "anthropic-model-config" });
    expect(platformTemplate([byKey("helm")], key).spec.modelConfig).toStrictEqual({ name: "anthropic-model-config" });
    expect(modelKey({ group: "api.kagent.dev", kind: "ModelConfig", name: "anthropic-model-config" })).toBe(key);
  });

  it("saves the group and kind of a model of another kind", () => {
    const key = modelKey(other);
    expect(key).toBe("Model.models.example.com/default-model-config");
    expect(specialistTemplate(byKey("helm"), catalog, key)!.spec.modelConfig).toStrictEqual(other);
    expect(platformTemplate([byKey("helm")], key).spec.modelConfig).toStrictEqual(other);
  });

  it("keeps a ModelConfig and a model of another kind with the same name apart", () => {
    expect(modelKey(other)).not.toBe(modelKey({ name: other.name }));
    expect(modelReference(MODEL)).toStrictEqual({ name: MODEL });
    expect(usesModel({ name: MODEL }, MODEL, "kagent")).toBe(true);
    expect(usesModel({ name: MODEL, namespace: "kagent" }, MODEL, "kagent")).toBe(true);
    expect(usesModel(other, MODEL, "kagent")).toBe(false);
    expect(usesModel({ name: MODEL }, modelKey(other), "kagent")).toBe(false);
    expect(usesModel(other, modelKey(other), "kagent")).toBe(true);
    expect(usesModel({ name: MODEL, namespace: "shared" }, MODEL, "kagent")).toBe(false);
    expect(usesModel(undefined, MODEL, "kagent")).toBe(false);
  });
});

describe("quickstart install settings", () => {
  afterEach(() => {
    delete window.environmentVariables;
  });

  it("upgrades the default release, without --version, when the chart passes nothing", () => {
    expect(enableExamplesCommand()).toBe(
      "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set kagent-tools.enabled=true --set examples.platformAgent.enabled=false",
    );
  });

  it("names the chart the install publishes", () => {
    window.environmentVariables = { CHART_REF: "oci://registry.example.com/charts/kagent" };
    expect(enableExamplesCommand()).toBe(
      "helm upgrade kagent oci://registry.example.com/charts/kagent -n kagent --reuse-values --set examples.enabled=true --set kagent-tools.enabled=true --set examples.platformAgent.enabled=false",
    );
  });

  it("leaves the tool server out when the tools hint is off", () => {
    window.environmentVariables = { ENABLE_TOOLS_HINT: "false" };
    expect(enableExamplesCommand()).toBe(
      "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set examples.platformAgent.enabled=false",
    );
  });

  it("falls back to the default chart ref for a whitespace-only value", () => {
    window.environmentVariables = { CHART_REF: "   " };
    expect(enableExamplesCommand()).toContain(" oci://ghcr.io/kagent-dev/kagent/helm/kagent ");
  });

  it("falls back to the default docs URL for a whitespace-only value", async () => {
    vi.resetModules();
    window.environmentVariables = { DOCS_URL: "   " };
    const { DOCS_URL } = await import("@/components/Structure/navItems");
    expect(DOCS_URL).toBe("https://kagent.dev/docs/kagent");
  });

  it("falls back to the defaults for empty values", () => {
    window.environmentVariables = { CHART_REF: "", ENABLE_TOOLS_HINT: "" };
    expect(enableExamplesCommand()).toBe(
      "helm upgrade kagent oci://ghcr.io/kagent-dev/kagent/helm/kagent -n kagent --reuse-values --set examples.enabled=true --set kagent-tools.enabled=true --set examples.platformAgent.enabled=false",
    );
  });

  it("uses the release, namespaces, chart version and tool server the chart passes", () => {
    window.environmentVariables = {
      INSTALL_NAMESPACE: "agents",
      TOOL_SERVER: "my-rel-tool-server",
      RELEASE_NAME: "my-rel",
      RELEASE_NAMESPACE: "other-ns",
      CHART_VERSION: "1.2.3",
    };
    expect(enableExamplesCommand()).toBe(
      "helm upgrade my-rel oci://ghcr.io/kagent-dev/kagent/helm/kagent -n other-ns --version 1.2.3 --reuse-values --set examples.enabled=true --set kagent-tools.enabled=true --set examples.platformAgent.enabled=false",
    );
    const helm = specialistTemplate(byKey("helm"), catalog, MODEL)!;
    expect(helm.metadata.namespace).toBe("agents");
    expect(helm.spec.tools?.[0].mcp?.server).toEqual({ kind: "RemoteMCPServer", name: "my-rel-tool-server" });
    expect(quickstartHarness().metadata.namespace).toBe("agents");
    expect(quickstartAgent("helm-agent", "platform-helm").metadata.namespace).toBe("agents");
  });

  it("builds the harness on the chart's pool and snapshot location, and says when that pool is missing", () => {
    window.environmentVariables = { HARNESS_WORKER_POOL: "gpu-pool", HARNESS_SNAPSHOT_LOCATION: "s3://team-bucket/snapshots/" };
    expect(quickstartHarness().spec.substrate).toEqual({
      workerPoolRef: { name: "gpu-pool" },
      snapshotPolicy: { location: "s3://team-bucket/snapshots/" },
    });
    expect(harnessPoolMissing(["gpu-pool"])).toBeUndefined();
    expect(harnessPoolMissing(["kagent-default"])).toBe("The gpu-pool worker pool isn't in kagent. Create it, or use Custom.");
    // A pool list the caller can't read leaves the check to the controller.
    expect(harnessPoolMissing(undefined)).toBeUndefined();
  });
});

describe("quickstart create decisions", () => {
  it("treats AlreadyExists as skipped and keeps the real message of a failure", () => {
    expect(outcomeOfError(apiError("AlreadyExists", 409))).toEqual({ state: "exists" });
    expect(outcomeOfError(apiError("PermissionDenied", 403))).toEqual({
      state: "failed",
      message: "PermissionDenied happened",
      denied: true,
    });
    expect(outcomeOfError(new Error("boom"))).toEqual({ state: "failed", message: "boom", denied: false });
  });

  it("creates every item even after a failure, and reports each", async () => {
    const seen: string[] = [];
    const outcomes = await createEach(
      [{ id: "a" }, { id: "b" }, { id: "c" }],
      async (item) => {
        if (item.id === "b") throw new Error("no");
        if (item.id === "c") throw apiError("AlreadyExists", 409);
      },
      (id) => seen.push(id),
    );
    expect(seen).toEqual(["a", "b", "c"]);
    expect(outcomes).toEqual({
      a: { state: "created" },
      b: { state: "failed", message: "no", denied: false },
      c: { state: "exists" },
    });
  });

  it("prefers this session's result over the list, and skips what exists", () => {
    const created = itemStatus({ state: "created" }, true);
    expect(created).toEqual({ kind: "done", outcome: { state: "created" } });
    expect(isPresent(created)).toBe(true);
    expect(isPending(created)).toBe(false);

    const listed = itemStatus(undefined, true, "Needs the default model.");
    expect(listed).toEqual({ kind: "exists" });
    expect(isPending(listed)).toBe(false);

    expect(itemStatus(undefined, false, "Needs the default model.")).toEqual({
      kind: "unavailable",
      reason: "Needs the default model.",
    });

    const failed = itemStatus({ state: "failed", message: "no", denied: false }, false);
    expect(isPending(failed)).toBe(true);
    expect(isPresent(failed)).toBe(false);
    expect(isPending(itemStatus(undefined, false))).toBe(true);
  });
});
