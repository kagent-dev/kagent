{{/* Release metadata is packaged after the independent image builds finish. */}}
{{- define "kagent.builtinHarnessImages" -}}
{{- $images := dict -}}
{{- with .Files.Get "files/builtin-harness-images.json" -}}
  {{- $images = mustFromJson . -}}
{{- end -}}
{{- $images = mergeOverwrite $images .Values.config.harnessImages -}}
{{- range $runtime := list "kagent" "claude" "codex" -}}
  {{- with get $images $runtime -}}
    {{- $_ := set $images $runtime (include "kagent.mirroredImage" (dict "root" $ "image" .)) -}}
  {{- end -}}
{{- end -}}
{{- $images | mustToJson -}}
{{- end -}}

{{/*
The built-in skills catalog from the kagent-tools image, as JSON. Empty unless
examples.enabled and kagent-tools.enabled are both true.
*/}}
{{- define "kagent.builtinSkillsCatalog" -}}
{{- if and (dig "examples" "enabled" false .Values.AsMap) (dig "kagent-tools" "enabled" false .Values.AsMap) -}}
  {{- $catalog := .Files.Get "files/builtin-skills.json" | mustFromJson -}}
  {{- range .Chart.Dependencies -}}
    {{- if and (eq .Name "kagent-tools") (ne .Version $catalog.version) -}}
      {{- fail (printf "files/builtin-skills.json is for kagent-tools %s, but the chart depends on %s: run make builtin-skills-catalog" $catalog.version .Version) -}}
    {{- end -}}
  {{- end -}}
  {{- $_ := unset $catalog "version" -}}
  {{/* The Prometheus skill needs a tool server URL it accepts (http:// or https://). */}}
  {{- $prometheusURL := dig "kagent-tools" "tools" "prometheus" "url" "" .Values.AsMap -}}
  {{- if not (regexMatch "^https?://" $prometheusURL) -}}
    {{- $skills := list -}}
    {{- range $catalog.skills -}}
      {{- if ne .name "prometheus-observability" -}}{{- $skills = append $skills . -}}{{- end -}}
    {{- end -}}
    {{- $_ := set $catalog "skills" $skills -}}
  {{- end -}}
  {{- $_ := set $catalog "image" (include "kagent.mirroredImage" (dict "root" $ "image" $catalog.image)) -}}
  {{- $catalog | mustToJson -}}
{{- end -}}
{{- end -}}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "kagent.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- if not .Values.nameOverride }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "kagent.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "kagent.selectorLabels" . }}
{{- if .Chart.Version }}
app.kubernetes.io/version: {{ .Chart.Version | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: kagent
{{- with .Values.labels }}
{{ toYaml . | nindent 0 }}
{{- end }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "kagent.selectorLabels" -}}
app.kubernetes.io/name: {{ default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*Default model name*/}}
{{- define "kagent.defaultModelConfigName" -}}
default-model-config
{{- end }}

{{/*
Expand the namespace of the release.
Allows overriding it for multi-namespace deployments in combined charts.
*/}}
{{- define "kagent.namespace" -}}
{{- default .Release.Namespace .Values.namespaceOverride | trunc 63 | trimSuffix "-" -}}
{{- end }}

{{/*
Watch namespaces - transforms the list of namespaces cached by the controller into a comma-separated string.
config.kubernetes.watchNamespaces is an explicit override; otherwise the watch scope is the resolved RBAC scope
(kagent.rbacNamespaces), so the controller never watches a namespace its Roles do not cover and never
holds a cluster-wide cache when RBAC is namespaced. An explicit rbac.namespaces: [] therefore also
clears the watch scope back to cluster-wide.
*/}}
{{- define "kagent.watchNamespaces" -}}
{{- if .Values.config.kubernetes.watchNamespaces -}}
  {{- .Values.config.kubernetes.watchNamespaces | uniq | join "," -}}
{{- else -}}
  {{- include "kagent.rbacNamespaces" . | fromJsonArray | join "," -}}
{{- end -}}
{{- end -}}

{{/*
The resolved RBAC scope, as a JSON list so callers can range over it.
Precedence: rbac.namespaces > global.watchNamespaces > empty (cluster-scoped).
The global is a fallback, not an override: a values file that sets rbac.namespaces
renders exactly what it rendered before the global existed.

hasKey, not coalesce: an explicit `rbac.namespaces: []` means "cluster-scoped",
and coalesce would skip it as empty -- silently namespacing an install that
asked not to be. A present key always wins, even empty.

config.kubernetes.watchNamespaces joins the scope: the controller needs a Role in
every namespace it watches, so a watch entry outside the RBAC list would be a
permanent Forbidden loop. kagent.rbac.validate rejects that mix for an explicit
rbac.namespaces; under the global the watch entries are folded in instead.

The install namespace is appended only on the global path. The global is a
shared signal an umbrella may aim at other charts entirely; failing this
chart's render because that list omits its namespace would brick an install
the value was never about. An explicit rbac.namespaces keeps the hard fail --
there the operator is talking about this chart.
*/}}
{{- define "kagent.rbacNamespaces" -}}
{{- $scope := list -}}
{{- if and .Values.rbac (hasKey .Values.rbac "namespaces") -}}
{{- $scope = .Values.rbac.namespaces | default list -}}
{{- else if ((.Values.global).watchNamespaces) -}}
{{- $scope = concat (.Values.global).watchNamespaces (.Values.config.kubernetes.watchNamespaces | default list) (list (include "kagent.namespace" .)) -}}
{{- end -}}
{{- $scope | uniq | sortAlpha | toJson -}}
{{- end -}}

{{/*
Guards on the rbac block
*/}}
{{- define "kagent.rbac.validate" -}}
{{- if and .Values.rbac (hasKey .Values.rbac "clusterScoped") -}}
{{- fail "rbac.clusterScoped has been removed. Leave rbac.namespaces empty for cluster-scoped RBAC, or set rbac.namespaces=[<ns>, ...] for namespaced RBAC." -}}
{{- end -}}
{{- $resolved := include "kagent.rbacNamespaces" . | fromJsonArray -}}
{{- if and .Values.rbac .Values.rbac.namespaces -}}
{{- $installNs := include "kagent.namespace" . -}}
{{- if not (has $installNs .Values.rbac.namespaces) -}}
{{- fail (printf "rbac.namespaces is set but does not include the install namespace %q" $installNs) -}}
{{- end -}}
{{/*
A watch wider than the RBAC scope is never valid: the controller lists and
watches namespaces its Roles do not cover, and every reconcile there returns
Forbidden at runtime with only a log line to show for it. Narrower is fine --
an operator may grant Roles broadly and watch a subset to keep the cache small.
*/}}
{{- range $ns := (.Values.config.kubernetes.watchNamespaces | default list) -}}
{{- if not (has $ns $.Values.rbac.namespaces) -}}
{{- fail (printf "config.kubernetes.watchNamespaces includes %q but rbac.namespaces does not. The controller would watch a namespace it has no Role in, and every list/watch there returns Forbidden at runtime. Add %q to rbac.namespaces, or remove it from config.kubernetes.watchNamespaces. Prefer setting only global.watchNamespaces, which scopes RBAC and the watch together." $ns $ns) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Returns "1" when a PodDisruptionBudget threshold is explicitly set, empty otherwise.

Uses `kindIs "invalid"` rather than `default ""` so that an explicit `0` counts as
set: Helm's `default` treats 0 as empty, which would silently drop a
`maxUnavailable: 0` budget and render a manifest the user never asked for.
An empty string is also treated as unset, so `minAvailable: ""` disables the field.
*/}}
{{- define "kagent.pdb.isSet" -}}
{{- if not (kindIs "invalid" .) -}}
{{- if ne (toString .) "" -}}1{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Guards on a component `pdb` block.

Kubernetes rejects a PodDisruptionBudget that sets both `minAvailable` and
`maxUnavailable`, and a budget that sets neither is meaningless, so both cases
fail at template time with a message naming the offending values path rather
than surfacing later as an opaque API server error.

Call with a dict: (dict "pdb" .Values.controller.pdb "path" "controller.pdb")
*/}}
{{- define "kagent.pdb.validate" -}}
{{- $pdb := .pdb | default dict -}}
{{- if $pdb.enabled -}}
{{- $hasMin := include "kagent.pdb.isSet" $pdb.minAvailable -}}
{{- $hasMax := include "kagent.pdb.isSet" $pdb.maxUnavailable -}}
{{- if and $hasMin $hasMax -}}
{{- fail (printf "%s: minAvailable and maxUnavailable are mutually exclusive. Set exactly one (to use minAvailable, set %s.maxUnavailable=null)." .path .path) -}}
{{- end -}}
{{- if not (or $hasMin $hasMax) -}}
{{- fail (printf "%s is enabled but neither minAvailable nor maxUnavailable is set. Set exactly one." .path) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
UI selector labels
*/}}
{{- define "kagent.ui.selectorLabels" -}}
{{ include "kagent.selectorLabels" . }}
app.kubernetes.io/component: ui
{{- end }}

