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
  /** The version is a tagged release with release notes: not a local build or a `0.0.0-*` prerelease. */
  release: boolean;
  /** The release version, without a `v`; empty on a local build. */
  tag: string;
  /** The full commit hash of a local build; empty on a release or when unknown. */
  commit: string;
  /** The GitHub release page for `tag`; empty on a local build. */
  releaseNotesUrl: string;
  /** The line logged to the console when the UI loads. */
  logLine: string;
  /** The UTC date the image was built, as `YYYY-MM-DD`; empty when unknown or unparseable. */
  buildDate: string;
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

// Versions that mark a local build: `0.0.0` or `0.0.0-<sha>`, or a git-describe `-g<sha>` suffix.
// Any other `0.0.0-*`, like a nightly's `0.0.0-alpha.g<sha>`, is published but has no release notes.
const PLACEHOLDER_VERSION = /^0\.0\.0(-[0-9a-f]{7,40})?$/i;
const DESCRIBE_SUFFIX = /-g([0-9a-f]{7,40})$/i;
const UNRELEASED_VERSION = /^0\.0\.0-/;

// An ISO 8601 date, or a date and time with a `Z` or `±hh:mm` offset; anything else is unknown.
const ISO_DATE = /^\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2}))?$/i;

/** The UTC `YYYY-MM-DD` date of an ISO 8601 value, or `""` when it is missing or unparseable. */
function utcDate(value: string): string {
  const trimmed = value.trim();
  if (!ISO_DATE.test(trimmed)) return "";
  // Date.parse rolls an impossible day like 02-30 over into the next month, so reject it first.
  const [year, month, day] = trimmed.slice(0, 10).split("-").map(Number);
  if (new Date(Date.UTC(year, month - 1, day)).getUTCDate() !== day) return "";
  const time = Date.parse(trimmed);
  return Number.isNaN(time) ? "" : new Date(time).toISOString().slice(0, 10);
}

/** The version row for a build, or `null` when neither its version nor its commit is known. */
export function productVersion(version: string, commit: string, builtAt = ""): ProductVersion | null {
  const release = withoutPrefix(known(version));
  const commitHash = known(commit);
  const buildDate = utcDate(builtAt);

  const describeSha = DESCRIBE_SUFFIX.exec(release)?.[1] ?? "";
  const looksLocal = PLACEHOLDER_VERSION.test(release) || describeSha !== "";
  const hash = commitHash || (release ? describeSha : "");
  const tagged = !looksLocal && !UNRELEASED_VERSION.test(release);

  // A release, or a local-looking version with no hash anywhere, shows the version as given.
  // A release's tag already names its commit, so the commit is dropped.
  if (release && (!looksLocal || !hash)) {
    return {
      value: release,
      full: release,
      label: `Version ${release}`,
      localBuild: false,
      release: tagged,
      tag: release,
      commit: "",
      releaseNotesUrl: tagged ? `https://github.com/${REPOSITORY}/releases/tag/v${release}` : "",
      logLine: `Version ${release}`,
      buildDate,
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
      buildDate,
    };
  }
  return null;
}

/** `2026-12-10` as "December 10, 2026": every month is spelled out, so day and month order never confuse. */
export function writtenDate(isoDate: string): string {
  const date = new Date(`${isoDate}T00:00:00Z`);
  if (!isoDate || Number.isNaN(date.getTime())) return "";
  return new Intl.DateTimeFormat("en-US", { dateStyle: "long", timeZone: "UTC" }).format(date);
}
