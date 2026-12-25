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
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestConfigurationCRDValidation(t *testing.T) {
	testEnv := &envtest.Environment{
		BinaryAssetsDirectory: envtestAssetsDir(t),
		CRDDirectoryPaths:     []string{crdChartDir(t)},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() { _ = testEnv.Stop() })

	t.Run("publishes only the new API group", func(t *testing.T) {
		discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
		require.NoError(t, err)
		resources, err := discoveryClient.ServerResourcesForGroupVersion("api.kagent.dev/v1alpha3")
		require.NoError(t, err)
		var names []string
		for _, resource := range resources.APIResources {
			require.NotEqual(t, "harnesses/status", resource.Name, "Harness must not expose a status subresource")
			if !strings.Contains(resource.Name, "/") {
				names = append(names, resource.Name)
			}
		}
		require.ElementsMatch(t, []string{"agents", "agenttemplates", "egresspolicies", "harnesses", "modelconfigs", "modelproviderconfigs", "remotemcpservers", "sandboxtemplates"}, names)
		_, err = discoveryClient.ServerResourcesForGroupVersion("kagent.dev/v1alpha3")
		require.True(t, apierrors.IsNotFound(err), "the new CRDs must not publish the legacy group: %v", err)
	})

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, AddToScheme(scheme))
	cl, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: scheme})
	require.NoError(t, err)

	ctx := context.Background()
	const namespace = "configuration-crd-cel"
	require.NoError(t, cl.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))

	for _, scenario := range []struct {
		validation string
		options    []ctrlclient.CreateOption
	}{
		{validation: "default"},
		{validation: "strict", options: []ctrlclient.CreateOption{ctrlclient.FieldValidation("Strict")}},
	} {
		t.Run("Given references as a v1.0.x Go client encodes them, when they are created with "+scenario.validation+" field validation, assert that they are admitted unchanged", func(t *testing.T) {
			// corev1.TypedObjectReference encodes an unset apiGroup as null.
			template := jsonObject(t, namespace, `{"apiVersion":"api.kagent.dev/v1alpha3","kind":"AgentTemplate","metadata":{"generateName":"v1-refs-"},"spec":{
				"modelConfig":{"name":"model"},
				"tools":[{"mcp":{"server":{"apiGroup":null,"kind":"RemoteMCPServer","name":"tools","namespace":""}}}]}}`)
			require.NoError(t, cl.Create(ctx, template, scenario.options...))

			storedTemplate := &AgentTemplate{}
			require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(template), storedTemplate))
			require.Equal(t, &ModelConfigReference{Name: "model"}, storedTemplate.Spec.ModelConfig)
			require.Equal(t, MCPServerReference{Kind: new("RemoteMCPServer"), Name: "tools"}, storedTemplate.Spec.Tools[0].MCP.Server)
		})
	}
	t.Run("Given an MCP server reference without kind, when it is created, assert that the stored reference names RemoteMCPServer", func(t *testing.T) {
		// v1.0.x required kind, so a v1.0.x CRD or Go client needs it on every stored reference.
		for _, ref := range []MCPServerReference{{Name: "tools"}, {Group: new("api.kagent.dev"), Name: "tools"}} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "kindless-mcp-ref-", Namespace: namespace}, Spec: AgentTemplateSpec{
				Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: ref}}},
			}}
			require.NoError(t, cl.Create(ctx, template))
			stored := &AgentTemplate{}
			require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(template), stored))
			want := ref
			want.Kind = new("RemoteMCPServer")
			require.Equal(t, want, stored.Spec.Tools[0].MCP.Server)
		}
	})
	t.Run("Given an MCP server reference to another group, when it omits kind or names RemoteMCPServer, assert that admission rejects it", func(t *testing.T) {
		// The kind default must not admit a group/kind pair that can never resolve.
		for _, ref := range []MCPServerReference{{Group: new("example.com"), Name: "tools"}, {Group: new("example.com"), Kind: new("RemoteMCPServer"), Name: "tools"}} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "foreign-group-mcp-ref-", Namespace: namespace}, Spec: AgentTemplateSpec{
				Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: ref}}},
			}}
			err := cl.Create(ctx, template)
			require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
			require.ErrorContains(t, err, "a group other than api.kagent.dev requires its own kind")
		}
	})
	t.Run("Given the kinds that name catalog entries, when an AgentTemplate that references a catalog model and a catalog MCP server is created, assert that admission stores both references unchanged", func(t *testing.T) {
		// Neither kind is a Kubernetes object, so admission is the only schema check they get.
		model := ModelConfigReference{Kind: new(ModelGroupKind.Kind), Name: "gpt-5"}
		server := MCPServerReference{Kind: new(MCPServerGroupKind.Kind), Name: "github"}
		template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "gateway-refs-", Namespace: namespace}, Spec: AgentTemplateSpec{
			ModelConfig: &model, Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: server}}},
		}}
		require.NoError(t, cl.Create(ctx, template))
		stored := &AgentTemplate{}
		require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(template), stored))
		require.Equal(t, model, *stored.Spec.ModelConfig)
		require.Equal(t, server, stored.Spec.Tools[0].MCP.Server)
	})
	t.Run("Given catalog models whose names are not Kubernetes names, when an AgentTemplate references each, assert that admission stores the name unchanged", func(t *testing.T) {
		for _, name := range []string{"Qwen/Qwen3-32B", "llama3.2:3b", "anthropic.claude-sonnet-4-6-v1:0", "GPT_5"} {
			ref := ModelConfigReference{Kind: new(ModelGroupKind.Kind), Name: name}
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "catalog-name-", Namespace: namespace}, Spec: AgentTemplateSpec{ModelConfig: &ref}}
			require.NoError(t, cl.Create(ctx, template), "catalog model %q", name)
			stored := &AgentTemplate{}
			require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(template), stored))
			require.Equal(t, ref, *stored.Spec.ModelConfig)
		}
	})
	t.Run("Given names that no model can be asked for by, when an AgentTemplate references each, assert that admission rejects it", func(t *testing.T) {
		for _, ref := range []ModelConfigReference{
			{Kind: new(ModelGroupKind.Kind), Name: "claude-*"}, {Kind: new(ModelGroupKind.Kind), Name: "gpt 5"},
			{Name: "Qwen3"}, {Kind: new("ModelConfig"), Name: "llama3.2:3b"},
		} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "invalid-model-name-", Namespace: namespace}, Spec: AgentTemplateSpec{ModelConfig: &ref}}
			require.True(t, apierrors.IsInvalid(cl.Create(ctx, template)), "invalid reference: %+v", ref)
		}
	})
	t.Run("Given a model reference to another group, when it omits kind or names ModelConfig, assert that admission rejects it", func(t *testing.T) {
		for _, ref := range []ModelConfigReference{{Group: new("example.com"), Name: "model"}, {Group: new("example.com"), Kind: new("ModelConfig"), Name: "model"}} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "foreign-group-model-ref-", Namespace: namespace}, Spec: AgentTemplateSpec{ModelConfig: &ref}}
			err := cl.Create(ctx, template)
			require.True(t, apierrors.IsInvalid(err), "want Invalid, got %v", err)
			require.ErrorContains(t, err, "a group other than api.kagent.dev requires its own kind")
		}
	})
	t.Run("model discovery configuration", func(t *testing.T) { testModelDiscoveryValidation(t, cl, namespace) })
	t.Run("Actor JWT credentials", func(t *testing.T) { testActorJWTValidation(t, cl, namespace) })
	t.Run("token exchange credentials", func(t *testing.T) { testTokenExchangeValidation(t, cl, namespace) })
	t.Run("cross namespace references survive admission", func(t *testing.T) {
		for _, ref := range []ModelConfigReference{{Name: "model"}, {Name: "model", Namespace: namespace}, {Name: "model", Namespace: "shared"}, {Group: new("api.kagent.dev"), Name: "model"}, {Group: new("example.com"), Kind: new("Model"), Name: "model"}} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "shared-", Namespace: namespace}, Spec: AgentTemplateSpec{
				ModelConfig: &ref,
				Tools:       []ToolBinding{{MCP: &MCPToolBinding{Server: MCPServerReference{Kind: new("RemoteMCPServer"), Name: "tools", Namespace: ref.Namespace}}}},
			}}
			require.NoError(t, cl.Create(ctx, template))
			stored := &AgentTemplate{}
			require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(template), stored))
			require.Equal(t, ref, *stored.Spec.ModelConfig)
			require.Equal(t, ref.Namespace, stored.Spec.Tools[0].MCP.Server.Namespace)
		}
		for _, ref := range []ModelConfigReference{{Name: "shared/model"}, {Name: "model", Namespace: "bad/namespace"}, {Name: "model", Namespace: "Uppercase"}, {Name: "bad..name"}} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "invalid-ref-", Namespace: namespace}, Spec: AgentTemplateSpec{ModelConfig: &ref}}
			require.True(t, apierrors.IsInvalid(cl.Create(ctx, template)), "invalid reference: %+v", ref)
		}
		for _, ref := range []MCPServerReference{
			{Kind: new("RemoteMCPServer"), Name: ""},
			{Kind: new("RemoteMCPServer"), Name: strings.Repeat("a", 254)},
			{Kind: new("RemoteMCPServer"), Name: "tools", Namespace: strings.Repeat("a", 64)},
			{APIGroup: new("api.kagent.dev"), Kind: new("RemoteMCPServer"), Name: "tools"},
		} {
			template := &AgentTemplate{ObjectMeta: metav1.ObjectMeta{GenerateName: "invalid-mcp-ref-", Namespace: namespace}, Spec: AgentTemplateSpec{
				Tools: []ToolBinding{{MCP: &MCPToolBinding{Server: ref}}},
			}}
			require.True(t, apierrors.IsInvalid(cl.Create(ctx, template)), "invalid MCP reference: %+v", ref)
		}
		model := &ModelConfig{ObjectMeta: metav1.ObjectMeta{GenerateName: "shared-", Namespace: namespace}, Spec: ModelConfigSpec{Provider: ModelProviderOpenAI, Model: "example", AllowedNamespaces: &AllowedNamespaces{From: NamespacesFromAll}}}
		require.NoError(t, cl.Create(ctx, model))
		stored := &ModelConfig{}
		require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(model), stored))
		require.Equal(t, NamespacesFromAll, stored.Spec.AllowedNamespaces.From)
	})

	t.Run("MCP timeout bounds", func(t *testing.T) {
		for _, field := range []string{"timeout", "sseReadTimeout"} {
			for _, value := range []time.Duration{-time.Second, 0, 250 * time.Millisecond, 9223372036 * time.Second, 9223372036*time.Second + 1} {
				server := &RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{GenerateName: "mcp-timeout-", Namespace: namespace},
					Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com"}}
				duration := &metav1.Duration{Duration: value}
				if field == "timeout" {
					server.Spec.Timeout = duration
				} else {
					server.Spec.SseReadTimeout = duration
				}
				err := cl.Create(ctx, server)
				if value <= 0 || value > 9223372036*time.Second {
					require.ErrorContains(t, err, field)
				} else {
					require.NoError(t, err)
				}
			}
		}
	})

	t.Run("MCP token passthrough owns Authorization", func(t *testing.T) {
		for _, test := range []struct {
			name        string
			passthrough bool
			header      string
			wantReject  bool
		}{
			{"passthrough without headers", true, "", false},
			{"passthrough with other header", true, "X-Tenant", false},
			{"passthrough with Authorization", true, "authorization", true},
			{"static Authorization without passthrough", false, "Authorization", false},
		} {
			t.Run(test.name, func(t *testing.T) {
				server := &RemoteMCPServer{ObjectMeta: metav1.ObjectMeta{GenerateName: "mcp-passthrough-", Namespace: namespace},
					Spec: RemoteMCPServerSpec{URL: "https://mcp.example.com", TokenPassthrough: new(test.passthrough)}}
				if test.header != "" {
					server.Spec.HeadersFrom = []ValueRef{{Name: test.header, Value: "value"}}
				}
				err := cl.Create(ctx, server)
				if test.wantReject {
					require.ErrorContains(t, err, "headersFrom cannot set Authorization when tokenPassthrough is enabled")
				} else {
					require.NoError(t, err)
				}
			})
		}
	})

	t.Run("Given an Agent, when its harnessRef is changed, assert that the update is rejected and other edits are accepted", func(t *testing.T) {
		agent := &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "immutable-harness-ref"}, Spec: AgentSpec{Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "behavior"}}, HarnessRef: corev1.LocalObjectReference{Name: "runtime"}}}
		require.NoError(t, cl.Create(ctx, agent))

		agent.Spec.Template.Ref.Name = "other-behavior"
		edited := cl.Update(ctx, agent)
		agent.Spec.HarnessRef.Name = "other-runtime"
		moved := cl.Update(ctx, agent)

		require.NoError(t, edited)
		require.ErrorContains(t, moved, "harnessRef is immutable")
	})

	t.Run("Given a Harness, when its type is changed, assert that the update is rejected and other edits are accepted", func(t *testing.T) {
		harness := validHarness(namespace, "immutable-harness-type", HarnessSpec{Codex: &CodexHarness{}})
		require.NoError(t, cl.Create(ctx, harness))

		harness.Spec.Workload.Image = new("registry.example.com/codex@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
		edited := cl.Update(ctx, harness)
		harness.Spec.Codex, harness.Spec.Claude = nil, &ClaudeHarness{}
		retyped := cl.Update(ctx, harness)

		require.NoError(t, edited)
		require.ErrorContains(t, retyped, "the harness type (kagent, codex, claude, or byo) is immutable")
	})

	t.Run("optional Harness workload", func(t *testing.T) {
		for _, variant := range []struct {
			name string
			spec HarnessSpec
		}{
			{"kagent", HarnessSpec{Kagent: &KagentHarness{}}},
			{"claude", HarnessSpec{Claude: &ClaudeHarness{}}},
			{"codex", HarnessSpec{Codex: &CodexHarness{}}},
			{"byo", HarnessSpec{BYO: &BYOHarness{}}},
		} {
			for _, workload := range []string{"omitted", "empty"} {
				t.Run(variant.name+"/"+workload, func(t *testing.T) {
					harness := validHarness(namespace, "workload-"+variant.name+"-"+workload, *variant.spec.DeepCopy())
					harness.Spec.Workload = HarnessWorkload{}
					harness.SetGroupVersionKind(GroupVersion.WithKind("Harness"))
					data, err := json.Marshal(harness)
					require.NoError(t, err)
					object := &unstructured.Unstructured{}
					require.NoError(t, object.UnmarshalJSON(data))
					_, found, err := unstructured.NestedMap(object.Object, "spec", "workload")
					require.NoError(t, err)
					require.False(t, found, "zero workload must be omitted during serialization")
					if workload == "empty" {
						require.NoError(t, unstructured.SetNestedMap(object.Object, map[string]any{}, "spec", "workload"))
					}
					err = cl.Create(ctx, object)
					if variant.name == "byo" {
						require.ErrorContains(t, err, "BYO harnesses must specify workload.image")
						require.ErrorContains(t, err, "BYO harnesses must specify workload.command")
					} else {
						require.NoError(t, err)
						require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(object), harness))
						require.Equal(t, HarnessWorkload{}, harness.Spec.Workload)
					}
				})
			}
		}
	})

	t.Run("Harness rejects empty workload command and args", func(t *testing.T) {
		for _, field := range []string{"command", "args"} {
			t.Run(field, func(t *testing.T) {
				harness := validHarness(namespace, "empty-"+field, HarnessSpec{Kagent: &KagentHarness{}})
				harness.SetGroupVersionKind(GroupVersion.WithKind("Harness"))
				data, err := json.Marshal(harness)
				require.NoError(t, err)
				object := &unstructured.Unstructured{}
				require.NoError(t, object.UnmarshalJSON(data))
				require.NoError(t, unstructured.SetNestedStringSlice(object.Object, []string{}, "spec", "workload", field))
				err = cl.Create(ctx, object)
				require.ErrorContains(t, err, "spec.workload."+field+" in body should have at least 1 items")
			})
		}
	})

	t.Run("Harness image defaulting", func(t *testing.T) {
		for _, variant := range []struct {
			name string
			spec HarnessSpec
		}{
			{"kagent", HarnessSpec{Kagent: &KagentHarness{}}},
			{"claude", HarnessSpec{Claude: &ClaudeHarness{}}},
			{"codex", HarnessSpec{Codex: &CodexHarness{}}},
			{"byo", HarnessSpec{BYO: &BYOHarness{}, Workload: HarnessWorkload{Command: []string{"/app"}}}},
		} {
			for _, imageCase := range []struct {
				name  string
				image *string
			}{
				{"omitted", nil},
				{"empty", new("")},
				{"tagged", new("registry/runtime:latest")},
				{"pinned", new("registry/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")},
			} {
				t.Run(fmt.Sprintf("%s/%s", variant.name, imageCase.name), func(t *testing.T) {
					harness := validHarness(namespace, fmt.Sprintf("image-%s-%s", variant.name, imageCase.name), *variant.spec.DeepCopy())
					harness.Spec.Workload.Image = imageCase.image
					err := cl.Create(ctx, harness)
					if imageCase.name == "omitted" && variant.name == "byo" {
						require.ErrorContains(t, err, "BYO harnesses must specify workload.image")
					} else if imageCase.name == "empty" || imageCase.name == "tagged" {
						require.ErrorContains(t, err, "workload.image")
					} else {
						require.NoError(t, err)
						require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(harness), harness))
						require.Equal(t, imageCase.image, harness.Spec.Workload.Image)
					}
				})
			}
		}
	})

	t.Run("Given a Harness that adds and drops capabilities, when it is created, assert that both lists are stored", func(t *testing.T) {
		harness := validHarness(namespace, "capabilities", HarnessSpec{
			Kagent: &KagentHarness{},
			SecurityContext: &HarnessSecurityContext{Capabilities: &HarnessCapabilities{
				Add: []corev1.Capability{"SETUID", "SETGID"}, Drop: []corev1.Capability{"ALL"},
			}},
		})
		want := harness.Spec.SecurityContext.DeepCopy()

		require.NoError(t, cl.Create(ctx, harness))

		stored := &Harness{}
		require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(harness), stored))
		require.Equal(t, want, stored.Spec.SecurityContext)
	})

	manyCapabilities := make([]corev1.Capability, 65)
	for i := range manyCapabilities {
		manyCapabilities[i] = corev1.Capability(fmt.Sprintf("NAME_%d", i))
	}
	for _, scenario := range []struct {
		name, id     string
		capabilities HarnessCapabilities
		want         string
	}{
		{
			name: "adds a capability Substrate does not allow", id: "add-not-allowed",
			capabilities: HarnessCapabilities{Add: []corev1.Capability{"SETUID", "NET_ADMIN"}},
			want:         `Unsupported value: "NET_ADMIN"`,
		},
		{
			name: "adds ALL", id: "add-all",
			capabilities: HarnessCapabilities{Add: []corev1.Capability{"ALL"}},
			want:         `Unsupported value: "ALL"`,
		},
		{
			name: "adds a capability twice", id: "add-twice",
			capabilities: HarnessCapabilities{Add: []corev1.Capability{"SETUID", "SETUID"}},
			want:         `Duplicate value: "SETUID"`,
		},
		{
			name: "drops a capability twice", id: "drop-twice",
			capabilities: HarnessCapabilities{Drop: []corev1.Capability{"KILL", "KILL"}},
			want:         `Duplicate value: "KILL"`,
		},
		{
			name: "drops more capabilities than Substrate accepts", id: "drop-too-many",
			capabilities: HarnessCapabilities{Drop: manyCapabilities},
			want:         "must have at most 64 items",
		},
	} {
		t.Run("Given a Harness that "+scenario.name+", when it is created, assert that admission rejects it", func(t *testing.T) {
			harness := validHarness(namespace, "capabilities-"+scenario.id, HarnessSpec{
				Kagent:          &KagentHarness{},
				SecurityContext: &HarnessSecurityContext{Capabilities: &scenario.capabilities},
			})

			err := cl.Create(ctx, harness)

			require.ErrorContains(t, err, scenario.want)
		})
	}

	t.Run("Given a Harness that drops a name that is not a Linux capability, when it is created, assert that it is stored for Substrate to judge", func(t *testing.T) {
		harness := validHarness(namespace, "capabilities-drop-unknown", HarnessSpec{
			Kagent:          &KagentHarness{},
			SecurityContext: &HarnessSecurityContext{Capabilities: &HarnessCapabilities{Drop: []corev1.Capability{"NOT_A_CAPABILITY"}}},
		})

		require.NoError(t, cl.Create(ctx, harness))
	})

	t.Run("Harness runtime resources", func(t *testing.T) {
		createHarness := func(t *testing.T, name string, resources map[string]any) (*unstructured.Unstructured, error) {
			t.Helper()
			harness := validHarness(namespace, name, HarnessSpec{Kagent: &KagentHarness{}})
			harness.SetGroupVersionKind(GroupVersion.WithKind("Harness"))
			data, err := json.Marshal(harness)
			require.NoError(t, err)
			object := &unstructured.Unstructured{}
			require.NoError(t, object.UnmarshalJSON(data))
			require.NoError(t, unstructured.SetNestedMap(object.Object, resources, "spec", "resources"))
			return object, cl.Create(ctx, object)
		}
		quantity := func(value *resource.Quantity) string {
			if value == nil {
				return ""
			}
			return value.String()
		}

		for i, scenario := range []struct {
			name       string
			resources  map[string]any
			wantCPU    string
			wantMemory string
		}{
			{
				name:      "Given a kagent Harness, when it is created with CPU and memory limits, assert that both limits are stored",
				resources: map[string]any{"cpu": "500m", "memory": "2Gi"},
				wantCPU:   "500m", wantMemory: "2Gi",
			},
			{
				name:      "Given a kagent Harness, when it is created with an integer CPU limit, assert that only the CPU limit is stored",
				resources: map[string]any{"cpu": int64(2)},
				wantCPU:   "2",
			},
		} {
			t.Run(scenario.name, func(t *testing.T) {
				object, err := createHarness(t, fmt.Sprintf("resources-accepted-%d", i), scenario.resources)
				require.NoError(t, err)
				stored := &Harness{}
				require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(object), stored))
				require.NotNil(t, stored.Spec.Resources)
				require.Equal(t, scenario.wantCPU, quantity(stored.Spec.Resources.CPU))
				require.Equal(t, scenario.wantMemory, quantity(stored.Spec.Resources.Memory))
			})
		}

		for i, scenario := range []struct {
			name       string
			resources  map[string]any
			wantReject string
		}{
			{
				name:       "Given a kagent Harness, when it is created with a zero CPU limit, assert that admission rejects it",
				resources:  map[string]any{"cpu": "0"},
				wantReject: "cpu must be positive",
			},
			{
				name:       "Given a kagent Harness, when it is created with a negative memory limit, assert that admission rejects it",
				resources:  map[string]any{"memory": "-1Gi"},
				wantReject: "memory must be positive",
			},
		} {
			t.Run(scenario.name, func(t *testing.T) {
				_, err := createHarness(t, fmt.Sprintf("resources-rejected-%d", i), scenario.resources)
				require.ErrorContains(t, err, scenario.wantReject)
			})
		}
	})

	cases := []struct {
		name       string
		object     ctrlclient.Object
		wantReject string
	}{
		{
			name:       "Harness requires one runtime",
			object:     validHarness(namespace, "harness-no-runtime", HarnessSpec{}),
			wantReject: "exactly one of the fields in [kagent codex claude byo] must be set",
		},
		{
			name: "Harness rejects multiple runtimes",
			object: validHarness(namespace, "harness-two-runtimes", HarnessSpec{
				Kagent: &KagentHarness{},
				Codex:  &CodexHarness{},
			}),
			wantReject: "exactly one of the fields in [kagent codex claude byo] must be set",
		},
		{
			name: "Harness rejects tag-only image",
			object: validHarness(namespace, "harness-tagged-image", HarnessSpec{
				Kagent:   &KagentHarness{},
				Workload: HarnessWorkload{Image: new("registry.example.com/kagent:latest")},
			}),
			wantReject: "spec.workload.image",
		},
		{
			name: "Harness memory requires a model reference",
			object: validHarness(namespace, "harness-empty-memory-model", HarnessSpec{
				Kagent: &KagentHarness{Memory: &KagentHarnessMemory{}},
			}),
			wantReject: "spec.kagent.memory.modelConfigRef.name",
		},
		{
			name: "valid kagent memory Harness",
			object: validHarness(namespace, "valid-memory-harness", HarnessSpec{
				Kagent: &KagentHarness{Memory: &KagentHarnessMemory{
					ModelConfigRef: ModelConfigReference{Name: "embedding-model"}, TTLDays: 7,
				}},
			}),
		},
		{
			name: "valid Harness",
			object: validHarness(namespace, "valid-harness", HarnessSpec{
				Claude: &ClaudeHarness{},
				Env:    []RuntimeEnvVar{{Name: "EMPTY", Value: ""}},
			}),
		},
		{
			name: "valid BYO Harness",
			object: validHarness(namespace, "valid-byo-harness", HarnessSpec{
				BYO:      &BYOHarness{},
				Workload: HarnessWorkload{Command: []string{"/agent"}},
			}),
		},
		{
			name: "BYO Harness requires workload command",
			object: validHarness(namespace, "byo-missing-command", HarnessSpec{
				BYO: &BYOHarness{},
			}),
			wantReject: "BYO harnesses must specify workload.command",
		},
		{
			name: "Claude Harness rejects workload command",
			object: validHarness(namespace, "claude-command", HarnessSpec{
				Claude:   &ClaudeHarness{},
				Workload: HarnessWorkload{Command: []string{"/bin/sh"}},
			}),
			wantReject: "Claude harnesses do not support workload.command or workload.args",
		},
		{
			name: "Codex Harness rejects workload args",
			object: validHarness(namespace, "codex-args", HarnessSpec{
				Codex:    &CodexHarness{},
				Workload: HarnessWorkload{Args: []string{"--flag"}},
			}),
			wantReject: "Codex harnesses do not support workload.command or workload.args",
		},
		{
			name: "valid kagent Harness with workload command",
			object: validHarness(namespace, "kagent-command", HarnessSpec{
				Kagent:   &KagentHarness{},
				Workload: HarnessWorkload{Command: []string{"/agent"}, Args: []string{"serve"}},
			}),
		},
		{
			name:       "AgentTemplate tool requires one source",
			object:     validAgentTemplate(namespace, "template-empty-tool", []ToolBinding{{}}),
			wantReject: "exactly one of the fields in [mcp subAgent] must be set",
		},
		{
			name: "AgentTemplate tool rejects two sources",
			object: validAgentTemplate(namespace, "template-two-tools", []ToolBinding{{
				MCP: &MCPToolBinding{
					Server: MCPServerReference{Kind: new("RemoteMCPServer"), Name: "tools"},
					Tools:  []string{"search"},
				},
				SubAgent: &SubAgentToolBinding{
					Name: "helper", Description: "delegate work", TemplateRef: &corev1.LocalObjectReference{Name: "helper"},
				},
			}}),
			wantReject: "exactly one of the fields in [mcp subAgent] must be set",
		},
		{
			name: "AgentTemplate accepts a subagent template reference",
			object: validAgentTemplate(namespace, "valid-subagent", []ToolBinding{{SubAgent: &SubAgentToolBinding{
				Name: "review", Description: "Review code", TemplateRef: &corev1.LocalObjectReference{Name: "review-context"},
			}}}),
		},
		{
			name:   "valid AgentTemplate",
			object: validAgentTemplate(namespace, "valid-template", nil),
		},
		{
			name:   "AgentTemplate permits omitted ModelConfig",
			object: &AgentTemplate{ObjectMeta: metav1.ObjectMeta{Name: "model-free-template", Namespace: namespace}},
		},
		{
			name: "AgentTemplate rejects empty ModelConfig reference",
			object: &AgentTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: "empty-model-reference", Namespace: namespace},
				Spec:       AgentTemplateSpec{ModelConfig: &ModelConfigReference{}},
			},
			wantReject: "spec.modelConfig.name",
		},
		{
			name:       "AgentTemplate rejects outputSchemaStrict true without a schema",
			object:     unstructuredStrictTemplate(namespace, "strict-true-no-schema", true, nil, nil),
			wantReject: "outputSchemaStrict requires outputSchema or outputSchemaFrom",
		},
		{
			name:   "AgentTemplate accepts outputSchemaStrict false without a schema",
			object: unstructuredStrictTemplate(namespace, "strict-false-no-schema", false, nil, nil),
		},
		{
			name:   "AgentTemplate accepts outputSchemaStrict false with outputSchema",
			object: unstructuredStrictTemplate(namespace, "strict-false-schema", false, &apiextensionsv1.JSON{Raw: []byte(`{"type":"object"}`)}, nil),
		},
		{
			name:   "AgentTemplate accepts outputSchemaStrict true with outputSchemaFrom",
			object: unstructuredStrictTemplate(namespace, "strict-true-schema-from", true, nil, &ConfigMapKeyReference{Name: "schemas", Key: "output.json"}),
		},
		{
			name:   "AgentTemplate accepts an AsTool subagent",
			object: subAgentTemplate(namespace, "subagent-call", SubAgentModeAsTool),
		},
		{
			name:   "AgentTemplate accepts a Handoff subagent",
			object: subAgentTemplate(namespace, "subagent-handoff", SubAgentModeHandoff),
		},
		{
			name:   "AgentTemplate accepts a subagent without mode",
			object: subAgentTemplate(namespace, "subagent-default", ""),
		},
		{
			name:       "AgentTemplate rejects an unknown subagent mode",
			object:     subAgentTemplate(namespace, "subagent-isolated", SubAgentMode("Isolated")),
			wantReject: "Unsupported value",
		},
		{
			name: "AgentTemplate admits other MCP server kinds for the controller to reject",
			object: validAgentTemplate(namespace, "other-mcp-kind", []ToolBinding{{
				MCP: &MCPToolBinding{Server: MCPServerReference{Group: new("example.com"), Kind: new("Service"), Name: "tools"}},
			}}),
		},
		{
			name: "Harness compaction requires a strategy",
			object: compactionHarness(namespace, "compaction-no-strategy", KagentHarnessCompaction{
				Summarizer: &KagentHarnessSummarizer{PromptTemplate: "Summarize.\n\n{conversation_history}"},
			}),
			wantReject: "at least one of the fields in [compactionInterval tokenThreshold] must be set",
		},
		{
			name:       "Harness compaction pairs tokenThreshold with eventRetentionSize",
			object:     compactionHarness(namespace, "compaction-threshold-alone", KagentHarnessCompaction{TokenThreshold: new(50000)}),
			wantReject: "tokenThreshold and eventRetentionSize must be specified together",
		},
		{
			name: "Harness compaction overlap requires an interval",
			object: compactionHarness(namespace, "compaction-overlap-alone", KagentHarnessCompaction{
				TokenThreshold: new(50000), EventRetentionSize: new(10), OverlapSize: new(2),
			}),
			wantReject: "overlapSize requires compactionInterval",
		},
		{
			name: "Harness summarizer prompt needs the history placeholder",
			object: compactionHarness(namespace, "compaction-prompt-without-history", KagentHarnessCompaction{
				CompactionInterval: new(5), Summarizer: &KagentHarnessSummarizer{PromptTemplate: "Summarize."},
			}),
			wantReject: "promptTemplate must contain {conversation_history}",
		},
		{
			name: "Harness rejects empty summarizer ModelConfig reference",
			object: compactionHarness(namespace, "compaction-empty-summarizer-model", KagentHarnessCompaction{
				CompactionInterval: new(5), Summarizer: &KagentHarnessSummarizer{ModelConfigRef: &ModelConfigReference{}},
			}),
			wantReject: "spec.kagent.compaction.summarizer.modelConfigRef.name",
		},
		{
			name: "valid Harness compaction",
			object: compactionHarness(namespace, "compaction-valid", KagentHarnessCompaction{
				CompactionInterval: new(5), OverlapSize: new(2), TokenThreshold: new(50000), EventRetentionSize: new(10),
				Summarizer: &KagentHarnessSummarizer{
					ModelConfigRef: &ModelConfigReference{Name: "summarizer"}, PromptTemplate: "Summarize.\n\n{conversation_history}",
				},
			}),
		},
		{
			name:   "valid SandboxTemplate",
			object: sandboxTemplateForValidation(namespace, "valid-sandbox-template", nil),
		},
		{
			name:       "SandboxTemplate requires an immutable image",
			object:     sandboxTemplateForValidation(namespace, "sandbox-tagged-image", func(spec *SandboxTemplateSpec) { spec.Workload.Image = "example.com/guest:latest" }),
			wantReject: "spec.workload.image",
		},
		{
			name:       "SandboxTemplate requires a worker pool",
			object:     sandboxTemplateForValidation(namespace, "sandbox-empty-pool", func(spec *SandboxTemplateSpec) { spec.Substrate.WorkerPoolRef.Name = "" }),
			wantReject: "spec.substrate.workerPoolRef.name",
		},
		{
			name:   "SandboxTemplate accepts a WorkerPool in another namespace",
			object: sandboxTemplateForValidation(namespace, "sandbox-pool-namespace", func(spec *SandboxTemplateSpec) { spec.Substrate.WorkerPoolRef.Namespace = "kagent-workers" }),
		},
		{
			name:       "SandboxTemplate rejects an invalid WorkerPool namespace",
			object:     sandboxTemplateForValidation(namespace, "sandbox-invalid-pool-namespace", func(spec *SandboxTemplateSpec) { spec.Substrate.WorkerPoolRef.Namespace = "Team_A" }),
			wantReject: "spec.substrate.workerPoolRef.namespace",
		},
		{
			name:       "SandboxTemplate rejects an invalid WorkerPool name",
			object:     sandboxTemplateForValidation(namespace, "sandbox-invalid-pool-name", func(spec *SandboxTemplateSpec) { spec.Substrate.WorkerPoolRef.Name = "Bad_Name" }),
			wantReject: "spec.substrate.workerPoolRef.name",
		},
		{
			name:       "SandboxTemplate rejects whitespace in snapshot location",
			object:     sandboxTemplateForValidation(namespace, "sandbox-invalid-location", func(spec *SandboxTemplateSpec) { spec.Substrate.SnapshotPolicy.Location = "bad location" }),
			wantReject: "spec.substrate.snapshotPolicy.location",
		},
		{
			name:   "SandboxTemplate allows empty literal environment values",
			object: sandboxTemplateForValidation(namespace, "sandbox-empty-literal", func(spec *SandboxTemplateSpec) { spec.Env = []RuntimeEnvVar{{Name: "EMPTY", Value: ""}} }),
		},
		{
			name: "SandboxTemplate rejects duplicate environment names",
			object: sandboxTemplateForValidation(namespace, "sandbox-duplicate-env", func(spec *SandboxTemplateSpec) {
				spec.Env = []RuntimeEnvVar{{Name: "LANG", Value: ""}, {Name: "LANG", Value: ""}}
			}),
			wantReject: "Duplicate value",
		},
	}

	for _, tc := range []struct {
		name       string
		binding    SubAgentToolBinding
		wantReject string
	}{
		{name: "template-ref", binding: SubAgentToolBinding{TemplateRef: &corev1.LocalObjectReference{Name: "context"}}},
		{name: "missing-template-ref", wantReject: "templateRef: Required value"},
		{name: "empty-template-ref", binding: SubAgentToolBinding{TemplateRef: &corev1.LocalObjectReference{}}, wantReject: "templateRef.name must not be empty"},
	} {
		for _, inline := range []bool{false, true} {
			name := fmt.Sprintf("subagent-%s-inline-%t", tc.name, inline)
			t.Run(name, func(t *testing.T) {
				binding := tc.binding.DeepCopy()
				binding.Name, binding.Description = "review", "Review code"
				template := validAgentTemplate(namespace, name, []ToolBinding{{SubAgent: binding}})
				var object ctrlclient.Object = template
				if inline {
					object = &Agent{ObjectMeta: template.ObjectMeta, Spec: AgentSpec{
						Template:   AgentTemplateSource{Inline: &template.Spec},
						HarnessRef: corev1.LocalObjectReference{Name: "runner"},
					}}
				}
				err := cl.Create(ctx, object)
				if tc.wantReject != "" {
					require.ErrorContains(t, err, tc.wantReject)
					return
				}
				require.NoError(t, err)
				// Read back through the API so pruning a reference cannot masquerade as acceptance.
				require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(object), object))
				if agent, ok := object.(*Agent); ok {
					require.Equal(t, binding, agent.Spec.Template.Inline.Tools[0].SubAgent)
				} else {
					require.Equal(t, binding, object.(*AgentTemplate).Spec.Tools[0].SubAgent)
				}
			})
		}
	}

	for _, inlineTemplate := range []bool{false, true} {
		name := fmt.Sprintf("agent-inline-template-%t", inlineTemplate)
		spec := AgentSpec{
			HarnessRef: corev1.LocalObjectReference{Name: "runner"},
		}
		if inlineTemplate {
			spec.Template.Inline = &AgentTemplateSpec{}
		} else {
			spec.Template.Ref = &corev1.LocalObjectReference{Name: "behavior"}
		}
		t.Run(name, func(t *testing.T) {
			agent := &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: spec}
			require.NoError(t, cl.Create(ctx, agent))

			both := agent.DeepCopy()
			both.Name += "-both"
			both.ResourceVersion, both.UID = "", ""
			both.Spec.Template = AgentTemplateSource{
				Inline: &AgentTemplateSpec{}, Ref: &corev1.LocalObjectReference{Name: "behavior"},
			}
			require.ErrorContains(t, cl.Create(ctx, both), "exactly one of the fields in [inline ref] must be set")

			neither := agent.DeepCopy()
			neither.Name += "-neither"
			neither.ResourceVersion, neither.UID = "", ""
			neither.Spec.Template = AgentTemplateSource{}
			require.ErrorContains(t, cl.Create(ctx, neither), "exactly one of the fields in [inline ref] must be set")
		})
	}
	for _, field := range []string{"template", "harnessRef"} {
		spec := map[string]any{
			"template":   map[string]any{"ref": map[string]any{"name": "behavior"}},
			"harnessRef": map[string]any{"name": "runner"},
		}
		delete(spec, field)
		object := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": GroupVersion.String(), "kind": "Agent",
			"metadata": map[string]any{"namespace": namespace, "name": "missing-" + field},
			"spec":     spec,
		}}
		require.ErrorContains(t, cl.Create(ctx, object), field+": Required value")
	}
	for _, tc := range []struct {
		name string
		spec AgentSpec
		want string
	}{
		{
			name: "template",
			spec: AgentSpec{Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{}}, HarnessRef: corev1.LocalObjectReference{Name: "runner"}},
			want: "ref.name must not be empty",
		},
		{
			name: "harness",
			spec: AgentSpec{Template: AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: "behavior"}}},
			want: "harnessRef.name must not be empty",
		},
	} {
		require.ErrorContains(t, cl.Create(ctx, &Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "empty-" + tc.name + "-ref"}, Spec: tc.spec}), tc.want)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := cl.Create(ctx, tc.object)
			if tc.wantReject == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantReject)
		})
	}

	t.Run("egress policies", func(t *testing.T) { testEgressPolicyValidation(t, cl, namespace) })
	t.Run("workspace sources", func(t *testing.T) { testWorkspaceValidation(t, cl, namespace) })
	t.Run("MCP credential headers", func(t *testing.T) { testMCPCredentialHeaderValidation(t, cl, namespace) })

	t.Run("literal runtime environment", func(t *testing.T) {
		harness := validHarness(namespace, "env-harness", HarnessSpec{Kagent: &KagentHarness{}})
		for _, resource := range []struct {
			kind   string
			object ctrlclient.Object
			path   []string
		}{
			{kind: "Harness", object: harness, path: []string{"spec", "env"}},
			{kind: "SandboxTemplate", object: sandboxTemplateForValidation(namespace, "env-sandbox", nil), path: []string{"spec", "env"}},
		} {
			for _, tc := range []struct {
				name       string
				entry      map[string]any
				wantReject string
			}{
				{name: "literal", entry: map[string]any{"name": "LANG", "value": "C.UTF-8"}},
				{name: "empty", entry: map[string]any{"name": "LANG", "value": ""}},
				{name: "missing", entry: map[string]any{"name": "LANG"}, wantReject: "value: Required value"},
				{name: "null", entry: map[string]any{"name": "LANG", "value": nil}, wantReject: "value: Required value"},
				{name: "credential", entry: map[string]any{"name": "TOKEN", "credentialRef": map[string]any{"name": "auth", "key": "token"}}, wantReject: "unknown field"},
				{name: "literal-and-credential", entry: map[string]any{"name": "TOKEN", "value": "", "credentialRef": map[string]any{"name": "auth", "key": "token"}}, wantReject: "unknown field"},
			} {
				t.Run(resource.kind+"/"+tc.name, func(t *testing.T) {
					data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(resource.object)
					require.NoError(t, err)
					object := &unstructured.Unstructured{Object: data}
					object.SetAPIVersion(GroupVersion.String())
					object.SetKind(resource.kind)
					object.SetName(object.GetName() + "-" + tc.name)
					require.NoError(t, unstructured.SetNestedSlice(data, []any{tc.entry}, resource.path...))
					err = cl.Create(ctx, object, &ctrlclient.CreateOptions{FieldValidation: metav1.FieldValidationStrict})
					if tc.wantReject != "" {
						require.ErrorContains(t, err, tc.wantReject)
						return
					}
					require.NoError(t, err)
					require.NoError(t, cl.Get(ctx, ctrlclient.ObjectKeyFromObject(object), object))
					entries, found, err := unstructured.NestedSlice(object.Object, resource.path...)
					require.NoError(t, err)
					require.True(t, found)
					require.Equal(t, []any{tc.entry}, entries)
				})
			}
		}
	})
}

