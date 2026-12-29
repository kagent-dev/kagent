// Package gatewaycatalog reads and changes the egress gateway's catalog of models
// and MCP servers through the gateway's configuration API. The gateway owns the
// catalog; nothing here keeps a copy. The gateway's request and response shapes
// are confined to this package.
package gatewaycatalog

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
)

// Resource kinds of the gateway's configuration API.
const (
	KindModel        = "llm.model"
	KindProvider     = "llm.provider"
	KindVirtualModel = "llm.virtualModel"
	KindModelPolicy  = "llm.policy"
	KindAPIKey       = "llm.apiKey"
	KindMCPTarget    = "mcp.target"
	KindMCPSettings  = "mcp.settings"
	KindMCPPolicy    = "mcp.policy"
	KindModelCatalog = "modelCatalog"
)

const (
	resourcesPath = "/api/config/resources"
	// maxResponseBytes bounds a catalog listing; maxErrorBytes bounds the gateway's
	// error text that is returned to a caller.
	maxResponseBytes = 16 << 20
	maxErrorBytes    = 4 << 10
)

// Resource is one stored entry of the gateway's configuration.
type Resource struct {
	Kind string
	// ID addresses the resource in a delete. The gateway derives it from the value.
	ID string
	// Value is the gateway's own configuration for the resource. It is an object,
	// except that a policy may be a list or null.
	Value any
	// Source is "file" or "database". Only database resources can be changed.
	Source string
	// Revision is the gateway's revision of the resource, or empty.
	Revision string
}

// Error is a response of the gateway that refuses a request.
type Error struct {
	StatusCode int
	// Message is the gateway's own error text.
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("gateway responded %d: %s", e.StatusCode, e.Message)
}

// field returns a string field of the resource's value, or "".
func (r Resource) field(key string) string {
	value, _ := r.Value.(map[string]any)
	text, _ := value[key].(string)
	return text
}

// StatusCode returns the HTTP status of a gateway refusal, or 0 when err is not one,
// such as when the gateway could not be reached.
func StatusCode(err error) int {
	var refusal *Error
	if errors.As(err, &refusal) {
		return refusal.StatusCode
	}
	return 0
}

// conflictBackoff spaces out writes that lost a race. The gateway refuses a write
// when another one lands while it validates, and its own retries do not wait.
var conflictBackoff = wait.Backoff{Duration: 50 * time.Millisecond, Factor: 2, Jitter: 1, Steps: 5}

// Client calls the gateway's configuration API. It retries only conflicts, since
// every write here can be repeated.
type Client struct {
	base *url.URL
	http *http.Client
}

// NewClient creates a client for the configuration API at baseURL. An https URL
// uses tlsConfig, whose client certificate is how the gateway knows the caller.
// The timeout bounds each call.
func NewClient(baseURL string, tlsConfig *tls.Config, timeout time.Duration) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse gateway catalog URL %q: %w", baseURL, err)
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("gateway catalog URL %q must be an http or https URL with a host", baseURL)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &Client{base: base, http: &http.Client{Transport: transport, Timeout: timeout}}, nil
}

// List returns every resource of a kind, from the gateway's file and its database.
func (c *Client) List(ctx context.Context, kind string) ([]Resource, error) {
	body, err := c.do(ctx, http.MethodGet, c.resourceURL(kind, ""), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to list gateway %s resources: %w", kind, err)
	}
	resources, err := decodeResources(body)
	if err != nil {
		return nil, fmt.Errorf("failed to decode gateway %s resources: %w", kind, err)
	}
	return resources, nil
}

// Create creates value as a resource of the kind. It fails with a conflict when the
// resource exists.
func (c *Client) Create(ctx context.Context, kind string, value any) ([]Resource, error) {
	return c.put(ctx, kind, "", wireValueList{Resources: []wireValue{{Value: value}}}, http.Header{"If-None-Match": {"*"}})
}

// Put creates each value as a resource of the kind, or replaces the resource with
// the same id. The gateway takes the id from the value, and leaves the kind's
// other resources as they are. A key is always created, under an id the gateway
// generates. Put returns the resources as the gateway stored them.
func (c *Client) Put(ctx context.Context, kind string, values []any) ([]Resource, error) {
	list := wireValueList{Resources: make([]wireValue, 0, len(values))}
	for _, value := range values {
		list.Resources = append(list.Resources, wireValue{Value: value})
	}
	return c.put(ctx, kind, "", list, nil)
}

// PutID replaces the resource with the id. It also creates a policy, whose id the
// gateway cannot take from the value; any other kind must exist. When revision is set
// and is not the resource's, the gateway refuses with a failed precondition.
func (c *Client) PutID(ctx context.Context, kind, id, revision string, value any) ([]Resource, error) {
	if id == "" {
		// Without an id the request would address the kind's whole collection.
		return nil, fmt.Errorf("failed to apply gateway %s resource: the resource has no id", kind)
	}
	return c.put(ctx, kind, id, wireValue{Value: value}, ifMatch(revision))
}