{{/*
Controller selector labels
*/}}
{{- define "kagent.controller.selectorLabels" -}}
{{ include "kagent.selectorLabels" . }}
app.kubernetes.io/component: controller
{{- end }}

{{/*
Controller ServiceAccount name
*/}}
{{- define "kagent.controller.serviceAccountName" -}}
{{- default (printf "%s-controller" (include "kagent.fullname" .)) .Values.controller.serviceAccount.name }}
{{- end }}

{{/*
Substrate worker ServiceAccount name
*/}}
{{- define "kagent.substrateWorkerPool.serviceAccountName" -}}
{{- default .Values.substrateWorkerPool.name .Values.substrateWorkerPool.serviceAccount.name }}
{{- end }}

{{/*
Engine selector labels
*/}}
{{- define "kagent.engine.selectorLabels" -}}
{{ include "kagent.selectorLabels" . }}
app.kubernetes.io/component: engine
{{- end }}

{{/*
Controller labels
*/}}
{{- define "kagent.controller.labels" -}}
{{ include "kagent.labels" . }}
app.kubernetes.io/component: controller
{{- end }}

{{/*
UI labels
*/}}
{{- define "kagent.ui.labels" -}}
{{ include "kagent.labels" . }}
app.kubernetes.io/component: ui
{{- end }}

