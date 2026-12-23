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
	"google.golang.org/protobuf/proto"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/kagent-dev/kagent/go/api/client"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

const (
	kindModel       = "Model"
	kindMCPServer   = "MCPServer"
	kindModelAPIKey = "ModelAPIKey"
)

// kinds are every kind of entry, in listing order. The API has calls of their own
// for Model and MCPServer; the rest are its CatalogResource kinds.
var kinds = []string{kindModel, "VirtualModel", kindMCPServer, "ModelProvider", "ModelPolicy", kindModelAPIKey, "MCPServerPolicy", "ModelCatalog"}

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

// normalize resolves the kind and checks that the spec has its kind's shape.
func (e *entry) normalize() error {
	kind, err := parseKind(e.Kind)
	if err != nil {
		return err
	}
	e.Kind = kind
	if len(e.Spec) == 0 {
		return fmt.Errorf("%s %q has no spec", e.Kind, e.Name)
	}
	_, err = e.message()
	return err
}

// message is the entry as the API takes it.
func (e entry) message() (proto.Message, error) {
	switch e.Kind {
	case kindModel:
		model := &apiv1.Model{}
		return model, e.unmarshal(model, map[string]any{"name": e.Name, "spec": e.Spec})
	case kindMCPServer:
		// The API holds the parts of the spec beside the name.
		var spec map[string]json.RawMessage
		if err := json.Unmarshal(e.Spec, &spec); err != nil {
			return nil, fmt.Errorf("%s %q: the spec must be an object", e.Kind, e.Name)
		}
		fields := map[string]any{"name": e.Name}
		for key, value := range spec {
			if key == "name" {
				return nil, fmt.Errorf("%s %q: the spec must not set name", e.Kind, e.Name)
			}
			fields[key] = value
		}
		server := &apiv1.MCPServer{}
		return server, e.unmarshal(server, fields)
	default:
		resource := &apiv1.CatalogResource{}
		return resource, e.unmarshal(resource, map[string]any{"kind": e.Kind, "name": e.Name, "spec": e.Spec})
	}
}

func (e entry) unmarshal(message proto.Message, fields map[string]any) error {
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if err := protojson.Unmarshal(data, message); err != nil {
		return fmt.Errorf("%s %q: %w", e.Kind, e.Name, err)
	}
	return nil
}

// newEntry is the entry for an API message, the reverse of entry.message.
func newEntry(kind string, message proto.Message) (entry, error) {
	data, err := protojson.Marshal(message)
	if err != nil {
		return entry{}, err
	}
	if kind != kindMCPServer {
		e := entry{}
		if err := json.Unmarshal(data, &e); err != nil {
			return entry{}, err
		}
		e.Kind = kind
		return e, nil
	}
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(data, &spec); err != nil {
		return entry{}, err
	}
	delete(spec, "name")
	e := entry{Kind: kind, Name: message.(*apiv1.MCPServer).GetName()}
	e.Spec, err = json.Marshal(spec)
	return e, err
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
	message, err := e.message()
	if err != nil {
		return entry{}, err
	}
	var applied proto.Message
	switch message := message.(type) {
	case *apiv1.Model:
		response, err := c.ApplyModel(ctx, &apiv1.ApplyModelRequest{Model: message})
		if err != nil {
			return entry{}, err
		}
		applied = response.GetModel()
	case *apiv1.MCPServer:
		response, err := c.ApplyMCPServer(ctx, &apiv1.ApplyMCPServerRequest{McpServer: message})
		if err != nil {
			return entry{}, err
		}
		applied = response.GetMcpServer()
	case *apiv1.CatalogResource:
		response, err := c.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{Resource: message})
		if err != nil {
			return entry{}, err
		}
		applied = response.GetResource()
	}
	return newEntry(e.Kind, applied)
}

func listEntries(ctx context.Context, c *client.CatalogClient, kind string) ([]entry, error) {
	switch kind {
	case kindModel:
		response, err := c.ListModels(ctx, &apiv1.ListModelsRequest{})
		if err != nil {
			return nil, err
		}
		return newEntries(kind, response.GetModels())
	case kindMCPServer:
		response, err := c.ListMCPServers(ctx, &apiv1.ListMCPServersRequest{})
		if err != nil {
			return nil, err
		}
		return newEntries(kind, response.GetMcpServers())
	default:
		response, err := c.ListCatalogResources(ctx, &apiv1.ListCatalogResourcesRequest{Kind: kind})
		if err != nil {
			return nil, err
		}
		return newEntries(kind, response.GetResources())
	}
}

func newEntries[M proto.Message](kind string, messages []M) ([]entry, error) {
	entries := make([]entry, 0, len(messages))
	for _, message := range messages {
		e, err := newEntry(kind, message)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func deleteEntry(ctx context.Context, c *client.CatalogClient, kind, name string) error {
	var err error
	switch kind {
	case kindModel:
		_, err = c.DeleteModel(ctx, &apiv1.DeleteModelRequest{Name: name})
	case kindMCPServer:
		_, err = c.DeleteMCPServer(ctx, &apiv1.DeleteMCPServerRequest{Name: name})
	default:
		_, err = c.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: kind, Name: name})
	}
	return err
}
