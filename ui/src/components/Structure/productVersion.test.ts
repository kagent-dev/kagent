import { describe, expect, it } from "vitest";
import { productVersion, writtenDate } from "./productVersion";

const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";

describe("productVersion", () => {
  it("shows only the release version, dropping a configured commit", () => {
    expect(productVersion("2026.11.1-patch.0", COMMIT)).toEqual({
      value: "2026.11.1-patch.0",
      full: "2026.11.1-patch.0",
      label: "Version 2026.11.1-patch.0",
      localBuild: false,
      release: true,
      tag: "2026.11.1-patch.0",
      commit: "",
      releaseNotesUrl: "https://github.com/kagent-dev/kagent/releases/tag/v2026.11.1-patch.0",
      logLine: "Version 2026.11.1-patch.0",
      buildDate: "",
    });
  });

  it("shows a release version with no commit known", () => {
    expect(productVersion("2026.11.1", "")).toEqual({
      value: "2026.11.1",
      full: "2026.11.1",
      label: "Version 2026.11.1",
      localBuild: false,
      release: true,
      tag: "2026.11.1",
      commit: "",
      releaseNotesUrl: "https://github.com/kagent-dev/kagent/releases/tag/v2026.11.1",
      logLine: "Version 2026.11.1",
      buildDate: "",
    });
  });

  it("links release notes with exactly one v, whatever the source sent", () => {
    expect(productVersion("v1.1.0-alpha1", "")?.releaseNotesUrl).toBe(
      "https://github.com/kagent-dev/kagent/releases/tag/v1.1.0-alpha1",
    );
  });

  it("falls back to the short hash on a local build, with the full hash for the tooltip", () => {
    expect(productVersion("", COMMIT)).toEqual({
      value: "a1b2c3d",
      full: COMMIT,
      label: `Version ${COMMIT} (local build)`,
      localBuild: true,
      release: false,
      tag: "",
      commit: COMMIT,
      releaseNotesUrl: "",
      logLine: `Version a1b2c3d (local build), commit ${COMMIT}`,
      buildDate: "",
    });
  });

  it.each(["dev", "0.0.0", "v0.0.0", "2026.11.1-5-ga1b2c3d"])(
    "keeps the commit of the local build %j and no tag",
    (version) => {
      expect(productVersion(version, COMMIT)).toMatchObject({
        release: false,
        tag: "",
        commit: COMMIT,
        releaseNotesUrl: "",
      });
    },
  );

  it.each(["", "dev", "unknown", "UNKNOWN", "  dev \n"])(
    "treats %j as no release version",
    (version) => {
      expect(productVersion(version, COMMIT)?.value).toBe("a1b2c3d");
      expect(productVersion(version, COMMIT)?.localBuild).toBe(true);
    },
  );

  it("keeps a long version whole, so the tooltip and screen readers get all of it", () => {
    const long = "2026.11.1-patch.0+build.1234567890.with-a-very-long-suffix";
    expect(productVersion(long, COMMIT)?.value).toBe(long);
    expect(productVersion(long, COMMIT)?.full).toBe(long);
  });

  it("strips one leading v before a digit, and nothing else", () => {
    expect(productVersion("v1.2.3", "")?.value).toBe("1.2.3");
    expect(productVersion("V1.2.3", "")?.label).toBe("Version 1.2.3");
    expect(productVersion("vendor", "")?.value).toBe("vendor");
    expect(productVersion("vv1.2.3", "")?.value).toBe("vv1.2.3");
  });

  it.each(["0.0.0", "v0.0.0-a1b2c3d", "0.0.0-A1B2C3D4E5F6", "1.1.0-alpha1-5-g671688ea5"])(
    "treats %j as a local build and shows the commit when it is known",
    (version) => {
      expect(productVersion(version, COMMIT)).toMatchObject({
        value: "a1b2c3d",
        full: COMMIT,
        localBuild: true,
      });
    },
  );

  it("takes the hash from a git-describe suffix when no commit is known", () => {
    expect(productVersion("1.1.0-alpha1-5-g671688ea5", "")).toEqual({
      value: "671688e",
      full: "671688ea5",
      label: "Version 671688ea5 (local build)",
      localBuild: true,
      release: false,
      tag: "",
      commit: "671688ea5",
      releaseNotesUrl: "",
      logLine: "Version 671688e (local build), commit 671688ea5",
      buildDate: "",
    });
  });

  it("shows a local-looking version as given when no hash can be found, with no release link", () => {
    expect(productVersion("0.0.0", "")).toMatchObject({
      value: "0.0.0",
      localBuild: false,
      release: false,
      commit: "",
      releaseNotesUrl: "",
    });
    expect(productVersion("0.0.0-abc1234", "unknown")).toMatchObject({
      value: "0.0.0-abc1234",
      localBuild: false,
      release: false,
    });
    // About shows the tag as its Version row, with no release notes.
    expect(productVersion("v0.0.0-abc1234", "")).toMatchObject({
      value: "0.0.0-abc1234",
      tag: "0.0.0-abc1234",
      commit: "",
      releaseNotesUrl: "",
    });
  });

  it.each([COMMIT, ""])("shows a nightly as a version, with no commit or release notes (commit %j)", (commit) => {
    expect(productVersion("v0.0.0-alpha.g0123456789ab", commit)).toEqual({
      value: "0.0.0-alpha.g0123456789ab",
      full: "0.0.0-alpha.g0123456789ab",
      label: "Version 0.0.0-alpha.g0123456789ab",
      localBuild: false,
      release: false,
      tag: "0.0.0-alpha.g0123456789ab",
      commit: "",
      releaseNotesUrl: "",
      logLine: "Version 0.0.0-alpha.g0123456789ab",
      buildDate: "",
    });
  });

  it.each(["0.0.0-nightly.1", "0.0.0-dev.1", "0.0.0-abc123"])(
    "treats the prerelease %j as published, not a local build",
    (version) => {
      expect(productVersion(version, COMMIT)).toMatchObject({
        value: version,
        localBuild: false,
        release: false,
        commit: "",
        releaseNotesUrl: "",
      });
    },
  );

  it.each(["2026.11.1-patch.0", "1.2.3-rc.1", "1.0.0-beta-2", "0.0.10", "10.0.0-1"])(
    "does not treat the release %j as a local build",
    (version) => {
      expect(productVersion(version, COMMIT)).toMatchObject({
        value: version,
        localBuild: false,
        release: true,
      });
    },
  );

  it("renders nothing when neither the version nor the commit is known", () => {
    expect(productVersion("", "")).toBeNull();
    expect(productVersion("dev", "unknown")).toBeNull();
    expect(productVersion("", "", "2026-12-10T08:30:00Z")).toBeNull();
  });

  it.each([
    ["2026-12-10T08:30:00Z", "2026-12-10"],
    ["2026-12-10T08:30:00.123Z", "2026-12-10"],
    ["2026-12-10T23:30:00-02:00", "2026-12-11"],
    ["2026-12-10T03:00:00+05:30", "2026-12-09"],
    ["2026-12-10", "2026-12-10"],
    [" 2026-12-10 ", "2026-12-10"],
  ])("shows the build time %j as the UTC date %j", (builtAt, date) => {
    expect(productVersion("2026.11.1", "", builtAt)?.buildDate).toBe(date);
    expect(productVersion("", COMMIT, builtAt)?.buildDate).toBe(date);
  });

  it.each(["", "unknown", "garbage", "2026-02-30", "2026-13-01", "2026-12-10T08:30:00", "Dec 10 2026", "1796891400"])(
    "leaves the build date empty for %j",
    (builtAt) => {
      expect(productVersion("2026.11.1", "", builtAt)?.buildDate).toBe("");
      expect(productVersion("", COMMIT, builtAt)?.buildDate).toBe("");
    },
  );
});

describe("writtenDate", () => {
  it("spells the month out in full", () => {
    expect(writtenDate("2026-12-10")).toBe("December 10, 2026");
    expect(writtenDate("2026-01-02")).toBe("January 2, 2026");
  });

  it("returns nothing for an empty or invalid date", () => {
    expect(writtenDate("")).toBe("");
    expect(writtenDate("not-a-date")).toBe("");
  });
});