{{/*
Engine labels
*/}}
{{- define "kagent.engine.labels" -}}
{{ include "kagent.labels" . }}
app.kubernetes.io/component: engine
{{- end }}

{{/*
Extract the TCP port from config.metrics.bindAddress.

Anchors the digit run to the end of the string so every Go-style
address form the controller binary accepts is handled correctly: bare
":port", host-qualified "host:port", and bracketed IPv6 "[::1]:port"
all yield the trailing port. Returns "0" or "" when the binary's
disable sentinel is in use; callers must consult
`kagent.controller.metricsEnabled` before rendering manifests.
*/}}
{{- define "kagent.controller.metricsPort" -}}
{{- regexFind "[0-9]+$" (.Values.config.metrics.bindAddress | toString) -}}
{{- end -}}

{{/*
Returns "1" when the controller metrics resources (Service, RBAC,
container port, env vars) should render, empty otherwise. Honours both
disable signals: `controller.metrics.enabled=false` and the binary's
own `--metrics-bind-address=0` sentinel reached through `bindAddress`.
The two are equivalent so the field name keeps faith with the binary's
documented contract.
*/}}
{{- define "kagent.controller.metricsEnabled" -}}
{{- $port := include "kagent.controller.metricsPort" . -}}
{{- if and .Values.controller.metrics.enabled $port (ne $port "0") -}}1{{- end -}}
{{- end -}}

{{/*
Whether the controller ServiceMonitor (and the RBAC that exists only to
serve its scrape) should render. Requires the metrics endpoint, the
serviceMonitor toggle, and the Prometheus Operator CRDs on the target
cluster; without the CRD the manifest would fail to apply.
*/}}
{{- define "kagent.controller.serviceMonitorEnabled" -}}
{{- if and (include "kagent.controller.metricsEnabled" .) .Values.controller.metrics.serviceMonitor.enabled (.Capabilities.APIVersions.Has "monitoring.coreos.com/v1") -}}1{{- end -}}
{{- end -}}

{{/*
Name of the controller metrics Service port, derived from the scheme the
controller serves. Shared by the metrics Service and the ServiceMonitor
endpoint so the two can never drift apart.
*/}}
{{- define "kagent.controller.metricsPortName" -}}
{{- ternary "https" "http-metrics" .Values.config.metrics.secure -}}
{{- end -}}

{{/*
Controller gRPC observability PrometheusRule name.
*/}}
{{- define "kagent.controller.grpcPrometheusRuleName" -}}
{{- printf "%s-controller-grpc" (include "kagent.fullname" .) -}}
{{- end -}}

