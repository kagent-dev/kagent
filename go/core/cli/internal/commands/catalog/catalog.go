// Package catalog implements the commands that manage the egress gateway's
// catalog of models and MCP servers.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"sigs.k8s.io/yaml"

	"github.com/kagent-dev/kagent/go/api/client"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	clioutput "github.com/kagent-dev/kagent/go/core/cli/internal/output"
)

// NewModelCmd constructs the commands for the gateway's models.
func NewModelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "model", Short: "Manage the models of the egress gateway's catalog",
		Long: "Manage the models that the egress gateway serves to agents. The gateway owns the catalog; an Agent names a model with modelConfig {kind: Model, name: NAME}.",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "list", Short: "List the gateway's models", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					response, err := c.ListModels(ctx, &apiv1.ListModelsRequest{})
					if err != nil {
						return err
					}
					if format == clioutput.FormatJSON {
						return clioutput.WriteProto(cmd.OutOrStdout(), response)
					}
					return writeModelsTable(cmd.OutOrStdout(), response.GetModels())
				})
			},
		},
		newApplyCmd("Create or replace a catalog model from a YAML or JSON file", `The file names the model and carries the gateway's own configuration for it:

  name: gpt-5
  spec:
    provider: openAI
    params:
      baseUrl: https://api.openai.com/v1
      apiKey: $OPENAI_API_KEY

The gateway reads an apiKey that starts with "$" from its own environment.`,
			func(ctx context.Context, cmd *cobra.Command, c *client.CatalogClient, format clioutput.Format, data []byte) error {
				model := &apiv1.Model{}
				if err := decodeEntry(data, model); err != nil {
					return err
				}
				response, err := c.ApplyModel(ctx, &apiv1.ApplyModelRequest{Model: model})
				if err != nil {
					return fmt.Errorf("apply catalog model %q: %w", model.GetName(), err)
				}
				if format == clioutput.FormatJSON {
					return clioutput.WriteProto(cmd.OutOrStdout(), response.GetModel())
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "model %q applied\n", response.GetModel().GetName())
				return err
			}),
		&cobra.Command{
			Use: "delete NAME", Short: "Delete a catalog model", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					if _, err := c.DeleteModel(ctx, &apiv1.DeleteModelRequest{Name: args[0]}); err != nil {
						return fmt.Errorf("delete catalog model %q: %w", args[0], err)
					}
					return writeDeleted(cmd.OutOrStdout(), format, "model", args[0])
				})
			},
		},
	)
	return cmd
}

// NewMCPServerCmd constructs the commands for the gateway's MCP servers.
func NewMCPServerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "mcpserver", Short: "Manage the MCP servers of the egress gateway's catalog",
		Long: "Manage the MCP servers that the egress gateway serves to agents. The gateway owns the catalog; an Agent names an entry with an MCP tool server {kind: MCPServer, name: NAME}.",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "list", Short: "List the gateway's MCP servers", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					response, err := c.ListMCPServers(ctx, &apiv1.ListMCPServersRequest{})
					if err != nil {
						return err
					}
					if format == clioutput.FormatJSON {
						return clioutput.WriteProto(cmd.OutOrStdout(), response)
					}
					return writeMCPServersTable(cmd.OutOrStdout(), response.GetMcpServers())
				})
			},
		},
		newApplyCmd("Create or replace a catalog MCP server from a YAML or JSON file", `The file names the entry and carries the gateway's own configuration for each
server behind it. Servers of the entry that the file does not list are deleted:

  name: tools
  servers:
    - name: weather
      spec:
        mcp:
          host: http://weather.tools.svc/mcp
  settings:
    prefixMode: always
  policies:
    authorization:
      rules:
        - source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/team-a/")

The policies apply to every server of the entry. This one admits only agents in
the namespace team-a. Settings and policies that the file leaves out are deleted.`,
			func(ctx context.Context, cmd *cobra.Command, c *client.CatalogClient, format clioutput.Format, data []byte) error {
				server := &apiv1.MCPServer{}
				if err := decodeEntry(data, server); err != nil {
					return err
				}
				response, err := c.ApplyMCPServer(ctx, &apiv1.ApplyMCPServerRequest{McpServer: server})
				if err != nil {
					return fmt.Errorf("apply catalog MCP server %q: %w", server.GetName(), err)
				}
				if format == clioutput.FormatJSON {
					return clioutput.WriteProto(cmd.OutOrStdout(), response.GetMcpServer())
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "mcpserver %q applied\n", response.GetMcpServer().GetName())
				return err
			}),
		&cobra.Command{
			Use: "delete NAME", Short: "Delete a catalog MCP server and every server behind it", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					if _, err := c.DeleteMCPServer(ctx, &apiv1.DeleteMCPServerRequest{Name: args[0]}); err != nil {
						return fmt.Errorf("delete catalog MCP server %q: %w", args[0], err)
					}
					return writeDeleted(cmd.OutOrStdout(), format, "mcpserver", args[0])
				})
			},
		},
	)
	return cmd
}