// ifMatch makes a write depend on the revision, when there is one.
func ifMatch(revision string) http.Header {
	if revision == "" {
		return nil
	}
	return http.Header{"If-Match": {revision}}
}

func (c *Client) put(ctx context.Context, kind, id string, request any, precondition http.Header) ([]Resource, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("failed to encode gateway %s resources: %w", kind, err)
	}
	response, err := c.do(ctx, http.MethodPut, c.resourceURL(kind, id), body, precondition)
	if err != nil {
		return nil, fmt.Errorf("failed to apply gateway %s resources: %w", kind, err)
	}
	resources, err := decodeResources(response)
	if err != nil {
		return nil, fmt.Errorf("failed to decode applied gateway %s resources: %w", kind, err)
	}
	return resources, nil
}

// Delete removes one resource by the id the gateway listed it with. It treats revision
// as PutID does.
func (c *Client) Delete(ctx context.Context, kind, id, revision string) error {
	if id == "" {
		// Without an id the request would address the kind's whole collection.
		return fmt.Errorf("failed to delete gateway %s resource: the resource has no id", kind)
	}
	if _, err := c.do(ctx, http.MethodDelete, c.resourceURL(kind, id), nil, ifMatch(revision)); err != nil {
		return fmt.Errorf("failed to delete gateway %s resource %s: %w", kind, id, err)
	}
	return nil
}

// resourceURL addresses a kind's collection, or one resource when id is set. An id
// is one path segment: each "/" in it is sent as "%2F" and a ":" as it is, so the
// mcp.target id "/tools/mcp:weather" is sent as "%2Ftools%2Fmcp:weather".
func (c *Client) resourceURL(kind, id string) string {
	address := *c.base
	prefix := strings.TrimSuffix(address.Path, "/")
	escapedPrefix := strings.TrimSuffix(address.EscapedPath(), "/")
	address.Path = prefix + resourcesPath + "/" + kind
	address.RawPath = escapedPrefix + resourcesPath + "/" + url.PathEscape(kind)
	if id != "" {
		address.Path += "/" + id
		address.RawPath += "/" + url.PathEscape(id)
	}
	address.RawQuery, address.Fragment = "", ""
	return address.String()
}

// do sends a request, and sends it again while the gateway answers with a
// conflict. The status does not tell a lost race from a clash with an entry of the
// gateway's file, so a clash is reported only after the last attempt.
func (c *Client) do(ctx context.Context, method, address string, body []byte, precondition http.Header) ([]byte, error) {
	backoff := conflictBackoff
	for {
		data, err := c.send(ctx, method, address, body, precondition)
		if StatusCode(err) != http.StatusConflict || backoff.Steps <= 1 {
			return data, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(backoff.Step()):
		}
	}
}

func (c *Client) send(ctx context.Context, method, address string, body []byte, precondition http.Header) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	maps.Copy(request.Header, precondition)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, errorFromResponse(response)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read gateway response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("gateway response exceeds %d bytes", maxResponseBytes)
	}
	return data, nil
}

// errorFromResponse keeps the gateway's error text, which names what it refused.
// The gateway's own errors are a JSON string; a request it cannot decode is
// refused with plain text.
func errorFromResponse(response *http.Response) *Error {
	text, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes))
	message := strings.TrimSpace(string(text))
	var quoted string
	if json.Unmarshal(text, &quoted) == nil {
		message = strings.TrimSpace(quoted)
	}
	if message == "" {
		message = http.StatusText(response.StatusCode)
	}
	return &Error{StatusCode: response.StatusCode, Message: message}
}

// wireResource is a resource as the gateway lists it. Fields that kagent does not
// use, such as uid and the timestamps, are not decoded.
type wireResource struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Value    any    `json:"value"`
	Source   string `json:"source"`
	Revision *int64 `json:"revision"`
}

type wireResourceList struct {
	Resources []wireResource `json:"resources"`
}

func decodeResources(data []byte) ([]Resource, error) {
	var list wireResourceList
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	resources := make([]Resource, 0, len(list.Resources))
	for _, resource := range list.Resources {
		resources = append(resources, Resource{
			Kind: resource.Kind, ID: resource.ID, Value: resource.Value,
			Source: resource.Source, Revision: revisionText(resource.Revision),
		})
	}
	return resources, nil
}

// revisionText renders a revision for display. The gateway counts revisions of
// stored resources only, so a resource from its file has none.
func revisionText(revision *int64) string {
	if revision == nil {
		return ""
	}
	return strconv.FormatInt(*revision, 10)
}

type wireValue struct {
	Value any `json:"value"`
}

type wireValueList struct {
	Resources []wireValue `json:"resources"`
}
