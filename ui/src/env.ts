/**
 * Deployment settings that reach the browser at runtime.
 *
 * `import.meta.env` is inlined by the bundler at build time, so anything an
 * operator configures per deployment cannot travel in the bundle — it would
 * freeze the chart's values as of the image build and silently ignore whatever
 * was actually set. These values arrive instead on `window.environmentVariables`,
 * written by the container on every start (`entrypoint/main.go`) and loaded by a
 * plain script tag ahead of the app, so they are readable synchronously by the
 * first module that runs.
 *
 * Names are shared with the surrounding platform's own frontend where that
 * platform has an equivalent setting, so one chart value configures both and
 * neither needs a translation layer.
 */

/** Every setting the application itself reads. */
export interface EnvironmentVariables {
  /** Base URL the browser calls the API on. */
  API_BASE_URL: string;
  /** Where "Sign in with SSO" sends the browser. */
  SSO_REDIRECT_PATH: string;
  /** Conversation stream inactivity timeout, in milliseconds, before the client aborts. */
  STREAM_TIMEOUT_MS: string;
  /** `"true"` serves the whole API from in-browser fixtures. */
  ENABLE_MOCK_UI: string;
  /** Public path prefix the UI is served under, e.g. `/ui`; empty at the root. */
  BASE_PATH: string;
  /** JSON naming the skills image and the skills in it; read through `runtimeConfig`. */
  BUILTIN_SKILLS: string;
  /** Namespace the chart put its resources in; the Quickstart reads and creates there. */
  INSTALL_NAMESPACE: string;
  /** The chart's kagent tool server, a RemoteMCPServer in `INSTALL_NAMESPACE`. */
  TOOL_SERVER: string;
  /** The chart's worker pool and snapshot location, which its `kagent-default` harness uses. */
  HARNESS_WORKER_POOL: string;
  HARNESS_SNAPSHOT_LOCATION: string;
  /** Helm release name, namespace and chart version, for the Quickstart's `helm upgrade` command. */
  RELEASE_NAME: string;
  RELEASE_NAMESPACE: string;
  /** Empty when unknown, and the command then leaves out `--version`. */
  CHART_VERSION: string;
  /** Chart the Quickstart's `helm upgrade` command names. */
  CHART_REF: string;
  /** `"false"` leaves `--set kagent-tools.enabled=true` out of that command and shows a note instead. */
  ENABLE_TOOLS_HINT: string;
  /** Where the docs links point. */
  DOCS_URL: string;
  /** `"false"` hides the GitHub and Community links on the dashboard's Getting started card. */
  SHOW_COMMUNITY_LINKS: string;
  /** The installed chart version, shown in the sidebar footer; empty on a local build. */
  VERSION: string;
  /** Full commit hash the image was built from. */
  COMMIT: string;
  /** ISO 8601 time the image was built, shown in About as a UTC date. */
  BUILD_DATE: string;
}

/**
 * The keys the dev server is allowed to copy out of the shell.
 *
 * A whitelist rather than "everything the process has", because the dev server
 * inlines these into the page: passing the environment through wholesale would
 * publish every credential on the developer's machine into the HTML.
 *
 * An extension's own keys are not listed here, and are not listed anywhere: anything
 * named `KAGENT_UI_EXTENSION_*` is passed through by the dev server and by `entrypoint/main.go`,
 * and read back with `readEnv`, which takes any key. This application does not know
 * what an extension's settings are and does not need to.
 */
export const CORE_ENV_VARS = {
  API_BASE_URL: "KAGENT_UI_API_BASE_URL",
  SSO_REDIRECT_PATH: "KAGENT_UI_SSO_REDIRECT_PATH",
  STREAM_TIMEOUT_MS: "KAGENT_UI_STREAM_TIMEOUT_MS",
  ENABLE_MOCK_UI: "KAGENT_UI_ENABLE_MOCK",
  BASE_PATH: "KAGENT_UI_BASE_PATH",
  BUILTIN_SKILLS: "KAGENT_UI_BUILTIN_SKILLS",
  INSTALL_NAMESPACE: "KAGENT_UI_INSTALL_NAMESPACE",
  TOOL_SERVER: "KAGENT_UI_TOOL_SERVER",
  HARNESS_WORKER_POOL: "KAGENT_UI_HARNESS_WORKER_POOL",
  HARNESS_SNAPSHOT_LOCATION: "KAGENT_UI_HARNESS_SNAPSHOT_LOCATION",
  RELEASE_NAME: "KAGENT_UI_RELEASE_NAME",
  RELEASE_NAMESPACE: "KAGENT_UI_RELEASE_NAMESPACE",
  CHART_VERSION: "KAGENT_UI_CHART_VERSION",
  CHART_REF: "KAGENT_UI_CHART_REF",
  ENABLE_TOOLS_HINT: "KAGENT_UI_ENABLE_TOOLS_HINT",
  DOCS_URL: "KAGENT_UI_DOCS_URL",
  SHOW_COMMUNITY_LINKS: "KAGENT_UI_SHOW_COMMUNITY_LINKS",
  VERSION: "KAGENT_UI_VERSION",
  COMMIT: "KAGENT_UI_COMMIT",
  BUILD_DATE: "KAGENT_UI_BUILD_DATE",
} as const satisfies Record<keyof EnvironmentVariables, string>;

