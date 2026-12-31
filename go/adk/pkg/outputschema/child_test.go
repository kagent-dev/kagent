package outputschema_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/adk/pkg/outputschema"
)

func TestChildContract(t *testing.T) {
	const schema = `{
		"type":"object", "additionalProperties":false, "required":["items"],
		"properties":{"items":{"type":"array","items":{"$ref":"#/$defs/item"}}},
		"$defs":{"item":{"type":"object","properties":{"n":{"const":1}},"required":["n"]}}
	}`
	contract, err := outputschema.NewChildContract([]byte(schema))
	require.NoError(t, err)
	t.Run("Given a referenced constraint, when the provider receives its schema, assert that the same constraint applies locally", func(t *testing.T) {
		raw, err := json.Marshal(contract.Schema())
		require.NoError(t, err)
		require.JSONEq(t, schema, string(raw))
		require.NoError(t, contract.Validate(`{"items":[{"n":1}]}`))
	})
	for _, tc := range []struct{ name, input string }{
		{"a missing field", `{}`},
		{"a mismatched constant", `{"items":[{"n":2}]}`},
		{"an extra property", `{"items":[],"extra":true}`},
		{"a repeated key", `{"items":[{"n":2}],"items":[]}`},
		{"equivalent keys inside an array", `{"items":[{"n":2,"\u006e":1}]}`},
		{"a second value", `{"items":[]} {}`},
		{"a malformed object", `{"items":[`},
		{"null", `null`},
		{"an empty answer", ""},
	} {
		t.Run("Given a child contract, when the child returns "+tc.name+", assert that validation fails safely", func(t *testing.T) {
			require.ErrorIs(t, contract.Validate(tc.input), outputschema.ErrInvalidChildOutput)
		})
	}
}
