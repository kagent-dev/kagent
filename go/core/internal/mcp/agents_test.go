package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiauthorization "github.com/kagent-dev/kagent/go/api/authorization"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func testAgentService(t *testing.T) *kubecrud.Service[*v1alpha3.Agent, *v1alpha3.AgentList] {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	return kubecrud.NewService(kube, auth.NoopAuthorizer{}, &v1alpha3.Agent{}, &v1alpha3.AgentList{}, "Agent")
}

func testAgentTemplateService(t *testing.T) *kubecrud.Service[*v1alpha3.AgentTemplate, *v1alpha3.AgentTemplateList] {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha3.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	return kubecrud.NewService(kube, auth.NoopAuthorizer{}, &v1alpha3.AgentTemplate{}, &v1alpha3.AgentTemplateList{}, "AgentTemplate")
}

func TestListAgents(t *testing.T) {
	all := apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAll}
	visible := apiauthorization.AuthorizationScope{
		Kind: apiauthorization.ScopeAnyOf,
		AnyOf: []apiauthorization.ScopeClause{{All: []apiauthorization.ScopePredicate{
			{Attribute: apiauthorization.AttributeNamespace, Operator: apiauthorization.ScopeIn, Values: []string{"team-a"}},
			{Attribute: apiauthorization.AttributeName, Operator: apiauthorization.ScopeIn, Values: []string{"a", "c"}},
		}}},
	}
	a, b, c := agentReference{Namespace: "team-a", Name: "a"}, agentReference{Namespace: "team-a", Name: "b"}, agentReference{Namespace: "team-a", Name: "c"}
	other := agentReference{Namespace: "team-b", Name: "a"}
	afterA := base64.RawURLEncoding.EncodeToString([]byte("team-a/a"))
	for _, test := range []struct {
		name      string
		scope     apiauthorization.AuthorizationScope
		scopeErr  error
		input     listAgentsInput
		want      listAgentsOutput
		wantError bool
	}{
		{name: "all namespaces", scope: all, want: listAgentsOutput{Agents: []agentReference{a, b, c, other}}},
		{name: "namespace filter", scope: all, input: listAgentsInput{Namespace: "team-b"}, want: listAgentsOutput{Agents: []agentReference{other}}},
		{name: "empty namespace", scope: all, input: listAgentsInput{Namespace: "empty"}, want: listAgentsOutput{Agents: []agentReference{}}},
		{name: "scope filters before paging", scope: visible, input: listAgentsInput{PageSize: 1}, want: listAgentsOutput{Agents: []agentReference{a}, NextPageToken: afterA}},
		{name: "continue authorized page", scope: visible, input: listAgentsInput{PageSize: 1, PageToken: afterA}, want: listAgentsOutput{Agents: []agentReference{c}}},
		{name: "namespace cannot widen scope", scope: visible, input: listAgentsInput{Namespace: "team-b"}, want: listAgentsOutput{Agents: []agentReference{}}},
		{name: "no permission", scope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeNone}, want: listAgentsOutput{Agents: []agentReference{}}},
		{name: "malformed scope", scope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAnyOf}, wantError: true},
		{name: "scope error", scopeErr: errors.New("authorization unavailable"), wantError: true},
		{name: "invalid page token", scope: all, input: listAgentsInput{PageToken: "invalid"}, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha3.AddToScheme(scheme))
			// No Session or readiness status is needed to discover an Agent.
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				&v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: c.Namespace, Name: c.Name}},
				&v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: other.Namespace, Name: other.Name}},
				&v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: b.Namespace, Name: b.Name}},
				&v1alpha3.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: a.Namespace, Name: a.Name}},
			).Build()
			authorizer := &collectionListAuthorizer{scope: test.scope, scopeErr: test.scopeErr}
			agents := kubecrud.NewService(kube, authorizer, &v1alpha3.Agent{}, &v1alpha3.AgentList{}, "Agent")
			handler, err := New(Config{Agents: agents, AgentTemplates: testAgentTemplateService(t), Sessions: testSessionService(), Checkpoints: testCheckpointService(), Gateway: &fakeGateway{}})
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r.WithContext(auth.AuthSessionTo(r.Context(), testSession{})))
			}))
			t.Cleanup(server.Close)
			response := rawMCPCall(t, server.URL, "tools/call", map[string]any{
				"name": "list_agents", "arguments": test.input,
			}, false)
			result := response["result"].(map[string]any)
			require.Equal(t, auth.VerbList, authorizer.verb)
			require.Equal(t, "Agent", authorizer.resourceType)
			if test.wantError {
				require.Equal(t, true, result["isError"])
				// An error result carries no structured output, so no Agent can leak.
				require.NotContains(t, result, "structuredContent")
				return
			}
			require.NotEqual(t, true, result["isError"])
			encoded, err := json.Marshal(result["structuredContent"])
			require.NoError(t, err)
			var output listAgentsOutput
			require.NoError(t, json.Unmarshal(encoded, &output))
			require.Equal(t, test.want, output)
			// Text-only clients must receive the same references and page token.
			content := result["content"].([]any)
			require.JSONEq(t, string(encoded), content[0].(map[string]any)["text"].(string))
		})
	}
}

