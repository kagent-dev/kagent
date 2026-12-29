package gatewaycatalog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

type object = map[string]any

func TestRedactSecrets(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		entry Entry
		want  any
	}{
		{
			name:  "a model's inline key",
			entry: Entry{Kind: "Model", Spec: object{"provider": "openAI", "params": object{"apiKey": "sk-1", "baseUrl": "http://upstream"}}},
			want:  object{"provider": "openAI", "params": object{"apiKey": Redacted, "baseUrl": "http://upstream"}},
		},
		{
			name:  "a key read from a file",
			entry: Entry{Kind: "Model", Spec: object{"params": object{"apiKey": object{"file": "/keys/openai"}}}},
			want:  object{"params": object{"apiKey": object{"file": "/keys/openai"}}},
		},
		{
			name:  "a key named by an environment variable",
			entry: Entry{Kind: "Model", Spec: object{"params": object{"apiKey": "$OPENAI_API_KEY"}}},
			want:  object{"params": object{"apiKey": "$OPENAI_API_KEY"}},
		},
		{
			name:  "both forms of an auth key and an extra credential",
			entry: Entry{Kind: "ModelProvider", Spec: object{"auth": object{"key": object{"value": "sk-1"}, "credentials": []any{object{"location": object{"header": object{"name": "x-key"}}, "key": "sk-2"}}}, "backendAuth": object{"key": "sk-3"}}},
			want:  object{"auth": object{"key": object{"value": Redacted}, "credentials": []any{object{"location": object{"header": object{"name": "x-key"}}, "key": Redacted}}}, "backendAuth": object{"key": Redacted}},
		},
		{
			name:  "cloud and OAuth client secrets",
			entry: Entry{Kind: "Model", Spec: object{"auth": object{"aws": object{"accessKeyId": "AKID", "secretAccessKey": "s", "sessionToken": "t"}, "azure": object{"explicitConfig": object{"clientSecret": object{"tenant_id": "t", "client_secret": "s"}}}}}},
			want:  object{"auth": object{"aws": object{"accessKeyId": "AKID", "secretAccessKey": Redacted, "sessionToken": Redacted}, "azure": object{"explicitConfig": object{"clientSecret": object{"tenant_id": "t", "client_secret": Redacted}}}}},
		},
		{
			name:  "request headers beside response headers",
			entry: Entry{Kind: "Model", Spec: object{"requestHeaders": object{"set": object{"x-api-key": "sk-1"}, "remove": []any{"cookie"}}, "responseHeaders": object{"set": object{"x-served-by": "gw"}}}},
			want:  object{"requestHeaders": object{"set": object{"x-api-key": Redacted}, "remove": []any{"cookie"}}, "responseHeaders": object{"set": object{"x-served-by": "gw"}}},
		},
		{
			name:  "a stdio server's environment and a policy's inline private key",
			entry: Entry{Kind: MCPServerKind, Name: "tools", Spec: object{"servers": []any{object{"name": "a", "spec": object{"stdio": object{"cmd": "run", "env": object{"TOKEN": "t"}}, "policies": object{"backendTLS": object{"key": "-----BEGIN PRIVATE KEY-----\nabc"}}}}}}},
			want:  object{"servers": []any{object{"name": "a", "spec": object{"stdio": object{"cmd": "run", "env": object{"TOKEN": Redacted}}, "policies": object{"backendTLS": object{"key": Redacted}}}}}},
		},
		{
			name:  "a caller key",
			entry: Entry{Kind: "ModelAPIKey", Name: "team-a", Spec: object{"key": "sk-1", "metadata": object{"team": "a"}}},
			want:  object{"key": Redacted, "metadata": object{"team": "a"}},
		},
		{
			name:  "the policy that lists caller keys",
			entry: Entry{Kind: "ModelPolicy", Name: "apiKey", Spec: object{"mode": "strict", "keys": []any{object{"key": "sk-1"}, object{"keyHash": "sha256:00"}}}},
			want:  object{"mode": "strict", "keys": []any{object{"key": Redacted}, object{"keyHash": Redacted}}},
		},
		{
			name:  "a policy whose key is an expression",
			entry: Entry{Kind: "ModelPolicy", Name: "concurrencyLimit", Spec: object{"key": "request.model"}},
			want:  object{"key": "request.model"},
		},
	} {
		t.Run("Given "+scenario.name+", when the entry is redacted, assert that only the secrets are replaced", func(t *testing.T) {
			require.Equal(t, scenario.want, RedactSecrets(scenario.entry).Spec)
		})
	}
}

