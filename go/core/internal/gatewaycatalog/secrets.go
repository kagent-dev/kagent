package gatewaycatalog

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Redacted stands for a secret in an entry that kagent returns. In an entry to apply
// it means the value the catalog already holds there. The gateway uses the same text.
const Redacted = "<redacted>"

// secretFields hold a secret wherever they appear in the gateway's configuration. A
// secret read from a file is an object holding a path, which is not one.
var secretFields = []string{
	"apiKey", "keyHash", "clientSecret", "client_secret", "credential", "signingKey",
	"htpasswd", "secretAccessKey", "sessionToken",
}

// environmentKey is an apiKey that names a variable of the gateway's environment.
var environmentKey = regexp.MustCompile(`^\$[A-Z_][A-Z0-9_]*$`)

// RedactSecrets returns the entry with each secret in its spec replaced by Redacted.
// It finds them by field name, so a literal inside an expression stays as it is.
func RedactSecrets(entry Entry) Entry {
	entry.Spec = redact(entry.Spec, rootField(entry), "", false)
	return entry
}

// rootField is the name of the field whose value the entry's spec is.
func rootField(entry Entry) string {
	if entry.Kind == "ModelAPIKey" {
		return "keys"
	}
	return entry.Name // a policy is named by its field
}

// redact copies value, which is held by field inside parent. The elements of a list
// belong to the list's field. All is true when every string below is a secret.
func redact(value any, field, parent string, all bool) any {
	switch value := value.(type) {
	case map[string]any:
		all = all || field == "env" || (field == "add" || field == "set") && strings.HasPrefix(parent, "requestHeader")
		result := make(map[string]any, len(value))
		for name, child := range value {
			result[name] = redact(child, name, field, all)
		}
		return result
	case []any:
		result := make([]any, len(value))
		for i, item := range value {
			result[i] = redact(item, field, parent, all)
		}
		return result
	case string:
		if field == "apiKey" && environmentKey.MatchString(value) {
			return value
		}
		if value != "" && (all || secretField(field, parent) || strings.Contains(value, "PRIVATE KEY-----")) {
			return Redacted
		}
	}
	return value
}

func secretField(field, parent string) bool {
	switch field {
	case "key": // elsewhere it is a name, a path or an expression
		return slices.Contains([]string{"auth", "backendAuth", "credentials", "keys"}, parent)
	case "value":
		return parent == "key"
	}
	lower := strings.ToLower(field)
	return slices.Contains(secretFields, field) || strings.HasSuffix(lower, "secret") || strings.HasSuffix(lower, "password")
}

// HoldsRedacted reports whether any value in the spec is Redacted.
func HoldsRedacted(spec any) bool {
	switch spec := spec.(type) {
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(spec)), HoldsRedacted)
	case []any:
		return slices.ContainsFunc(spec, HoldsRedacted)
	}
	return spec == Redacted
}

// RestoreSecrets returns the entry with each Redacted value replaced by the one that
// stored holds in the same place, so a listed entry can be edited and applied again.
// It fails when stored holds no secret there.
func RestoreSecrets(entry, stored Entry) (Entry, error) {
	spec, err := restore(entry.Spec, stored.Spec, RedactSecrets(stored).Spec, "spec")
	entry.Spec = spec
	return entry, err
}

// restore walks value beside the stored value and that value as it was shown.
func restore(value, stored, shown any, path string) (any, error) {
	switch value := value.(type) {
	case map[string]any:
		storedMap, _ := stored.(map[string]any)
		shownMap, _ := shown.(map[string]any)
		result := make(map[string]any, len(value))
		for _, name := range slices.Sorted(maps.Keys(value)) {
			restored, err := restore(value[name], storedMap[name], shownMap[name], path+"."+name)
			if err != nil {
				return nil, err
			}
			result[name] = restored
		}
		return result, nil
	case []any:
		storedList, _ := stored.([]any)
		shownList, _ := shown.([]any)
		result := make([]any, len(value))
		for i, item := range value {
			var storedItem, shownItem any
			if at := shownIndex(value, shownList, i); at >= 0 {
				storedItem, shownItem = storedList[at], shownList[at]
			}
			restored, err := restore(item, storedItem, shownItem, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			result[i] = restored
		}
		return result, nil
	case string:
		if value == Redacted {
			if shown != Redacted {
				return nil, fmt.Errorf("%s is %q, which stands for a stored secret, but the catalog holds none that matches: set the secret itself", path, Redacted)
			}
			return stored, nil
		}
	}
	return value, nil
}

// shownIndex finds the shown element that items[i] is, or -1. A named element is found
// by name. Any other must be unchanged, because its position alone could give it the
// secret of another element.
func shownIndex(items, shown []any, i int) int {
	same := func(candidate any) bool { return reflect.DeepEqual(candidate, items[i]) }
	if name := elementName(items[i]); name != "" {
		same = func(candidate any) bool { return elementName(candidate) == name }
	}
	if len(items) == len(shown) && same(shown[i]) {
		return i
	}
	first := slices.IndexFunc(shown, same)
	if first >= 0 && slices.ContainsFunc(shown[first+1:], same) {
		return -1
	}
	return first
}

func elementName(item any) string {
	fields, _ := item.(map[string]any)
	name, _ := fields[nameKey].(string)
	return name
}