func sandboxTemplateForValidation(namespace, name string, mutate func(*SandboxTemplateSpec)) *SandboxTemplate {
	spec := SandboxTemplateSpec{
		Workload:  SandboxTemplateWorkload{Image: "registry.example.com/guest@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		Substrate: RuntimeSubstratePolicy{WorkerPoolRef: WorkerPoolReference{Name: "default"}, SnapshotPolicy: RuntimeSnapshotPolicy{Location: "s3://snapshots"}},
	}
	if mutate != nil {
		mutate(&spec)
	}
	return &SandboxTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: spec}
}

func validHarness(namespace, name string, overrides HarnessSpec) *Harness {
	if overrides.Workload.Image == nil {
		overrides.Workload.Image = new("registry.example.com/kagent@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	}
	if overrides.Substrate.WorkerPoolRef.Name == "" {
		overrides.Substrate.WorkerPoolRef.Name = "default"
	}
	if overrides.Substrate.SnapshotPolicy.Location == "" {
		overrides.Substrate.SnapshotPolicy.Location = "gs://snapshots/kagent"
	}
	return &Harness{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Spec: overrides}
}

func validAgentTemplate(namespace, name string, tools []ToolBinding) *AgentTemplate {
	return &AgentTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: AgentTemplateSpec{
			ModelConfig: &ModelConfigReference{Name: "default"},
			Tools:       tools,
		},
	}
}

func subAgentTemplate(namespace, name string, mode SubAgentMode) *AgentTemplate {
	return validAgentTemplate(namespace, name, []ToolBinding{{SubAgent: &SubAgentToolBinding{
		Name: "reviewer", Description: "Reviews work.", TemplateRef: &corev1.LocalObjectReference{Name: "reviewer"}, Mode: mode,
	}}})
}

func unstructuredStrictTemplate(namespace, name string, strict bool, schema *apiextensionsv1.JSON, schemaFrom *ConfigMapKeyReference) ctrlclient.Object {
	template := validAgentTemplate(namespace, name, nil)
	template.Spec.OutputSchema = schema
	template.Spec.OutputSchemaFrom = schemaFrom
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(template)
	if err != nil {
		panic(err)
	}
	object := &unstructured.Unstructured{Object: data}
	object.SetAPIVersion(GroupVersion.String())
	object.SetKind("AgentTemplate")
	if err := unstructured.SetNestedField(data, strict, "spec", "outputSchemaStrict"); err != nil {
		panic(err)
	}
	return object
}

// jsonObject keeps fields the Go types no longer have, so they still reach the API server.
func jsonObject(t *testing.T, namespace, raw string) *unstructured.Unstructured {
	t.Helper()
	object := &unstructured.Unstructured{}
	require.NoError(t, object.UnmarshalJSON([]byte(raw)))
	object.SetNamespace(namespace)
	return object
}

func compactionHarness(namespace, name string, compaction KagentHarnessCompaction) *Harness {
	return validHarness(namespace, name, HarnessSpec{Kagent: &KagentHarness{Compaction: &compaction}})
}
