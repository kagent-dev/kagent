/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha3

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// KagentHarness configures the kagent runtime adapter.
type KagentHarness struct {
	// Memory enables long-term memory for agents using this Harness.
	// +optional
	Memory *KagentHarnessMemory `json:"memory,omitempty"`

	// Compaction summarizes older session events so the prompt stays small as
	// a conversation grows. Omitted leaves the history uncompacted.
	// +optional
	Compaction *KagentHarnessCompaction `json:"compaction,omitempty"`
}

// KagentHarnessCompaction selects the compaction strategies and the model that
// writes the summaries. The sliding window (compactionInterval, overlapSize)
// summarizes each group of completed invocations; tail retention
// (tokenThreshold, eventRetentionSize) bounds the prompt by summarizing
// everything but the most recent events once the prompt grows past a token
// count. At least one strategy must be configured.
// +kubebuilder:validation:AtLeastOneOf=compactionInterval;tokenThreshold
// +kubebuilder:validation:XValidation:rule="has(self.tokenThreshold) == has(self.eventRetentionSize)",message="tokenThreshold and eventRetentionSize must be specified together"
// +kubebuilder:validation:XValidation:rule="!has(self.overlapSize) || has(self.compactionInterval)",message="overlapSize requires compactionInterval"
type KagentHarnessCompaction struct {
	// CompactionInterval is the number of new user-initiated invocations that,
	// once fully represented in the session, triggers a sliding-window
	// compaction of those invocations.
	// +kubebuilder:validation:Minimum=1
	// +optional
	CompactionInterval *int `json:"compactionInterval,omitempty"`
	// OverlapSize is the number of already-compacted invocations pulled back
	// into the next sliding window so consecutive summaries overlap.
	// +kubebuilder:validation:Minimum=0
	// +optional
	OverlapSize *int `json:"overlapSize,omitempty"`
	// TokenThreshold is the prompt token count at which tail-retention
	// compaction summarizes the history before the next model call.
	// +kubebuilder:validation:Minimum=1
	// +optional
	TokenThreshold *int `json:"tokenThreshold,omitempty"`
	// EventRetentionSize is the number of most recent events that tail
	// retention keeps uncompacted.
	// +kubebuilder:validation:Minimum=1
	// +optional
	EventRetentionSize *int `json:"eventRetentionSize,omitempty"`
	// Summarizer selects the model and prompt that write the summaries.
	// Omitted summarizes with the agent's own model and the runtime's default
	// prompt.
	// +optional
	Summarizer *KagentHarnessSummarizer `json:"summarizer,omitempty"`
}

// KagentHarnessSummarizer configures the model that summarizes compacted events.
// +kubebuilder:validation:XValidation:rule="!has(self.promptTemplate) || self.promptTemplate.contains('{conversation_history}')",message="promptTemplate must contain {conversation_history}"
type KagentHarnessSummarizer struct {
	// ModelConfigRef references the ModelConfig (defaulting to the Harness namespace) that
	// writes the summaries. Omitted uses the agent's own model.
	// +optional
	ModelConfigRef *ModelConfigReference `json:"modelConfigRef,omitempty"`
	// PromptTemplate replaces the runtime's default summarization prompt. It
	// must contain {conversation_history}, which the runtime replaces with the
	// rendered events.
	// +kubebuilder:validation:MinLength=1
	// +optional
	PromptTemplate string `json:"promptTemplate,omitempty"`
}

// KagentHarnessMemory configures kagent's long-term memory service.
type KagentHarnessMemory struct {
	// ModelConfigRef references the embedding ModelConfig (defaulting to the Harness namespace).
	// +required
	ModelConfigRef ModelConfigReference `json:"modelConfigRef"`

	// TTLDays controls how many days a stored memory entry remains valid.
	// +kubebuilder:validation:Minimum=1
	// +optional
	TTLDays int `json:"ttlDays,omitempty"`
}

// CodexHarness selects the Codex runtime adapter.
type CodexHarness struct{}

// ClaudeHarness selects the Claude runtime adapter.
type ClaudeHarness struct{}

// BYOHarness selects an image that implements kagent's private A2A contract.
type BYOHarness struct{}

// HarnessWorkload identifies the immutable runtime image used by a Harness.
type HarnessWorkload struct {
	// Image overrides the release's built-in runtime image. Supported by all
	// harnesses and required by byo. It must be an OCI image reference pinned
	// by sha256 digest.
	// +kubebuilder:validation:Pattern=`^[^[:space:]@]+@sha256:[a-f0-9]{64}$`
	// +optional
	Image *string `json:"image,omitempty"`

	// Command overrides the image entrypoint. Supported by kagent and byo
	// harnesses and required by byo; claude and codex harnesses reject it.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Command []string `json:"command,omitempty"`

	// Args overrides the image command arguments. Supported by kagent and byo
	// harnesses; claude and codex harnesses reject it.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Args []string `json:"args,omitempty"`

	// ToolImages lists digest-pinned OCI images the controller mounts read-only
	// at /opt/kagent/tools/<name> in every runtime. KAGENT_TOOL_PATHS carries
	// the colon-joined /opt/kagent/tools/<name>/bin directories in list order;
	// each runtime appends them to PATH after the image's own binaries.
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	// +optional
	ToolImages []HarnessToolImage `json:"toolImages,omitempty"`
}

