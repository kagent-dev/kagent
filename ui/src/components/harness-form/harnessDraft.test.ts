import { describe, expect, it } from "vitest";
import { emptyHarnessDraft, harnessDraftFromSpec, harnessDraftIssues, harnessSpecFromDraft } from "./harnessDraft";
import type { HarnessSpec } from "@/api/domain/harnesses";

const image = `ghcr.io/example/runtime@sha256:${"a".repeat(64)}`;
const spec: HarnessSpec = {
  kagent: { memory: { modelConfigRef: { name: "m" } } },
  workload: { image },
  substrate: { workerPoolRef: { name: "pool" }, snapshotPolicy: { location: "s3://snap" } },
  env: [{ name: "A", value: "1" }],
};

describe("harness draft", () => {
  it("round-trips a spec and keeps fields the form does not author", () => {
    const draft = harnessDraftFromSpec(spec);
    expect(harnessDraftIssues(draft)).toEqual([]);
    expect(harnessSpecFromDraft(draft, spec)).toEqual(spec);
  });
  it("keeps the worker pool namespace only while the pool is unchanged", () => {
    const shared: HarnessSpec = { ...spec, substrate: { ...spec.substrate, workerPoolRef: { name: "pool", namespace: "ate-workers" } } };
    const draft = harnessDraftFromSpec(shared);
    expect(draft.workerPoolNamespace).toBe("ate-workers");
    expect(harnessDraftFromSpec(spec)).not.toHaveProperty("workerPoolNamespace");
    expect(harnessSpecFromDraft(draft, shared).substrate.workerPoolRef).toEqual({ name: "pool", namespace: "ate-workers" });
    expect(harnessSpecFromDraft({ ...draft, workerPool: "local" }, shared).substrate.workerPoolRef).toEqual({ name: "local" });
  });
  it("keeps toolImages the form does not author", () => {
    const toolImages = [{ name: "kubectl", oci: `ghcr.io/example/kubectl@sha256:${"b".repeat(64)}` }];
    const withTools: HarnessSpec = { ...spec, workload: { image, toolImages } };
    const next = harnessSpecFromDraft(harnessDraftFromSpec(withTools), withTools);
    expect(next.workload).toEqual({ image, toolImages });
    expect(harnessSpecFromDraft(harnessDraftFromSpec(spec), spec).workload).toEqual({ image });
  });
  it("switching adapter drops the old one so exactly one remains", () => {
    const next = harnessSpecFromDraft({ ...harnessDraftFromSpec(spec), adapter: "codex" }, spec);
    expect(next.kagent).toBeUndefined();
    expect(next.codex).toEqual({});
  });
  it("drops command and args for adapters that do not support them", () => {
    const draft = { ...harnessDraftFromSpec(spec), command: ["/bin/sh"], args: ["-c"] };
    for (const adapter of ["claude", "codex"] as const) {
      expect(harnessSpecFromDraft({ ...draft, adapter }, spec).workload).toEqual({ image });
    }
    expect(harnessSpecFromDraft(draft, spec).workload).toEqual({ image, command: ["/bin/sh"], args: ["-c"] });
  });
  it("starts on the release image and the default snapshot location", () => {
    const draft = { ...emptyHarnessDraft(), workerPool: "kagent-default" };
    expect(harnessDraftIssues(draft)).toEqual([]);
    expect(harnessSpecFromDraft(draft)).toEqual({
      kagent: {},
      substrate: {
        workerPoolRef: { name: "kagent-default" },
        snapshotPolicy: { location: "s3://ate-snapshots/kagent/" },
      },
    });
  });
  it("clearing the image omits the workload so the release image applies", () => {
    const next = harnessSpecFromDraft({ ...harnessDraftFromSpec(spec), image: " " }, spec);
    expect(next.workload).toBeUndefined();
    expect(next.env).toEqual(spec.env);
  });
  it("keeps a command when the image is cleared", () => {
    const next = harnessSpecFromDraft({ ...harnessDraftFromSpec(spec), image: "", command: ["run"] }, spec);
    expect(next.workload).toEqual({ command: ["run"] });
  });
  it("rejects a tag but not an empty image on a built-in adapter", () => {
    expect(harnessDraftIssues({ ...harnessDraftFromSpec(spec), image: "x:latest" })).toEqual([
      { field: "image", message: "The workload image must be pinned by sha256 digest." },
    ]);
    expect(harnessDraftIssues({ ...harnessDraftFromSpec(spec), image: "" })).toEqual([]);
  });
  it("requires an image and a command for byo", () => {
    const draft = { ...harnessDraftFromSpec(spec), image: "", adapter: "byo" as const };
    expect(harnessDraftIssues(draft)).toEqual([
      { field: "image", message: "A bring-your-own harness needs a workload image." },
      { field: "command", message: "A bring-your-own harness needs a command." },
    ]);
  });
});