func TestListAgentsValidatesBeforeDispatch(t *testing.T) {
	// Missing dependencies prove malformed filters do not reach Kubernetes or authorization.
	handler, err := New(Config{
		Agents:         &kubecrud.Service[*v1alpha3.Agent, *v1alpha3.AgentList]{},
		AgentTemplates: &kubecrud.Service[*v1alpha3.AgentTemplate, *v1alpha3.AgentTemplateList]{},
		Sessions:       testSessionService(), Checkpoints: testCheckpointService(), Gateway: &fakeGateway{},
	})
	require.NoError(t, err)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	for _, input := range []listAgentsInput{
		{Namespace: "../team"}, {PageSize: -1}, {PageSize: 101},
	} {
		response := rawMCPCall(t, server.URL, "tools/call", map[string]any{"name": "list_agents", "arguments": input}, false)
		require.Equal(t, true, response["result"].(map[string]any)["isError"])
	}
	// A valid request still needs authentication before accessing Kubernetes.
	response := rawMCPCall(t, server.URL, "tools/call", map[string]any{"name": "list_agents", "arguments": listAgentsInput{}}, false)
	require.Equal(t, true, response["result"].(map[string]any)["isError"])

	listed := rawMCPCall(t, server.URL, "tools/list", map[string]any{}, false)
	for _, value := range listed["result"].(map[string]any)["tools"].([]any) {
		tool := value.(map[string]any)
		if tool["name"] == "list_agents" {
			require.Equal(t, true, tool["annotations"].(map[string]any)["readOnlyHint"])
			return
		}
	}
	t.Fatal("list_agents not registered")
}

