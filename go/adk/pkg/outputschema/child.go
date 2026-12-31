package outputschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	kjson "sigs.k8s.io/json"
)

// ErrInvalidChildOutput is safe to log and return to the calling model.
// Decoder and schema errors may include the rejected data.
var ErrInvalidChildOutput = errors.New("Child output validation failed.") //nolint:staticcheck // ST1005: the parent receives this sentence verbatim.

// ChildContract holds one AsTool binding's schema and validator across calls.
type ChildContract struct {
	schema   map[string]any
	resolved *jsonschema.Resolved
}

// NewChildContract prepares the canonical schema for both the provider and
// local validation. The ADK schema projection would drop constraints.
func NewChildContract(raw []byte) (*ChildContract, error) {
	resolved, err := Resolve(raw)
	if err != nil {
		return nil, err
	}
	var schema map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&schema); err != nil {
		return nil, fmt.Errorf("decode child output schema: %w", err)
	}
	return &ChildContract{schema: schema, resolved: resolved}, nil
}

// Schema returns the canonical provider schema. Callers must treat it as read-only.
func (c *ChildContract) Schema() map[string]any { return c.schema }

// Validate checks a single original JSON object, including duplicate names
// at every depth, before a lossy map conversion can hide an invalid answer.
func (c *ChildContract) Validate(raw string) error {
	value, err := DecodeChildArguments(raw)
	if err != nil || value == nil || c.resolved.Validate(value) != nil {
		return ErrInvalidChildOutput
	}
	return nil
}

// DecodeChildArguments matches Chat Completions for calls without arguments:
// blanks and JSON null yield nil. A final answer still requires an object.
func DecodeChildArguments(raw string) (map[string]any, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if !utf8.ValidString(raw) {
		return nil, ErrInvalidChildOutput
	}
	var value map[string]any
	duplicates, err := kjson.UnmarshalStrict([]byte(raw), &value, kjson.DisallowDuplicateFields)
	if err != nil || len(duplicates) != 0 {
		return nil, ErrInvalidChildOutput
	}
	return value, nil
}
