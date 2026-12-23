// Package kubename checks names that point at Kubernetes objects, so a caller
// can refuse a malformed reference before it reaches an authorizer, a query or
// the API server.
package kubename

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// ValidateNamespaced returns an error unless namespace is a DNS-1123 label and
// name is a DNS-1123 subdomain, which every namespaced object requires.
func ValidateNamespaced(namespace, name string) error {
	if problems := validation.IsDNS1123Label(namespace); len(problems) > 0 {
		return fmt.Errorf("namespace is invalid: %s", strings.Join(problems, "; "))
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) > 0 {
		return fmt.Errorf("name is invalid: %s", strings.Join(problems, "; "))
	}
	return nil
}