{{/*
Controller gRPC observability Grafana dashboard ConfigMap name.
*/}}
{{- define "kagent.controller.grpcDashboardConfigMapName" -}}
{{- printf "%s-controller-grpc-dashboard" (include "kagent.fullname" .) -}}
{{- end -}}

{{/* Public A2A endpoint advertised by Session Agent Cards. */}}
{{- define "kagent.a2aGatewayUrl" -}}
{{- if .Values.config.gateway.publicUrl -}}
{{- .Values.config.gateway.publicUrl -}}
{{- else -}}
{{- printf "http://%s" (include "kagent.controllerServiceAuthority" .) -}}
{{- end -}}
{{- end -}}

{{/*
Controller Service host:port. Use the full DNS name so runtime DNS queries
match the Substrate egress policy without search-domain expansion.
*/}}
{{- define "kagent.controllerServiceAuthority" -}}
{{- printf "%s-controller.%s.svc.%s:%d" (include "kagent.fullname" .) (include "kagent.namespace" .) (.Values.global.clusterDomain | default "cluster.local") (.Values.controller.service.ports.port | int) -}}
{{- end -}}

{{/*
imagePullSecrets from global values (for subchart usage).
Reads .Values.global.imagePullSecrets set by the parent chart.
*/}}
{{/*
imagePullSecrets for a pod spec: a component-local list (or the chart-level
one) merged (union) with global.imagePullSecrets. One definition, called from
every pod spec -- the merge written twice drifts, and the pod that misses a
semantics change fails ImagePullBackOff only in the air-gap case the global
exists for.

Usage: {{ include "kagent.imagePullSecrets" (dict "root" $ "local" .Values.controller.imagePullSecrets) }}
*/}}
{{/*
imagePullPolicy for a container: the component's own value, then the chart-level
imagePullPolicy, then global.imagePullPolicy, then IfNotPresent. One definition so
the fallback chain cannot drift between pods.

Usage: {{ include "kagent.imagePullPolicy" (dict "root" $ "local" .Values.controller.image.pullPolicy) }}
*/}}
{{- define "kagent.imagePullPolicy" -}}
{{- .local | default .root.Values.imagePullPolicy | default ((.root.Values.global).imagePullPolicy) | default "IfNotPresent" -}}
{{- end -}}

{{- define "kagent.postgresCertificateSources" -}}
{{- range . }}
- podCertificate:
    signerName: postgres.podcert.ate.dev/identity
    keyType: ECDSAP384
    credentialBundlePath: kagent_{{ . }}_user.pem
    userAnnotations:
      postgres.podcert.ate.dev/username: kagent_{{ . }}_user
{{- end }}
- clusterTrustBundle:
    signerName: servicedns.podcert.ate.dev/identity
    labelSelector:
      matchLabels:
        podcert.ate.dev/canarying: live
    path: trust-bundle.pem
{{- end -}}

{{- define "kagent.imagePullSecrets" -}}
{{- $local := .local | default .root.Values.imagePullSecrets | default list -}}
{{- $merged := concat $local (((.root.Values.global).imagePullSecrets) | default list) | uniq -}}
{{- if $merged -}}
imagePullSecrets:
{{- toYaml $merged | nindent 2 }}
{{- end -}}
{{- end -}}

{{/*
Body of oauth2-proxy's custom sign_in.html template (see
templates/oauth2-proxy-templates.yaml). Kept as its own named template, rather
than inline in that ConfigMap, so oauth2-proxy.extraEnv in values.yaml can hash
the content.

oauth2-proxy renders this as its own Go html/template (not a Helm template) when
it shows the sign-in page to an unauthenticated visitor -- e.g. a request to
/agents/foo is served this page at /oauth2/sign_in?rd=%2Fagents%2Ffoo.
`Redirect` is oauth2-proxy's template variable carrying that original
destination (escaped with a Helm string-literal action so Helm emits it for
oauth2-proxy to evaluate, instead of trying to evaluate it itself). It is
forwarded to kagent's branded /login page.
*/}}
{{- define "kagent.oauth2ProxySignInHTML" -}}
{{- /* The oauth2-proxy checksum renders this without `ui`, so a basePath change alone doesn't roll the pod. */ -}}
{{- $base := trimSuffix "/" ((.Values.ui | default dict).basePath | default "") -}}
<!DOCTYPE html>
<html>
<head>
  <meta http-equiv="refresh" content="0;url={{ $base }}/login?rd={{ "{{" }} or .Redirect "/" | urlquery {{ "}}" }}">
  <script>window.location.href = "{{ $base }}/login?rd={{ "{{" }} or .Redirect "/" | urlquery {{ "}}" }}";</script>
