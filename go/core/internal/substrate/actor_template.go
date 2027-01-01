package substrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/kagent-dev/kagent/go/api/bootstrap"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/core/internal/image"
	"github.com/kagent-dev/kagent/go/core/internal/translator"
	"github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/pkg/toolpath"
	"github.com/kagent-dev/kagent/go/pkg/tracing"
	"github.com/kagent-dev/kagent/go/pkg/workspace"
)

const (
	workerPoolNameLabelKey      = "kagent.dev/worker-pool-name"
	workerPoolNamespaceLabelKey = "kagent.dev/worker-pool-namespace"
	defaultContainerName        = "kagent"
	durableDataVolume           = "data"
	durableDataMount            = "/data"
	// Matches EnvVar.value's maxLength in Substrate's ateapi.proto.
	maxEnvironmentValueRunes = 32768
	// Allow bootstrap and harness startup around checkout. The deployment's
	// actor workflow deadline must also allow image download and boot time.
	workspaceWakeupTimeoutSeconds = int32((workspace.StartupTimeout + time.Minute) / time.Second)
)

const egressTrustVolume = "egress-trust"
const egressTrustMount = "/run/kagent/egress"

const actorIdentityVolume = "actor-identity"
const actorIdentityMount = "/run/kagent/identity"

// Tool image volumes carry a prefix so a tool named like a built-in volume
// cannot collide with it.
const toolImageVolumePrefix = "tool-"

var egressTrustEnvironment = map[string]struct{}{
	"SSL_CERT_FILE": {}, "SSL_CERT_DIR": {}, "REQUESTS_CA_BUNDLE": {}, "AWS_CA_BUNDLE": {},
	"NODE_EXTRA_CA_CERTS": {}, "CURL_CA_BUNDLE": {}, "GIT_SSL_CAINFO": {},
}