/**
 * What the app uses when a key is absent — the normal case for `yarn dev` and
 * the e2e suite, neither of which serves a rendered `env-config.js`. Values match
 * the chart defaults, so a developer sees what a default deployment does.
 */
export const ENV_DEFAULTS: EnvironmentVariables = {
  API_BASE_URL: "/api",
  SSO_REDIRECT_PATH: "/oauth2/start",
  STREAM_TIMEOUT_MS: "1800000",
  ENABLE_MOCK_UI: "false",
  BASE_PATH: "",
  BUILTIN_SKILLS: "",
  INSTALL_NAMESPACE: "kagent",
  TOOL_SERVER: "kagent-tool-server",
  HARNESS_WORKER_POOL: "kagent-default",
  HARNESS_SNAPSHOT_LOCATION: "s3://ate-snapshots/kagent/",
  RELEASE_NAME: "kagent",
  RELEASE_NAMESPACE: "kagent",
  CHART_VERSION: "",
  CHART_REF: "oci://ghcr.io/kagent-dev/kagent/helm/kagent",
  ENABLE_TOOLS_HINT: "true",
  DOCS_URL: "https://kagent.dev/docs/kagent",
  SHOW_COMMUNITY_LINKS: "true",
  VERSION: "",
  COMMIT: "",
  BUILD_DATE: "",
};

declare global {
  interface Window {
    environmentVariables?: Record<string, string | undefined>;
  }
}

function raw(): Record<string, string | undefined> {
  // Guarded rather than assumed: unit tests import the modules that read this
  // without any document having loaded a script tag.
  return typeof window === "undefined" ? {} : (window.environmentVariables ?? {});
}

/**
 * One setting, falling back to its default when unset or empty.
 *
 * Per-key rather than merging the whole object once, so a document written by an
 * older image that predates a key still contributes the keys it does have.
 */
export function env<K extends keyof EnvironmentVariables>(key: K): string {
  const value = raw()[key];
  return typeof value === "string" && value.length > 0 ? value : ENV_DEFAULTS[key];
}

/** One setting, falling back to its default when unset, empty or only whitespace. */
export function envTrimmed<K extends keyof EnvironmentVariables>(key: K): string {
  return env(key).trim() || ENV_DEFAULTS[key];
}

/**
 * A setting the application has no opinion about, for an extension that ships
 * its own.
 *
 * Untyped and defaulted by the caller: an extension's settings are not the
 * application's business, and listing them in `EnvironmentVariables` would make
 * the core type grow every time somebody installs something. The extension is
 * also responsible for getting its key into the container's environment.
 */
export function readEnv(key: string, fallback = ""): string {
  const value = raw()[key];
  return typeof value === "string" && value.length > 0 ? value : fallback;
}

/**
 * Whether a setting reads as on.
 *
 * `includes` rather than equality because these values are shell strings that
 * pass through Helm, and `"true\n"` should not read as off.
 */
export function envFlag(key: keyof EnvironmentVariables): boolean {
  return env(key).toString().toLowerCase().includes("true");
}

/**
 * Whether a setting was configured at all, as opposed to falling back.
 *
 * The distinction matters for a flag whose default depends on something else:
 * "explicitly off" and "unset" are different instructions, and `envFlag` alone
 * reports both as false. An empty string counts as unset, since that is how an
 * unset chart value renders.
 */
export function envIsSet(key: keyof EnvironmentVariables): boolean {
  const value = raw()[key];
  return typeof value === "string" && value.length > 0;
}

/** Prefixes a root-relative path with `BASE_PATH`; absolute URLs pass through. */
export function withBasePath(url: string): string {
  return url.startsWith("/") && !url.startsWith("//") ? `${env("BASE_PATH")}${url}` : url;
}
