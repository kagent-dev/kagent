package kubename

import (
	"strings"
	"testing"
)

func TestValidateNamespaced(t *testing.T) {
	for _, tc := range []struct {
		namespace, name, wantErr string
	}{
		{namespace: "kagent", name: "my-agent"},
		{namespace: "kagent", name: "my.agent"},
		{namespace: "", name: "my-agent", wantErr: "namespace is invalid"},
		{namespace: "my.ns", name: "my-agent", wantErr: "namespace is invalid"},
		{namespace: "Kagent", name: "my-agent", wantErr: "namespace is invalid"},
		{namespace: "kagent", name: "", wantErr: "name is invalid"},
		{namespace: "kagent", name: "a/b", wantErr: "name is invalid"},
		{namespace: "kagent", name: strings.Repeat("a", 254), wantErr: "name is invalid"},
	} {
		err := ValidateNamespaced(tc.namespace, tc.name)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("ValidateNamespaced(%q, %q) = %v, want nil", tc.namespace, tc.name, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
			t.Errorf("ValidateNamespaced(%q, %q) = %v, want prefix %q", tc.namespace, tc.name, err, tc.wantErr)
		}
	}
}