// ActorTemplateForRevision constructs the immutable ate-api resource for a
// compiled revision and its immutable bootstrap bundle.
// It performs no reads or writes, which makes it safe to use
// inside a KRT transformation.
// clusterDomain is the cluster DNS domain; preparation egress allows the
// control plane's name under it.
func ActorTemplateForRevision(spec *translator.Revision, revisionID translator.RevisionID, bundle *runtimev1.BootstrapBundle, clusterDomain string) (*ateapipb.ActorTemplate, error) {
	if revisionID.IsZero() {
		return nil, fmt.Errorf("runtime revision ID is required")
	}
	workerKey := types.NamespacedName{Namespace: spec.WorkerPoolNamespace, Name: spec.WorkerPoolName}
	name := revisionActorTemplateName(spec.AgentName, revisionID)
	if err := bootstrap.ValidateBundle(bundle); err != nil {
		return nil, err
	}
	if bundle.Revision != revisionID.String() {
		return nil, fmt.Errorf("bootstrap revision mismatch")
	}
	descriptor := bootstrap.Descriptor{FormatVersion: bootstrap.FormatVersion, ControlPlaneURL: spec.ControlPlaneURL, Revision: revisionID.String(), SHA256: bundle.Sha256}
	if err := descriptor.Validate(); err != nil {
		return nil, err
	}
	descriptorJSON, err := json.Marshal(descriptor)
	if err != nil {
		return nil, fmt.Errorf("encode bootstrap descriptor: %w", err)
	}
	goldenPolicy, err := bootstrapEgressPolicy(spec.Namespace, spec.ControlPlaneURL, clusterDomain, spec.GoldenAccess)
	if err != nil {
		return nil, err
	}

	environment := withServiceVersion(append([]corev1.EnvVar(nil), spec.Environment...), revisionID.Short())
	// The systemInfo trustBundle volume below projects the gateway CA. These
	// variables tell each TLS client to trust it; mounting the file alone does
	// not configure trust. The gateway intercepts HTTPS even without credentials.
	for _, variable := range environment {
		if variable.Name == bootstrap.Environment || variable.Name == "KAGENT_CONFIG_JSON" || variable.Name == "KAGENT_AGENT_CARD_JSON" {
			return nil, fmt.Errorf("runtime environment %q conflicts with runtime bootstrap", variable.Name)
		}
		if _, owned := egressTrustEnvironment[variable.Name]; owned {
			return nil, fmt.Errorf("runtime environment %q conflicts with gateway trust", variable.Name)
		}
		if variable.Name == toolpath.EnvName {
			return nil, fmt.Errorf("runtime environment %q is reserved for tool images", variable.Name)
		}
	}
	for _, name := range []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "AWS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO"} {
		environment = append(environment, corev1.EnvVar{Name: name, Value: egressTrustMount + "/trust-bundle.pem"})
	}
	environment = append(environment, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: egressTrustMount})
	toolVolumes, toolMounts, toolNames, err := toolImageVolumes(spec.ToolImages)
	if err != nil {
		return nil, err
	}
	if len(toolNames) > 0 {
		environment = append(environment, corev1.EnvVar{Name: toolpath.EnvName, Value: toolpath.JoinBinDirs(toolNames)})
	}
	environment = append(environment,
		corev1.EnvVar{Name: bootstrap.Environment, Value: string(descriptorJSON)},
	)
	actorEnv, err := actorTemplateEnvFromPodEnv(environment)
	if err != nil {
		return nil, err
	}
	if len(actorEnv) > 32 {
		return nil, fmt.Errorf("runtime revision has %d environment variables; Substrate supports at most 32", len(actorEnv))
	}
	resources, err := actorResources(spec.CPU, spec.Memory)
	if err != nil {
		return nil, err
	}

	template := &ateapipb.ActorTemplate{
		GoldenEgressPolicy: goldenPolicy,
		Metadata:           &ateapipb.ResourceMetadata{Atespace: spec.Namespace, Name: name},
		Resources:          resources,
		Containers: []*ateapipb.Container{{
			Name:    defaultContainerName,
			Image:   spec.Image,
			Command: append([]string(nil), spec.Command...),
			Args:    append([]string(nil), spec.Args...),
			Env:     actorEnv,
			WakeupProbe: &ateapipb.WakeupProbe{HttpGet: &ateapipb.HttpGetAction{
				Path: "/readyz",
				Port: 8081,
			}, TimeoutSeconds: 30},
			VolumeMounts: append([]*ateapipb.VolumeMount{
				{Name: durableDataVolume, MountPath: durableDataMount},
				{Name: egressTrustVolume, MountPath: egressTrustMount},
				{Name: actorIdentityVolume, MountPath: actorIdentityMount},
			}, toolMounts...),
		}},
		WorkerSelector: workerSelectorForPool(workerKey),
		SnapshotConfig: &ateapipb.SnapshotConfig{
			StorageLocation:   spec.SnapshotLocation,
			PreferredFidelity: ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES,
			// Pin the server default so immutable comparison survives creation.
			GoldenSnapshotConfig: &ateapipb.GoldenSnapshotConfig{Mode: ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_ENABLED},
		},
		Volumes: append([]*ateapipb.Volume{
			{Name: durableDataVolume, DurableDir: &ateapipb.DurableDirVolumeSource{}},
			// Substrate regenerates this projection on Run and Restore. A fork
			// therefore routes storage calls as its own actor, never its source.
			{Name: actorIdentityVolume, SystemInfo: &ateapipb.SystemInfoVolumeSource{DataSources: []*ateapipb.SystemInfoDataSource{
				{ActorMetadata: &ateapipb.ActorMetadataDataSource{Items: []*ateapipb.ActorMetadataItem{
					{Field: ateapipb.ActorMetadataField_ACTOR_METADATA_FIELD_NAME, Path: "name"},
				}}},
			}}},
			{Name: egressTrustVolume, SystemInfo: &ateapipb.SystemInfoVolumeSource{DataSources: []*ateapipb.SystemInfoDataSource{
				{TrustBundle: &ateapipb.TrustBundleDataSource{Names: []string{"egress-mitm.ate.dev"}, Path: "trust-bundle.pem"}},
			}}},
		}, toolVolumes...),
	}
	for i, image := range spec.SkillImages {
		name := fmt.Sprintf("skill-%d", i)
		template.Volumes = append(template.Volumes, &ateapipb.Volume{
			Name: name, Image: &ateapipb.ImageVolumeSource{Reference: string(image)},
		})
		template.Containers[0].VolumeMounts = append(template.Containers[0].VolumeMounts, &ateapipb.VolumeMount{
			Name: name, MountPath: image.MountPath(),
		})
	}
	securityContext, err := actorSecurityContext(spec.AddCapabilities, spec.DropCapabilities)
	if err != nil {
		return nil, err
	}
	template.Containers[0].SecurityContext = securityContext
	if spec.GoldenAccess != nil {
		template.Containers[0].WakeupProbe.TimeoutSeconds = workspaceWakeupTimeoutSeconds
	}
	if len(template.Volumes) > 32 || len(template.Containers[0].VolumeMounts) > 32 {
		return nil, fmt.Errorf("runtime revision has %d volumes and %d container mounts; Substrate supports at most 32 volumes and 32 mounts per container", len(template.Volumes), len(template.Containers[0].VolumeMounts))
	}
	return template, nil
}