func TestListAgentsDescriptions(t *testing.T) {
	inline := &v1alpha3.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "inline"},
		Spec:       v1alpha3.AgentSpec{Template: v1alpha3.AgentTemplateSource{Inline: &v1alpha3.AgentTemplateSpec{Description: "Answers from its inline template"}}},
	}
	referencing := func(namespace, name, template string) *v1alpha3.Agent {
		return &v1alpha3.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Spec:       v1alpha3.AgentSpec{Template: v1alpha3.AgentTemplateSource{Ref: &corev1.LocalObjectReference{Name: template}}},
		}
	}
	shared := func(namespace, description string) *v1alpha3.AgentTemplate {
		return &v1alpha3.AgentTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "shared"}, Spec: v1alpha3.AgentTemplateSpec{Description: description}}
	}
	// Both namespaces have a template named shared: each Agent must get the one of its own namespace.
	listAgents := func(t *testing.T, templateAuthorizer *collectionListAuthorizer) map[string]any {
		t.Helper()
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha3.AddToScheme(scheme))
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			inline,
			referencing("team-a", "missing", "deleted"),
			referencing("team-a", "shared", "shared"),
			referencing("team-b", "shared", "shared"),
			shared("team-a", "Shared by team a"),
			shared("team-b", "Shared by team b"),
		).Build()
		handler, err := New(Config{
			Agents:         kubecrud.NewService(kube, auth.NoopAuthorizer{}, &v1alpha3.Agent{}, &v1alpha3.AgentList{}, "Agent"),
			AgentTemplates: kubecrud.NewService(kube, templateAuthorizer, &v1alpha3.AgentTemplate{}, &v1alpha3.AgentTemplateList{}, "AgentTemplate"),
			Sessions:       testSessionService(), Checkpoints: testCheckpointService(), Gateway: &fakeGateway{},
		})
		require.NoError(t, err)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(auth.AuthSessionTo(r.Context(), testSession{})))
		}))
		t.Cleanup(server.Close)
		return rawMCPCall(t, server.URL, "tools/call", map[string]any{"name": "list_agents", "arguments": listAgentsInput{}}, false)["result"].(map[string]any)
	}

	for _, test := range []struct {
		name          string
		templateScope apiauthorization.AuthorizationScope
		want          []agentReference
	}{
		{
			name:          "Given Agents with inline, referenced and missing templates, when a caller who can read templates lists Agents, assert that each Agent has the description of its own template",
			templateScope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAll},
			want: []agentReference{
				{Namespace: "team-a", Name: "inline", Description: "Answers from its inline template"},
				{Namespace: "team-a", Name: "missing"},
				{Namespace: "team-a", Name: "shared", Description: "Shared by team a"},
				{Namespace: "team-b", Name: "shared", Description: "Shared by team b"},
			},
		},
		{
			name:          "Given Agents with inline and referenced templates, when a caller who cannot read templates lists Agents, assert that only the inline template's description is returned",
			templateScope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeNone},
			want: []agentReference{
				{Namespace: "team-a", Name: "inline", Description: "Answers from its inline template"},
				{Namespace: "team-a", Name: "missing"},
				{Namespace: "team-a", Name: "shared"},
				{Namespace: "team-b", Name: "shared"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			templateAuthorizer := &collectionListAuthorizer{scope: test.templateScope}

			result := listAgents(t, templateAuthorizer)

			require.NotEqual(t, true, result["isError"], "%v", result)
			encoded, err := json.Marshal(result["structuredContent"])
			require.NoError(t, err)
			var output listAgentsOutput
			require.NoError(t, json.Unmarshal(encoded, &output))
			require.Equal(t, test.want, output.Agents)
			// Templates are read as the caller, like the Agents.
			require.Equal(t, auth.VerbList, templateAuthorizer.verb)
			require.Equal(t, "AgentTemplate", templateAuthorizer.resourceType)
		})
	}

	t.Run("Given Agents with referenced templates, when template authorization fails while listing Agents, assert that the listing fails without Agents", func(t *testing.T) {
		result := listAgents(t, &collectionListAuthorizer{scopeErr: errors.New("authorization unavailable")})

		require.Equal(t, true, result["isError"])
		require.NotContains(t, result, "structuredContent")
	})
}

func TestListedAgentEntryInvokesAgent(t *testing.T) {
	t.Run("Given a listed Agent with a description, when the caller passes its entry as is to invoke_agent, assert that the message is sent", func(t *testing.T) {
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha3.AddToScheme(scheme))
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&v1alpha3.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "assistant"},
			Spec:       v1alpha3.AgentSpec{Template: v1alpha3.AgentTemplateSource{Inline: &v1alpha3.AgentTemplateSpec{Description: "Answers questions"}}},
		}).Build()
		gateway := &invocationGateway{fakeGateway: fakeGateway{completeOnDrain: true}}
		handler, err := New(Config{
			Agents:         kubecrud.NewService(kube, auth.NoopAuthorizer{}, &v1alpha3.Agent{}, &v1alpha3.AgentList{}, "Agent"),
			AgentTemplates: testAgentTemplateService(t),
			Sessions:       testSessionService(), Checkpoints: testCheckpointService(), Gateway: &a2asrv.InterceptedHandler{Handler: gateway},
		})
		require.NoError(t, err)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(authContext()))
		}))
		t.Cleanup(server.Close)
		listed := rawMCPCall(t, server.URL, "tools/call", map[string]any{"name": "list_agents", "arguments": listAgentsInput{}}, false)["result"].(map[string]any)
		entry := listed["structuredContent"].(map[string]any)["agents"].([]any)[0].(map[string]any)
		require.Equal(t, "Answers questions", entry["description"])

		invoked := rawMCPCall(t, server.URL, "tools/call", map[string]any{
			"name": "invoke_agent", "arguments": map[string]any{"agent": entry, "message": "hello"},
		}, false)["result"].(map[string]any)

		require.NotEqual(t, true, invoked["isError"], "%v", invoked)
		gateway.mu.Lock()
		defer gateway.mu.Unlock()
		require.Equal(t, 1, gateway.sends)
	})
}
