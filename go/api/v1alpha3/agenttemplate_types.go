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
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// PromptLibraryLabel marks a same-namespace ConfigMap as a prompt library
// managed through the PromptTemplate API when set to "true". Any other value,
// or no label, leaves the ConfigMap outside the API. Prompt template data
// sources may include any same-namespace ConfigMap, labeled or not.
const PromptLibraryLabel = "kagent.dev/prompt-library"

// AgentTemplatePromptTemplateSpec enables Go template rendering and ConfigMap includes.
type AgentTemplatePromptTemplateSpec struct {
	// DataSources are same-namespace ConfigMaps available to include("source/key").
	// +optional
	// +kubebuilder:validation:MaxItems=20
	// +listType=map
	// +listMapKey=name
	DataSources []AgentTemplatePromptSource `json:"dataSources,omitempty"`
}

// AgentTemplatePromptSource makes a same-namespace ConfigMap available to a prompt template.
type AgentTemplatePromptSource struct {
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`
	// Alias is the name used by include. The ConfigMap name is used when omitted.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Alias string `json:"alias,omitempty"`
}

// MCPToolBinding binds tools from an authorized MCP server.
type MCPToolBinding struct {
	// Server is the MCP server that provides the tools.
	// +required
	Server MCPServerReference `json:"server"`
	// Tools optionally limits which server tools are exposed. An omitted or empty
	// list exposes every tool. Harnesses that cannot enforce a partial selection
	// may expose the whole server and report a warning.
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:items:MinLength=1
	// +listType=set
	// +optional
	Tools []string `json:"tools,omitempty"`
	// RequireApproval pauses before each invocation of a tool exposed by this
	// binding. It applies to the selected tools, or to every server tool when
	// Tools is omitted or empty.
	// +optional
	RequireApproval bool `json:"requireApproval,omitempty"`
	// AllowedHeaders names headers copied from the caller's A2A request to each
	// request this binding sends to the MCP server. Names match case-insensitively,
	// and a header the caller omits is not sent. The gateway passes the runtime
	// only the headers some binding of the Agent lists, and the runtime sends them
	// only on requests made during a tool listing or call. Credential, identity,
	// framing, proxy, trace, MCP protocol and kagent routing headers cannot be
	// listed. Static headers and tokenPassthrough on the server take precedence.
	// Only the kagent and BYO harnesses support this field.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:XValidation:rule="self.matches('^[A-Za-z0-9][A-Za-z0-9.-]*$')",message="allowedHeaders entries must be header names of letters, digits, '-' or '.'"
	// +kubebuilder:validation:items:XValidation:rule="!(self.lowerAscii() in ['authorization', 'proxy-authorization', 'proxy-authenticate', 'cookie', 'host', 'x-user-id', 'x-share-token', 'a2a-extensions', 'content-type', 'content-length', 'connection', 'transfer-encoding', 'te', 'trailer', 'upgrade', 'keep-alive', 'accept', 'last-event-id', 'forwarded', 'x-real-ip', 'true-client-ip', 'baggage', 'traceparent', 'tracestate']) && !['x-kagent-', 'ate-', 'grpc-', 'mcp-', 'x-forwarded-', 'x-envoy-'].exists(p, self.lowerAscii().startsWith(p)) && !self.lowerAscii().endsWith('-bin')",message="this header cannot be forwarded from the caller"
	// +listType=set
	// +optional
	AllowedHeaders []string `json:"allowedHeaders,omitempty"`
}

// SubAgentMode selects how the parent invokes the subagent.
// +kubebuilder:validation:Enum=Handoff;AsTool
type SubAgentMode string

const (
	// SubAgentModeHandoff hands the conversation to the subagent in the
	// parent's Session. The parent transfers control and the subagent answers in
	// the same history. It is the default.
	SubAgentModeHandoff SubAgentMode = "Handoff"
	// SubAgentModeAsTool calls the subagent as a tool in an ADK session of its
	// own, seeded with a copy of the parent's state. The subagent never sees the
	// parent's history, parallel calls cannot interfere, its state writes are not
	// copied back, and it cannot pause for human input, so its MCP tools cannot
	// require approval. An MCP URL elicitation fails the call.
	SubAgentModeAsTool SubAgentMode = "AsTool"
)

// SubAgentToolBinding exposes a same-namespace AgentTemplate as a logical tool.
type SubAgentToolBinding struct {
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`
	// Description tells the parent when to route work to this binding.
	// +kubebuilder:validation:MinLength=1
	// +required
	Description string `json:"description"`
	// TemplateRef selects a Shared subagent compiled into the parent's runtime using its Harness.
	// +kubebuilder:validation:XValidation:rule="has(self.name) && self.name != ''",message="templateRef.name must not be empty"
	// +required
	TemplateRef *corev1.LocalObjectReference `json:"templateRef"`
	// Mode selects how the parent runs the subagent. Omitting it selects Handoff.
	// AsTool returns each call's result to the parent from a fresh in-memory ADK
	// session in the same Actor. An MCP request for URL elicitation fails the
	// call. The Go ADK implements this mode. BYO images
	// must implement the binding themselves.
	// +optional
	Mode SubAgentMode `json:"mode,omitempty"`

	// Deferred until Dedicated subagents can create and invoke their own Session.
	// AgentRef *corev1.LocalObjectReference `json:"agentRef,omitempty"`
}