// toolImageVolumes projects each tool image as a read-only image volume mounted
// under toolpath.MountRoot. The CRD validates the entries; the check here keeps
// a hand-built revision on the same contract Substrate enforces.
func toolImageVolumes(images []translator.ToolImage) ([]*ateapipb.Volume, []*ateapipb.VolumeMount, []string, error) {
	var volumes []*ateapipb.Volume
	var mounts []*ateapipb.VolumeMount
	var names []string
	seen := make(map[string]struct{}, len(images))
	for _, tool := range images {
		if errs := validation.IsDNS1123Label(tool.Name); len(errs) > 0 {
			return nil, nil, nil, fmt.Errorf("tool image name %q: %s", tool.Name, strings.Join(errs, "; "))
		}
		if _, duplicate := seen[tool.Name]; duplicate {
			return nil, nil, nil, fmt.Errorf("tool image name %q is listed twice", tool.Name)
		}
		seen[tool.Name] = struct{}{}
		if !image.IsDigestPinned(tool.Reference) {
			return nil, nil, nil, fmt.Errorf("tool image %q must be pinned by sha256 digest", tool.Name)
		}
		volumeName := toolImageVolumePrefix + tool.Name
		volumes = append(volumes, &ateapipb.Volume{Name: volumeName, Image: &ateapipb.ImageVolumeSource{Reference: tool.Reference}})
		mounts = append(mounts, &ateapipb.VolumeMount{Name: volumeName, MountPath: toolpath.MountPath(tool.Name)})
		names = append(names, tool.Name)
	}
	return volumes, mounts, names, nil
}

// ActorTemplateSpecEqual compares the client-owned immutable fields of two
// templates, excluding server-owned metadata and golden-snapshot status.
func ActorTemplateSpecEqual(left, right *ateapipb.ActorTemplate) bool {
	return proto.Equal(actorTemplateSpec(left), actorTemplateSpec(right))
}