</head>
<body>Redirecting to login...</body>
</html>
{{- end -}}

{{/*
The controller container image. Builds the image root from controller.image and
resolves it through kagent.images.image, so the deployment carries one short
call. The top-level tag wins over the component tag, as it always has.
*/}}
{{- define "kagent.controllerImage" -}}
{{- $root := dict "registry" (.Values.controller.image.registry | default .Values.registry) "repository" .Values.controller.image.repository "tag" (coalesce .Values.tag .Values.controller.image.tag .Chart.Version) -}}
{{- $global := dict "imageRegistry" (include "kagent.globalImageRegistry" .) -}}
{{- include "kagent.images.image" (dict "imageRoot" $root "global" $global) -}}
{{- end -}}

{{/*
global.imageRegistry, normalized. A trailing slash is an easy value to ship
("mirror.example/") and every consumer joins the registry onto a path with its
own "/", so the raw value would render an image reference with a double slash
that fails at pull time. Every template that reads the global goes through
this helper so the tolerance is uniform across the chart.
*/}}
{{- define "kagent.globalImageRegistry" -}}
{{- ((.Values.global).imageRegistry) | default "" | trimSuffix "/" -}}
{{- end -}}

{{- define "kagent.anthropicSandboxManagedEncryptionSecret" -}}
{{- $adapter := .Values.experimentalAnthropicSandboxes -}}
{{- $secretRef := $adapter.credentialEncryptionSecretRef | default dict -}}
{{- if and (kindIs "slice" $adapter.environments) $adapter.environments (not $secretRef.name) -}}
{{- printf "%s-anthropic-sandbox-encryption" (include "kagent.fullname" .) -}}
{{- end -}}
{{- end -}}

{{/*
Rewrite a full image reference onto global.imageRegistry, for values that carry
a whole reference in one string rather than registry/repository/tag keys.
Follows the container runtime's rule for deciding whether the first path
segment is a registry: it is one only when it contains a dot or a colon, is
exactly "localhost", or contains an uppercase letter (a repository path is
lowercase-only, so an uppercase segment can only be a host). A host-carrying
reference has that segment replaced so the mirror sees a stable path; a bare
Docker Hub-style name is prefixed instead. When global.imageRegistry is unset
the reference passes through unchanged.
Call with (dict "root" $ "image" <reference>).
*/}}
{{- define "kagent.mirroredImage" -}}
{{- $ref := .image -}}
{{- $mirror := include "kagent.globalImageRegistry" .root -}}
{{- if and $mirror $ref -}}
  {{- $parts := splitList "/" $ref -}}
  {{- $first := first $parts -}}
  {{- if and (gt (len $parts) 1) (or (contains "." $first) (contains ":" $first) (eq $first "localhost") (ne $first ($first | lower))) -}}
    {{- printf "%s/%s" $mirror (join "/" (rest $parts)) -}}
  {{- else -}}
    {{- printf "%s/%s" $mirror $ref -}}
  {{- end -}}
{{- else -}}
  {{- $ref -}}
{{- end -}}
{{- end -}}

{{/*
The ui container image. Same tag precedence as the controller: the top-level
tag wins over the component tag.
*/}}
{{- define "kagent.uiImage" -}}
{{- $root := dict "registry" (.Values.ui.image.registry | default .Values.registry) "repository" .Values.ui.image.repository "tag" (coalesce .Values.tag .Values.ui.image.tag .Chart.Version) -}}
{{- $global := dict "imageRegistry" (include "kagent.globalImageRegistry" .) -}}
{{- include "kagent.images.image" (dict "imageRoot" $root "global" $global) -}}
{{- end -}}

{{/* "true" when the controller skips migrations and so needs no owner login. */}}
{{- define "kagent.database.skipMigrations" -}}
{{- if dig "database" "skipMigrations" false (.Values.config | default dict) -}}true{{- end -}}
{{- end -}}
