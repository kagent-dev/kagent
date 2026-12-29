package catalog

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/kagent-dev/kagent/go/api/client"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

const (
	kindMCPServer   = "MCPServer"
	kindModelAPIKey = "ModelAPIKey"
)

// kinds are every kind of entry, as the API's CatalogResource names them.
var kinds = []string{"Model", "VirtualModel", kindMCPServer, "ModelProvider", "ModelPolicy", kindModelAPIKey, "MCPServerPolicy", "ModelCatalog"}

// entry is a catalog entry as a file holds it and as a list prints it, so a listed
// entry can be applied again.
type entry struct {
	Kind string          `json:"kind"`
	Name string          `json:"name,omitempty"`
	Spec json.RawMessage `json:"spec"`
	// Source and Revision are set by the gateway and ignored in a file.
	Source   string `json:"source,omitempty"`
	Revision string `json:"revision,omitempty"`
}

// parseKind accepts a kind in any case.
func parseKind(value string) (string, error) {
	for _, kind := range kinds {
		if strings.EqualFold(kind, value) {
			return kind, nil
		}
	}
	return "", fmt.Errorf("unknown catalog kind %q; the kinds are %s", value, strings.Join(kinds, ", "))
}

// decodeEntries reads the entries of a YAML or JSON file. Unknown fields are errors,
// so a misspelled key is not silently dropped.
func decodeEntries(data []byte) ([]entry, error) {
	var entries []entry
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode entries: %w", err)
		}
		var content any
		if err := yaml.UnmarshalStrict(document, &content); err != nil {
			return nil, fmt.Errorf("decode entry %d: %w", len(entries)+1, err)
		}
		if content == nil {
			continue // only comments, or nothing between two separators
		}
		var e entry
		if err := yaml.UnmarshalStrict(document, &e); err != nil {
			return nil, fmt.Errorf("decode entry %d: %w", len(entries)+1, err)
		}
		if err := e.normalize(); err != nil {
			return nil, fmt.Errorf("decode entry %d: %w", len(entries)+1, err)
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil, errors.New("the file holds no catalog entry")
	}
	return entries, nil
}

// normalize resolves the kind and checks that the entry can be sent.
func (e *entry) normalize() error {
	kind, err := parseKind(e.Kind)
	if err != nil {
		return err
	}
	e.Kind = kind
	if len(e.Spec) == 0 {
		return fmt.Errorf("%s %q has no spec", e.Kind, e.Name)
	}
	_, err = e.resource()
	return err
}

// resource is the entry as the API takes it.
func (e entry) resource() (*apiv1.CatalogResource, error) {
	spec := &structpb.Value{}
	if err := protojson.Unmarshal(e.Spec, spec); err != nil {
		return nil, fmt.Errorf("%s %q: %w", e.Kind, e.Name, err)
	}
	return &apiv1.CatalogResource{Kind: e.Kind, Name: e.Name, Spec: spec}, nil
}

func newEntry(resource *apiv1.CatalogResource) (entry, error) {
	spec, err := protojson.Marshal(resource.GetSpec())
	if err != nil {
		return entry{}, err
	}
	return entry{Kind: resource.GetKind(), Name: resource.GetName(), Spec: spec, Source: resource.GetSource(), Revision: resource.GetRevision()}, nil
}

// sources are where the gateway keeps the entry. The servers of one MCPServer can
// have different ones.
func (e entry) sources() []string {
	if e.Kind != kindMCPServer {
		return []string{e.Source}
	}
	var spec struct {
		Servers []struct {
			Source string `json:"source"`
		} `json:"servers"`
	}
	_ = json.Unmarshal(e.Spec, &spec)
	var sources []string
	for _, server := range spec.Servers {
		if !slices.Contains(sources, server.Source) {
			sources = append(sources, server.Source)
		}
	}
	return sources
}

// generatedKey is the secret the gateway returns once for a key it generated, or "".
func (e entry) generatedKey() string {
	if e.Kind != kindModelAPIKey {
		return ""
	}
	var spec struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(e.Spec, &spec)
	return spec.Key
}

func applyEntry(ctx context.Context, c *client.CatalogClient, e entry) (entry, error) {
	resource, err := e.resource()
	if err != nil {
		return entry{}, err
	}
	response, err := c.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{Resource: resource})
	if err != nil {
		return entry{}, err
	}
	return newEntry(response.GetResource())
}

// listEntries lists one kind, or every kind when it is empty.
func listEntries(ctx context.Context, c *client.CatalogClient, kind string) ([]entry, error) {
	response, err := c.ListCatalogResources(ctx, &apiv1.ListCatalogResourcesRequest{Kind: kind})
	if err != nil {
		return nil, err
	}
	entries := make([]entry, 0, len(response.GetResources()))
	for _, resource := range response.GetResources() {
		e, err := newEntry(resource)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}