// ActorTemplateSpecDigest hashes the same fields ActorTemplateSpecEqual compares,
// so a stored digest can recognize a recreated template without its UID.
func ActorTemplateSpecDigest(template *ateapipb.ActorTemplate) (string, error) {
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(actorTemplateSpec(template))
	if err != nil {
		return "", fmt.Errorf("encode ActorTemplate spec: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func actorTemplateSpec(template *ateapipb.ActorTemplate) *ateapipb.ActorTemplate {
	if template == nil {
		return nil
	}
	return &ateapipb.ActorTemplate{
		Metadata: &ateapipb.ResourceMetadata{
			Atespace: template.GetMetadata().GetAtespace(),
			Name:     template.GetMetadata().GetName(),
		},
		WorkerSelector:     template.GetWorkerSelector(),
		Containers:         template.GetContainers(),
		Volumes:            template.GetVolumes(),
		SnapshotConfig:     template.GetSnapshotConfig(),
		Resources:          template.GetResources(),
		GoldenEgressPolicy: template.GetGoldenEgressPolicy(),
	}
}

// withServiceVersion stamps the revision on the runtime resource. The revision
// digests the environment, so the compiler cannot render it.
func withServiceVersion(environment []corev1.EnvVar, version string) []corev1.EnvVar {
	for index, variable := range environment {
		if variable.Name == env.OTELResourceAttributes.Name() {
			if variable.ValueFrom == nil {
				environment[index].Value = tracing.MergeResourceAttributes(variable.Value, []attribute.KeyValue{semconv.ServiceVersion(version)})
			}
			return environment
		}
	}
	return append(environment, corev1.EnvVar{Name: env.OTELResourceAttributes.Name(), Value: tracing.MergeResourceAttributes("", []attribute.KeyValue{semconv.ServiceVersion(version)})})
}

func revisionActorTemplateName(agentName string, revision translator.RevisionID) string {
	// Twelve digest characters keep names readable while the full digest remains
	// the database identity and immutable-content check.
	base := truncateDNS1123(agentName)
	base = truncateDNS1123To(base, 50)
	return base + "-" + revision.Short()
}

func workerSelectorForPool(pool types.NamespacedName) *ateapipb.Selector {
	// Substrate matches worker labels across the entire fleet and never checks
	// them against the pool's namespace. Placement therefore stays within the
	// referenced pool's namespace only while every pool's labels name its own.
	return &ateapipb.Selector{MatchLabels: map[string]string{
		workerPoolNameLabelKey:      pool.Name,
		workerPoolNamespaceLabelKey: pool.Namespace,
	}}
}

func truncateDNS1123(value string) string {
	return truncateDNS1123To(value, 63)
}

func truncateDNS1123To(value string, limit int) string {
	value = strings.ToLower(strings.ReplaceAll(value, "_", "-"))
	if len(value) > limit {
		value = strings.TrimRight(value[:limit], "-")
	}
	return value
}

func actorTemplateEnvFromPodEnv(environment []corev1.EnvVar) ([]*ateapipb.EnvVar, error) {
	// Only non-secret literals and SDK placeholders may cross this boundary.
	result := make([]*ateapipb.EnvVar, 0, len(environment))
	seen := make(map[string]struct{}, len(environment))
	for _, value := range environment {
		if value.Name == "" {
			continue
		}
		if value.ValueFrom != nil {
			return nil, fmt.Errorf("runtime environment variable %q is not resolved to a literal value", value.Name)
		}
		if _, exists := seen[value.Name]; exists {
			continue
		}
		if size := utf8.RuneCountInString(value.Value); size > maxEnvironmentValueRunes {
			return nil, fmt.Errorf("environment variable %q is %d characters; Substrate supports at most %d", value.Name, size, maxEnvironmentValueRunes)
		}
		seen[value.Name] = struct{}{}
		result = append(result, &ateapipb.EnvVar{Name: value.Name, Value: value.Value})
	}
	return result, nil
}

// addableCapabilities are the capabilities Substrate lets a container add. They
// mirror AllowedAddCapabilities in Substrate's internal/resources package, which
// cannot be imported; recheck them when Substrate is upgraded.
var addableCapabilities = []string{
	"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL",
	"NET_BIND_SERVICE", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT",
}

// maxDroppedCapabilities is the most names Substrate accepts in a capability list.
const maxDroppedCapabilities = 64

// actorSecurityContext refuses capabilities Substrate would reject, so the
// Agent's status can name them: Substrate's own rejection is not copied into
// status. An added name must be one Substrate allows. A dropped name is only
// checked for its spelling; whether it is a Linux capability is left to
// Substrate.
func actorSecurityContext(add, drop []string) (*ateapipb.SecurityContext, error) {
	// Existing templates have no security context. An empty one would make
	// them differ from what is compiled now.
	if len(add) == 0 && len(drop) == 0 {
		return nil, nil
	}
	for _, name := range add {
		if !slices.Contains(addableCapabilities, name) {
			return nil, fmt.Errorf("capability %q cannot be added; Substrate allows %s", name, strings.Join(addableCapabilities, ", "))
		}
	}
	if len(drop) > maxDroppedCapabilities {
		return nil, fmt.Errorf("%d capabilities are dropped; Substrate supports at most %d", len(drop), maxDroppedCapabilities)
	}
	for _, name := range drop {
		if strings.HasPrefix(name, "CAP_") || name != strings.ToUpper(name) {
			return nil, fmt.Errorf("capability %q cannot be dropped; name it in upper case without the CAP_ prefix, or use ALL", name)
		}
	}
	return &ateapipb.SecurityContext{Capabilities: &ateapipb.Capabilities{
		Add:  append([]string(nil), add...),
		Drop: append([]string(nil), drop...),
	}}, nil
}

// actorResources enforces the required limits at the Substrate boundary.
func actorResources(cpu, memory string) (*ateapipb.ResourceRequirements, error) {
	cpuQuantity, err := resource.ParseQuantity(cpu)
	if err != nil || cpuQuantity.Sign() <= 0 || cpuQuantity.Cmp(resource.MustParse("999999m")) > 0 {
		return nil, fmt.Errorf("invalid runtime cpu limit %q", cpu)
	}
	memoryQuantity, err := resource.ParseQuantity(memory)
	if err != nil || memoryQuantity.Sign() <= 0 || memoryQuantity.Cmp(*resource.NewQuantity(math.MaxInt64, resource.DecimalSI)) > 0 {
		return nil, fmt.Errorf("invalid runtime memory limit %q", memory)
	}
	return &ateapipb.ResourceRequirements{Limits: &ateapipb.Resources{
		CpuMillicores: cpuQuantity.MilliValue(),
		MemoryBytes:   memoryQuantity.Value(),
	}}, nil
}