func TestRestoreSecrets(t *testing.T) {
	credential := func(header, key string) object {
		return object{"location": object{"header": object{"name": header}}, "key": key}
	}
	credentials := func(items ...any) object { return object{"auth": object{"credentials": items}} }

	for _, scenario := range []struct {
		name   string
		stored any
		edited any
		want   any
	}{
		{
			name:   "another field changed",
			stored: object{"params": object{"apiKey": "sk-1", "model": "old"}},
			edited: object{"params": object{"apiKey": Redacted, "model": "new"}},
			want:   object{"params": object{"apiKey": "sk-1", "model": "new"}},
		},
		{
			name:   "the secret replaced",
			stored: object{"params": object{"apiKey": "sk-1"}},
			edited: object{"params": object{"apiKey": "sk-2"}},
			want:   object{"params": object{"apiKey": "sk-2"}},
		},
		{
			name:   "named servers reordered and one of them edited",
			stored: object{"servers": []any{object{"name": "a", "spec": object{"auth": object{"key": "sk-a"}}}, object{"name": "b", "spec": object{"auth": object{"key": "sk-b"}}}}},
			edited: object{"servers": []any{object{"name": "b", "spec": object{"auth": object{"key": Redacted}, "host": "new"}}, object{"name": "a", "spec": object{"auth": object{"key": Redacted}}}}},
			want:   object{"servers": []any{object{"name": "b", "spec": object{"auth": object{"key": "sk-b"}, "host": "new"}}, object{"name": "a", "spec": object{"auth": object{"key": "sk-a"}}}}},
		},
		{
			name:   "the first of two unnamed credentials removed",
			stored: credentials(credential("x-a", "sk-a"), credential("x-b", "sk-b")),
			edited: credentials(credential("x-b", Redacted)),
			want:   credentials(credential("x-b", "sk-b")),
		},
	} {
		t.Run("Given a listed entry with "+scenario.name+", when its secrets are restored, assert that each comes from its own place", func(t *testing.T) {
			restored, err := RestoreSecrets(Entry{Spec: scenario.edited}, Entry{Spec: scenario.stored})

			require.NoError(t, err)
			require.Equal(t, scenario.want, restored.Spec)
		})
	}

	for _, scenario := range []struct {
		name   string
		stored any
		edited any
		path   string
	}{
		{name: "an entry the catalog does not have", edited: object{"params": object{"apiKey": Redacted}}, path: "spec.params.apiKey"},
		{
			name:   "a stored key read from a file",
			stored: object{"params": object{"apiKey": object{"file": "/keys/openai"}}},
			edited: object{"params": object{"apiKey": Redacted}}, path: "spec.params.apiKey",
		},
		{
			name:   "an unnamed credential moved to another header",
			stored: credentials(credential("x-a", "sk-a")),
			edited: credentials(credential("x-b", Redacted)), path: "spec.auth.credentials[0].key",
		},
		{
			name:   "one of two look-alike credentials removed",
			stored: credentials(credential("x-a", "sk-1"), credential("x-a", "sk-2")),
			edited: credentials(credential("x-a", Redacted)), path: "spec.auth.credentials[0].key",
		},
	} {
		t.Run("Given "+scenario.name+", when a redacted secret is restored, assert that it is refused by its path", func(t *testing.T) {
			_, err := RestoreSecrets(Entry{Spec: scenario.edited}, Entry{Spec: scenario.stored})

			require.ErrorContains(t, err, scenario.path+" is")
		})
	}
}