// ToolBinding selects exactly one MCP or subagent tool source.
// +kubebuilder:validation:ExactlyOneOf=mcp;subAgent
type ToolBinding struct {
	// +optional
	MCP *MCPToolBinding `json:"mcp,omitempty"`
	// +optional
	SubAgent *SubAgentToolBinding `json:"subAgent,omitempty"`
}

// AgentTemplateSkill identifies one standalone skill and its immutable source.
type AgentTemplateSkill struct {
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`
	// +required
	Source ArtifactSource `json:"source"`
}

// GitArtifact identifies immutable content at a full Git commit ID.
type GitArtifact struct {
	// +kubebuilder:validation:Pattern=`^https?://[^[:space:]]+$`
	// +kubebuilder:validation:MinLength=1
	// +required
	URL string `json:"url"`
	// +kubebuilder:validation:Pattern=`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`
	// +required
	Commit string `json:"commit"`
}

// S3Object identifies one immutable S3 object version.
type S3Object struct {
	// Endpoint is the HTTP(S) endpoint of an AWS or S3-compatible service.
	// +kubebuilder:validation:Pattern=`^https?://[^[:space:]]+$`
	// +required
	Endpoint string `json:"endpoint"`
	// +kubebuilder:validation:MinLength=1
	// +required
	Bucket string `json:"bucket"`
	// +kubebuilder:validation:MinLength=1
	// +required
	Key string `json:"key"`
	// +kubebuilder:validation:MinLength=1
	// +required
	VersionID string `json:"versionId"`
	// Region is used for request signing when required by the service.
	// +optional
	Region string `json:"region,omitempty"`
}

// BucketArtifact selects the supported object-store provider.
type BucketArtifact struct {
	// +required
	S3 S3Object `json:"s3"`
}

// ArtifactSource selects exactly one immutable artifact.
// +kubebuilder:validation:ExactlyOneOf=oci;git;bucket
// +kubebuilder:validation:XValidation:rule="!has(self.path) || (!self.path.startsWith('/') && !self.path.split('/').exists(p, p == '..'))",message="path must be relative and must not contain '..' segments"
type ArtifactSource struct {
	// OCI is a digest-pinned image reference.
	// +kubebuilder:validation:Pattern=`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`
	// +optional
	OCI string `json:"oci,omitempty"`
	// +optional
	Git *GitArtifact `json:"git,omitempty"`
	// +optional
	Bucket *BucketArtifact `json:"bucket,omitempty"`
	// Path selects a directory within the immutable artifact.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path,omitempty"`
}

// PluginBundle selects Agent Skills from one immutable Agent Plugins package.
type PluginBundle struct {
	// +required
	Source ArtifactSource `json:"source"`
	// An empty selection enables nothing.
	// +kubebuilder:validation:MaxItems=50
	// +kubebuilder:validation:items:MinLength=1
	// +listType=set
	// +optional
	Skills []string `json:"skills,omitempty"`
}

// AgentTemplateSpec defines portable agent behavior.
// +kubebuilder:validation:AtMostOneOf=systemPrompt;systemPromptFrom
// +kubebuilder:validation:AtMostOneOf=outputSchema;outputSchemaFrom
// +kubebuilder:validation:XValidation:rule="!has(self.outputSchemaStrict) || !self.outputSchemaStrict || has(self.outputSchema) || has(self.outputSchemaFrom)",message="outputSchemaStrict requires outputSchema or outputSchemaFrom"
type AgentTemplateSpec struct {
	// ModelConfig is required by managed harnesses and optional for BYO harnesses.
	// +optional
	ModelConfig *ModelConfigReference `json:"modelConfig,omitempty"`
	// +optional
	Description string `json:"description,omitempty"`
	// +optional
	SystemPrompt string `json:"systemPrompt,omitempty"`
	// SystemPromptFrom references prompt text in a same-namespace ConfigMap.
	// +optional
	SystemPromptFrom *ConfigMapKeyReference `json:"systemPromptFrom,omitempty"`
	// OutputSchema constrains successful terminal output when this template is
	// compiled as the root agent.
	// +optional
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	OutputSchema *apiextensionsv1.JSON `json:"outputSchema,omitempty"`
	// OutputSchemaFrom references a JSON Schema stored as JSON in a
	// same-namespace ConfigMap key.
	// +optional
	OutputSchemaFrom *ConfigMapKeyReference `json:"outputSchemaFrom,omitempty"`
	// OutputSchemaStrict tells OpenAI, Azure OpenAI, and Foundry (openai format)
	// to limit generation to the output schema. kagent then checks the schema
	// against OpenAI's strict mode rules on every provider.
	// +optional
	OutputSchemaStrict bool `json:"outputSchemaStrict,omitempty"`
	// +optional
	PromptTemplate *AgentTemplatePromptTemplateSpec `json:"promptTemplate,omitempty"`
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Tools []ToolBinding `json:"tools,omitempty"`
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=name
	// +optional
	Skills []AgentTemplateSkill `json:"skills,omitempty"`
	// +kubebuilder:validation:MaxItems=20
	// +optional
	Plugins []PluginBundle `json:"plugins,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=agenttemplates,singular=agenttemplate,categories=kagent
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// AgentTemplate defines portable agent behavior.
type AgentTemplate struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec AgentTemplateSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// AgentTemplateList contains AgentTemplate resources.
type AgentTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentTemplate `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, &AgentTemplate{}, &AgentTemplateList{})
		return nil
	})
}