// NewCatalogCmd constructs the commands for the rest of the gateway's model and
// MCP configuration.
func NewCatalogCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "catalog", Short: "Manage the shared configuration of the egress gateway's catalog",
		Long: `Manage the gateway's configuration that models and MCP servers share:

  llm.provider      A provider that models refer to by name
  llm.virtualModel  A model that routes to other models; an Agent names it like a model
  llm.policy        A policy for every model, such as authorization
  llm.apiKey        A key for callers of the models; requires the llm.policy apiKey
  mcp.policy        A policy for every MCP server
  modelCatalog      Model prices and limits

Use "kagent model" and "kagent mcpserver" for the models and MCP servers themselves.`,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use: "list [KIND]", Short: "List the resources of one kind, or of every kind", Args: cobra.MaximumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				request := &apiv1.ListCatalogResourcesRequest{}
				if len(args) == 1 {
					request.Kind = args[0]
				}
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					response, err := c.ListCatalogResources(ctx, request)
					if err != nil {
						return err
					}
					if format == clioutput.FormatJSON {
						return clioutput.WriteProto(cmd.OutOrStdout(), response)
					}
					return writeResourcesTable(cmd.OutOrStdout(), response.GetResources())
				})
			},
		},
		newApplyCmd("Create or replace a catalog resource from a YAML or JSON file", `The file names the kind and carries the gateway's own configuration:

  kind: llm.virtualModel
  value:
    name: smart
    routing:
      weighted:
        targets:
          - model: gpt-5
            weight: 1

A policy also needs an id, the policy's name:

  kind: llm.policy
  id: authorization
  value:
    rules:
      - source.spiffeId.startsWith("spiffe://substrate-actor.local/worker-for-actor/team-a/")

An llm.apiKey without an id creates a key. When the value has no key, the gateway
generates one and it is printed once; it cannot be read again.`,
			func(ctx context.Context, cmd *cobra.Command, c *client.CatalogClient, format clioutput.Format, data []byte) error {
				resource := &apiv1.CatalogResource{}
				if err := decodeEntry(data, resource); err != nil {
					return err
				}
				response, err := c.ApplyCatalogResource(ctx, &apiv1.ApplyCatalogResourceRequest{Resource: resource})
				if err != nil {
					return fmt.Errorf("apply catalog resource: %w", err)
				}
				applied := response.GetResource()
				if format == clioutput.FormatJSON {
					return clioutput.WriteProto(cmd.OutOrStdout(), applied)
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %q applied\n", applied.GetKind(), applied.GetId()); err != nil {
					return err
				}
				if key := applied.GetValue().GetStructValue().GetFields()["key"].GetStringValue(); applied.GetKind() == "llm.apiKey" && key != "" {
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "key: %s\n", key)
				}
				return err
			}),
		&cobra.Command{
			Use: "delete KIND ID", Short: "Delete a catalog resource by the id it is listed with", Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
					if _, err := c.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: args[0], Id: args[1]}); err != nil {
						return fmt.Errorf("delete catalog resource %s/%s: %w", args[0], args[1], err)
					}
					return writeDeleted(cmd.OutOrStdout(), format, args[0], args[1])
				})
			},
		},
	)
	return cmd
}

type applyFunc func(ctx context.Context, cmd *cobra.Command, c *client.CatalogClient, format clioutput.Format, data []byte) error

func newApplyCmd(short, long string, apply applyFunc) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use: "apply -f FILE", Short: short, Long: long, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Read the entry before connecting, so a bad file fails without a server.
			data, err := readEntry(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
				return apply(ctx, cmd, c, format, data)
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "YAML or JSON file with the entry; - reads standard input")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func withClient(cmd *cobra.Command, run func(context.Context, *client.CatalogClient, clioutput.Format) error) (err error) {
	options, err := connection.OptionsFromCommand(cmd)
	if err != nil {
		return err
	}
	value, err := clioutput.FromCommand(cmd)
	if err != nil {
		return err
	}
	format, err := clioutput.Parse(value)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if options.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, options.Timeout)
		defer cancel()
	}
	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close()) }()
	return run(ctx, session.API.Catalog, format)
}

func readEntry(file string, stdin io.Reader) ([]byte, error) {
	if file == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, fmt.Errorf("read entry from standard input: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read entry file: %w", err)
	}
	return data, nil
}

// decodeEntry reads a YAML or JSON entry. Unknown fields are errors, so a
// misspelled key is not silently dropped.
func decodeEntry(data []byte, entry proto.Message) error {
	encoded, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return fmt.Errorf("decode entry: %w", err)
	}
	if err := protojson.Unmarshal(encoded, entry); err != nil {
		return fmt.Errorf("decode entry: %w", err)
	}
	return nil
}

func writeDeleted(out io.Writer, format clioutput.Format, kind, name string) error {
	if format == clioutput.FormatJSON {
		return clioutput.WriteJSON(out, map[string]string{"name": name, "status": "deleted"})
	}
	_, err := fmt.Fprintf(out, "%s %q deleted\n", kind, name)
	return err
}

func writeModelsTable(out io.Writer, models []*apiv1.Model) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tSOURCE\tREVISION"); err != nil {
		return err
	}
	for _, model := range models {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", model.GetName(), model.GetSource(), model.GetRevision()); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeResourcesTable(out io.Writer, resources []*apiv1.CatalogResource) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "KIND\tID\tSOURCE\tREVISION"); err != nil {
		return err
	}
	for _, resource := range resources {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", resource.GetKind(), resource.GetId(), resource.GetSource(), resource.GetRevision()); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeMCPServersTable(out io.Writer, servers []*apiv1.MCPServer) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tSERVERS\tSOURCE"); err != nil {
		return err
	}
	for _, server := range servers {
		var names, sources []string
		for _, target := range server.GetServers() {
			names = append(names, target.GetName())
			if source := target.GetSource(); source != "" && !slices.Contains(sources, source) {
				sources = append(sources, source)
			}
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", server.GetName(), strings.Join(names, ","), strings.Join(sources, ",")); err != nil {
			return err
		}
	}
	return w.Flush()
}
