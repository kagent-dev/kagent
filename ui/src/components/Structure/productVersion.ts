/** What the sidebar and the About tab show for the running build. */
export interface ProductVersion {
  /** The value after the "Version" label: the release version, or the short commit hash. */
  value: string;
  /** The full value: the release version, or the full commit hash on a local build. */
  full: string;
  /** The accessible name: `Version <full value>`, with "(local build)" after a commit hash. */
  label: string;
  /** The value is a commit hash: no release version is set, or the version marks a local build. */
  localBuild: boolean;
  /** The version looks like a real release: set, and not a local-build marker. */
  release: boolean;
  /** The release version, without a `v`; empty on a local build. */
  tag: string;
  /** The full commit hash of a local build; empty on a release or when unknown. */
  commit: string;
  /** The GitHub release page for `tag`; empty on a local build. */
  releaseNotesUrl: string;
  /** The line logged to the console when the UI loads. */
  logLine: string;
}

/** The GitHub repository releases are tagged in. */
export const REPOSITORY = "kagent-dev/kagent";

// Dev servers and unstamped builds commonly report these rather than leaving the value empty.
const PLACEHOLDERS = new Set(["", "dev", "unknown"]);

const known = (value: string) => {
  const trimmed = value.trim();
  return PLACEHOLDERS.has(trimmed.toLowerCase()) ? "" : trimmed;
};

// A leading `v` before a digit is a tag prefix, not part of the version.
const withoutPrefix = (version: string) => version.replace(/^v(?=\d)/i, "");

// Versions that mark a local build: `0.0.0` or `0.0.0-*`, or a git-describe `-g<sha>` suffix.
const PLACEHOLDER_VERSION = /^0\.0\.0(-|$)/;
const DESCRIBE_SUFFIX = /-g([0-9a-f]{7,40})$/i;

/** The version row for a build, or `null` when neither its version nor its commit is known. */
export function productVersion(version: string, commit: string): ProductVersion | null {
  const release = withoutPrefix(known(version));
  const commitHash = known(commit);

  const describeSha = DESCRIBE_SUFFIX.exec(release)?.[1] ?? "";
  const looksLocal = PLACEHOLDER_VERSION.test(release) || describeSha !== "";
  const hash = commitHash || (release ? describeSha : "");

  // A release, or a local-looking version with no hash anywhere, shows the version as given.
  // A release's tag already names its commit, so the commit is dropped.
  if (release && (!looksLocal || !hash)) {
    return {
      value: release,
      full: release,
      label: `Version ${release}`,
      localBuild: false,
      release: !looksLocal,
      tag: release,
      commit: "",
      releaseNotesUrl: looksLocal
        ? ""
        : `https://github.com/${REPOSITORY}/releases/tag/v${release}`,
      logLine: `Version ${release}`,
    };
  }
  if (hash) {
    const short = hash.slice(0, 7);
    return {
      value: short,
      full: hash,
      label: `Version ${hash} (local build)`,
      localBuild: true,
      release: false,
      tag: "",
      commit: hash,
      releaseNotesUrl: "",
      logLine: `Version ${short} (local build), commit ${hash}`,
    };
  }
  return null;
}
