package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiauthorization "github.com/kagent-dev/kagent/go/api/authorization"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	"github.com/kagent-dev/kagent/go/core/internal/service/sandbox"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestSandboxProcessExitCode(t *testing.T) {
	for _, test := range []struct {
		name  string
		state guestpb.ProcessState
		code  int32
		want  string
	}{
		{"running", guestpb.ProcessState_PROCESS_STATE_RUNNING, 0, `{"process_id":"process","state":"PROCESS_STATE_RUNNING"}`},
		{"success", guestpb.ProcessState_PROCESS_STATE_EXITED, 0, `{"process_id":"process","state":"PROCESS_STATE_EXITED","exit_code":0}`},
		{"failure", guestpb.ProcessState_PROCESS_STATE_EXITED, 7, `{"process_id":"process","state":"PROCESS_STATE_EXITED","exit_code":7}`},
		{"killed", guestpb.ProcessState_PROCESS_STATE_EXITED, 137, `{"process_id":"process","state":"PROCESS_STATE_EXITED","exit_code":137}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := summarizeProcess(&guestpb.Process{ProcessId: "process", State: test.state, ExitCode: test.code})
			data, err := json.Marshal(output)
			require.NoError(t, err)
			require.JSONEq(t, test.want, string(data))
		})
	}
}

func TestSandboxToolsRegisteredAndValidateBeforeDispatch(t *testing.T) {
	// A service without dependencies proves invalid input never reaches I/O.
	handler, err := New(Config{Agents: testAgentService(t), Sessions: testSessionService(), Checkpoints: testCheckpointService(), Gateway: &a2asrv.InterceptedHandler{Handler: &fakeGateway{}}, Sandboxes: &sandbox.Service{}})
	require.NoError(t, err)
	server := httptest.NewServer(handler)
	defer server.Close()
	list := rawMCPCall(t, server.URL, "tools/list", map[string]any{}, false)
	registered := map[string]bool{}
	for _, value := range list["result"].(map[string]any)["tools"].([]any) {
		tool := value.(map[string]any)
		registered[tool["name"].(string)] = true
		if tool["name"] == "read_sandbox_file" {
			require.Nil(t, tool["outputSchema"])
			schema := tool["inputSchema"].(map[string]any)
			require.Contains(t, schema["properties"], "max_line_bytes")
		}
	}
	for _, test := range []struct {
		name string
		args map[string]any
	}{
		{"create_sandbox", map[string]any{"namespace": "team-a", "template": "scratch", "request_id": ""}},
		{"list_sandboxes", map[string]any{"page_size": -1}},
		{"get_sandbox", map[string]any{"sandbox_id": "invalid"}},
		{"suspend_sandbox", map[string]any{"sandbox_id": "invalid"}},
		{"resume_sandbox", map[string]any{"sandbox_id": "invalid"}},
		{"delete_sandbox", map[string]any{"sandbox_id": "invalid"}},
		{"start_sandbox_process", map[string]any{"sandbox_id": "invalid", "command": []string{}}},
		{"get_sandbox_process", map[string]any{"sandbox_id": "invalid", "process_id": "invalid"}},
		{"kill_sandbox_process", map[string]any{"sandbox_id": "invalid", "process_id": "invalid"}},
		{"read_sandbox_outputs", map[string]any{"sandbox_id": "invalid", "process_id": "invalid"}},
		{"read_sandbox_file", map[string]any{"sandbox_id": "invalid", "path": "/data/workspace/file"}},
		{"write_sandbox_file", map[string]any{"sandbox_id": "invalid", "path": "/data/workspace/file", "data_base64": ""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.True(t, registered[test.name])
			result := rawMCPCall(t, server.URL, "tools/call", map[string]any{"name": test.name, "arguments": test.args}, false)
			require.Nil(t, result["error"], "tool failures must not become protocol errors")
			require.Equal(t, true, result["result"].(map[string]any)["isError"])
		})
	}
}

func encodePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewGray(image.Rect(0, 0, width, height))))
	return b.Bytes()
}

func readFile(t *testing.T, data []byte, in sandboxReadInput) []mcp.Content {
	t.Helper()
	// Byte-at-a-time reads split lines and runes across reads.
	content, err := readFileContent(iotest.OneByteReader(bytes.NewReader(data)), in)
	require.NoError(t, err)
	return content
}

func TestReadFileContent(t *testing.T) {
	small := encodePNG(t, 3, 2)
	t.Run("read error", func(t *testing.T) {
		failure := errors.New("guest unavailable")
		_, err := readFileContent(io.MultiReader(strings.NewReader("alpha\n"), iotest.ErrReader(failure)), sandboxReadInput{})
		require.ErrorIs(t, err, failure)
	})
	t.Run("image", func(t *testing.T) {
		require.Equal(t, []mcp.Content{&mcp.ImageContent{Data: small, MIMEType: "image/png"}}, readFile(t, small, sandboxReadInput{}))
	})
	lines := "alpha\nbéta\ngamma\ndelta"
	for _, test := range []struct {
		name          string
		data          []byte
		offset, limit int
		want          string
	}{
		{"image over the limit", append(small, make([]byte, maxSandboxImageBytes)...), 1, 10, "Image exceeds maximum allowed size (10485760 bytes). Write a smaller copy in the sandbox and read that instead."},
		{"whole text", []byte(lines), 1, 10, "1\talpha\n2\tbéta\n3\tgamma\n4\tdelta\n"},
		{"first page", []byte(lines), 1, 2, "1\talpha\n2\tbéta\n(lines 1–2; continue with offset=3)"},
		{"last page", []byte(lines), 3, 2, "3\tgamma\n4\tdelta\n"},
		{"past the end", []byte(lines), 9, 2, "(the file has 4 lines)"},
		{"long line", []byte(strings.Repeat("x", defaultSandboxLineBytes+1) + "\nnext\n"), 1, 10,
			"1\t" + strings.Repeat("x", defaultSandboxLineBytes) + " [line cut at 2000 bytes; retry with offset=1 and a larger max_line_bytes]\n2\tnext\n"},
		{"text beyond the 1 MiB limit", []byte(strings.Repeat("line\n", sandboxToolBytes)), 1, 1, "1\tline\n(lines 1–1; continue with offset=2)"},
		{"line that only fits", []byte(strings.Repeat("x", defaultSandboxLineBytes) + "\nnext\n"), 1, 10,
			"1\t" + strings.Repeat("x", defaultSandboxLineBytes) + "\n2\tnext\n"},
		{"crlf line endings", []byte("alpha\r\nbeta\r\n"), 1, 10, "1\talpha\n2\tbeta\n"},
		{"empty file", nil, 1, 10, "(the file has 0 lines)"},
		{"binary", []byte{0x00, 0xff}, 1, 10, "binary file, application/octet-stream"},
		{"binary beyond its first bytes", make([]byte, sandboxToolBytes+1), 1, 10, "binary file, application/octet-stream"},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, textContent("%s", test.want), readFile(t, test.data, sandboxReadInput{Offset: test.offset, Limit: test.limit}))
		})
	}
}

func TestSandboxLineLimit(t *testing.T) {
	t.Run("Given a cut JSON line, when the caller raises max_line_bytes, assert that the same line includes the final field", func(t *testing.T) {
		line := `{"body":"` + strings.Repeat("x", 6000) + `","status":"blocked"}`
		data := []byte("header\n" + line + "\nnext")
		in := sandboxReadInput{Offset: 2, Limit: 1}
		continuation := "\n(lines 2–2; continue with offset=3)"
		want := textContent("2\t%s [line cut at 2000 bytes; retry with offset=2 and a larger max_line_bytes]%s", line[:2000], continuation)
		require.Equal(t, want, readFile(t, data, in))

		in.MaxLineBytes = 8192
		require.Equal(t, textContent("2\t%s%s", line, continuation), readFile(t, data, in))
	})
	t.Run("Given a small byte limit, when reading text, assert that only longer lines are marked", func(t *testing.T) {
		in := sandboxReadInput{MaxLineBytes: 3}
		want := textContent("1\tabc\n2\tdef [line cut at 3 bytes; retry with offset=2 and a larger max_line_bytes]\n3\tend\n")
		require.Equal(t, want, readFile(t, []byte("abc\r\ndefg\nend"), in))
	})
	t.Run("Given a line larger than a page, when requesting more than a page, assert that the cut is final", func(t *testing.T) {
		prefix := strings.Repeat("x", maxSandboxPageBytes)
		in := sandboxReadInput{MaxLineBytes: maxSandboxPageBytes + 1}
		want := textContent("1\t%s [line cut at 32768 bytes; maximum reached]\n(lines 1–1; continue with offset=2)", prefix)
		require.Equal(t, want, readFile(t, []byte(prefix+"x\nnext"), in))
	})
}

// MCP discovery must apply the same scope as the CRUD API.
type collectionListAuthorizer struct {
	auth.NoopAuthorizer
	scope        apiauthorization.AuthorizationScope
	scopeErr     error
	verb         auth.Verb
	resourceType string
}

var _ auth.CollectionAuthorizer = (*collectionListAuthorizer)(nil)

func (a *collectionListAuthorizer) Scope(_ context.Context, _ auth.Principal, verb auth.Verb, resourceType string) (apiauthorization.AuthorizationScope, error) {
	a.verb, a.resourceType = verb, resourceType
	return a.scope, a.scopeErr
}

func TestSandboxTemplateToolFiltersAuthorizedTemplates(t *testing.T) {
	for _, test := range []struct {
		name      string
		scope     apiauthorization.AuthorizationScope
		scopeErr  error
		want      []any
		wantError bool
	}{
		{name: "all", scope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAll}, want: []any{
			map[string]any{"namespace": "other", "name": "scratch"},
			map[string]any{"namespace": "team-a", "name": "hidden"},
			map[string]any{"namespace": "team-a", "name": "scratch"},
		}},
		{name: "namespace and name", scope: apiauthorization.AuthorizationScope{
			Kind: apiauthorization.ScopeAnyOf,
			AnyOf: []apiauthorization.ScopeClause{{All: []apiauthorization.ScopePredicate{
				{Attribute: apiauthorization.AttributeNamespace, Operator: apiauthorization.ScopeIn, Values: []string{"team-a"}},
				{Attribute: apiauthorization.AttributeName, Operator: apiauthorization.ScopeIn, Values: []string{"scratch"}},
			}}},
		}, want: []any{map[string]any{"namespace": "team-a", "name": "scratch"}}},
		{name: "none", scope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeNone}, want: []any{}},
		{name: "invalid scope", scope: apiauthorization.AuthorizationScope{Kind: apiauthorization.ScopeAnyOf}, wantError: true},
		{name: "scope error", scopeErr: errors.New("authorization unavailable"), wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha3.AddToScheme(scheme))
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				&v1alpha3.SandboxTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "scratch"}},
				&v1alpha3.SandboxTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "hidden"}},
				&v1alpha3.SandboxTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "scratch"}},
			).Build()
			authorizer := &collectionListAuthorizer{scope: test.scope, scopeErr: test.scopeErr}
			templates := kubecrud.NewService(kube, authorizer, &v1alpha3.SandboxTemplate{}, &v1alpha3.SandboxTemplateList{}, v1alpha3.SandboxTemplateKind)
			handler, err := New(Config{Agents: testAgentService(t), Sessions: testSessionService(), Checkpoints: testCheckpointService(), Gateway: &a2asrv.InterceptedHandler{Handler: &fakeGateway{}}, SandboxTemplates: templates})
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r.WithContext(auth.AuthSessionTo(r.Context(), testSession{})))
			}))
			defer server.Close()
			response := rawMCPCall(t, server.URL, "tools/call", map[string]any{
				"name": "list_sandbox_templates", "arguments": map[string]any{},
			}, false)
			result := response["result"].(map[string]any)
			require.Equal(t, auth.VerbList, authorizer.verb)
			require.Equal(t, v1alpha3.SandboxTemplateKind, authorizer.resourceType)
			if test.wantError {
				require.Equal(t, true, result["isError"])
				// An error result carries no structured output, so no template can leak.
				require.NotContains(t, result, "structuredContent")
				return
			}
			require.NotEqual(t, true, result["isError"])
			require.Equal(t, test.want, result["structuredContent"].(map[string]any)["templates"])
		})
	}
}