// HarnessToolImage is one read-only image volume added to the runtime container.
type HarnessToolImage struct {
	// Name selects the mount directory /opt/kagent/tools/<name>. It must be a
	// DNS label of at most 58 characters: the controller prefixes it with
	// "tool-" to form the volume name, which is itself limited to 63.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=58
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +required
	Name string `json:"name"`

	// OCI is the image reference pinned by sha256 digest. Tags are not resolved.
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[^[:space:]@]+@sha256:[a-f0-9]{64}$`
	// +required
	OCI string `json:"oci"`
}

// HarnessCapabilities adds and drops Linux capabilities, with the fields of a
// Kubernetes container's securityContext.capabilities. The lists are our own so
// that they can carry the limits Substrate enforces.
type HarnessCapabilities struct {
	// Add lists capabilities granted on top of the actor's default set. Only
	// the names Substrate lets a container add are accepted.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Enum=AUDIT_WRITE;CHOWN;DAC_OVERRIDE;FOWNER;FSETID;KILL;NET_BIND_SERVICE;SETFCAP;SETGID;SETPCAP;SETUID;SYS_CHROOT
	// +optional
	Add []corev1.Capability `json:"add,omitempty"`

	// Drop lists capabilities removed from the actor's default set, named
	// without the CAP_ prefix. ALL removes the whole set.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Drop []corev1.Capability `json:"drop,omitempty"`
}

// HarnessSecurityContext sets the security options of each actor that runs an
// agent on a Harness.
type HarnessSecurityContext struct {
	// Capabilities adds and drops Linux capabilities relative to the actor's
	// default set. Drop applies first, so dropping ALL and adding names gives
	// exactly those names.
	//
	// What the runtime's process holds depends on the user its image runs as.
	// A process that runs as root, as a BYO image or a workload image
	// override may, holds the resulting capabilities itself. The built-in
	// runtimes do not run as root, so their process holds none of them: the
	// capabilities bound what a setuid-root program it starts can gain, such
	// as newuidmap for a rootless container engine. The non-root behaviour was
	// verified on the gVisor sandbox class only.
	// +optional
	Capabilities *HarnessCapabilities `json:"capabilities,omitempty"`
}

// HarnessResources sets the compute limits of each runtime started from a
// Harness. Substrate requires both limits; an omitted limit uses the
// controller's runtimeDefaults value.
type HarnessResources struct {
	// CPU limits the CPU of each runtime. Omitted uses runtimeDefaults.cpu.
	// +kubebuilder:validation:XValidation:rule="quantity(string(self)).isGreaterThan(quantity('0'))",message="cpu must be positive"
	// +optional
	CPU *resource.Quantity `json:"cpu,omitempty"`

	// Memory limits the memory of each runtime. Omitted uses
	// runtimeDefaults.memory.
	// +kubebuilder:validation:XValidation:rule="quantity(string(self)).isGreaterThan(quantity('0'))",message="memory must be positive"
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`
}

// HarnessSpec defines a reusable runtime and its infrastructure policy.
//
// Workload fields that only some adapters support are enforced here, one rule
// per adapter constraint, each written as "if adapter, then workload constraint".
//
// The adapter is immutable. Each adapter keeps a conversation in its own format,
// so a Session written under one cannot continue under another.
//
// +kubebuilder:validation:ExactlyOneOf=kagent;codex;claude;byo
// +kubebuilder:validation:XValidation:rule="has(self.kagent) == has(oldSelf.kagent) && has(self.codex) == has(oldSelf.codex) && has(self.claude) == has(oldSelf.claude) && has(self.byo) == has(oldSelf.byo)",message="the harness type (kagent, codex, claude, or byo) is immutable"
// +kubebuilder:validation:XValidation:rule="!has(self.byo) || (has(self.workload) && has(self.workload.image))",message="BYO harnesses must specify workload.image"
// +kubebuilder:validation:XValidation:rule="!has(self.byo) || (has(self.workload) && has(self.workload.command))",message="BYO harnesses must specify workload.command"
// +kubebuilder:validation:XValidation:rule="!has(self.claude) || !has(self.workload) || (!has(self.workload.command) && !has(self.workload.args))",message="Claude harnesses do not support workload.command or workload.args"
// +kubebuilder:validation:XValidation:rule="!has(self.codex) || !has(self.workload) || (!has(self.workload.command) && !has(self.workload.args))",message="Codex harnesses do not support workload.command or workload.args"
type HarnessSpec struct {
	// +optional
	Kagent *KagentHarness `json:"kagent,omitempty"`

	// +optional
	Codex *CodexHarness `json:"codex,omitempty"`

	// +optional
	Claude *ClaudeHarness `json:"claude,omitempty"`

	// +optional
	BYO *BYOHarness `json:"byo,omitempty"`

	// Workload overrides the built-in runtime image and its command. BYO requires it.
	// +optional
	Workload HarnessWorkload `json:"workload,omitzero"`

	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +listType=map
	// +listMapKey=name
	Env []RuntimeEnvVar `json:"env,omitempty"`

	// SecurityContext sets the security options of actors started from this Harness.
	// +optional
	SecurityContext *HarnessSecurityContext `json:"securityContext,omitempty"`

	// Resources overrides the controller's runtimeDefaults CPU and memory limits
	// for runtimes started from this Harness.
	// +optional
	Resources *HarnessResources `json:"resources,omitempty"`

	// +required
	Substrate RuntimeSubstratePolicy `json:"substrate"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=harnesses,singular=harness,categories=kagent
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// Harness defines a reusable agent runtime and infrastructure policy.
type Harness struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec HarnessSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// HarnessList contains a list of Harness resources.
type HarnessList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Harness `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, &Harness{}, &HarnessList{})
		return nil
	})
}
