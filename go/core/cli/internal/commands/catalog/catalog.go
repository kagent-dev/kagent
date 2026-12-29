// Package catalog implements the commands that manage the egress gateway's
// catalog of models and MCP servers.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/kagent-dev/kagent/go/api/client"
	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	clioutput "github.com/kagent-dev/kagent/go/core/cli/internal/output"
)

// NewCmd constructs the commands for the gateway's catalog.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "catalog", Short: "Manage the models and MCP servers that the egress gateway serves",
		Long: `Manage the catalog of models and MCP servers that the egress gateway serves to
agents. The gateway owns the catalog. An Agent names a Model, a VirtualModel or an
MCPServer; the other kinds configure how those are served:

  Model            A model
  VirtualModel     A model that routes to other models; an Agent names it with kind Model
  MCPServer        One or more MCP servers behind one address
  ModelProvider    A provider that models refer to by name
  ModelPolicy      A policy for every model, such as authorization
  ModelAPIKey      A key for callers of the models; requires the ModelPolicy apiKey
  MCPServerPolicy  A policy for every MCP server
  ModelCatalog     Model prices and limits`,
	}
	cmd.AddCommand(newApplyCmd(), newListCmd(), newDeleteCmd())
	return cmd
}

func newApplyCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use: "apply -f FILE", Short: "Create or replace catalog entries from a YAML or JSON file", Args: cobra.NoArgs,
		Long: `Create or replace catalog entries. Each has a kind, a name, and a spec with the
gateway's own configuration. A YAML file can hold several, separated by "---".
They are applied in order, so put an entry after those it refers to:

  kind: Model
  name: gpt-5
  spec:
    provider: openAI
    params:
      baseUrl: https://api.openai.com/v1
      apiKey: $OPENAI_API_KEY
  ---
  kind: MCPServer
  name: tools
  spec:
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

The gateway reads an apiKey that starts with "$" from its own environment.

An MCPServer's policies apply to every server behind it; this one admits only agents
in the namespace team-a. Servers, settings and policies that the file leaves out
are deleted.

A policy's name says what it does, such as authorization. A ModelAPIKey without a
name creates a key. When its spec has no key, the gateway generates one and it is
printed once; it cannot be read again.

"kagent catalog list" shows each secret as <redacted>. Applying an entry that still
says <redacted> keeps the secret the catalog holds.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Read every entry before connecting, so a file that does not parse changes nothing.
			data, err := readFile(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			entries, err := decodeEntries(data)
			if err != nil {
				return err
			}
			return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
				applied := make([]entry, 0, len(entries))
				for _, e := range entries {
					stored, err := applyEntry(ctx, c, e)
					if err != nil {
						// What was applied before the failure stays, so report it.
						return errors.Join(writeApplied(cmd.OutOrStdout(), format, applied), fmt.Errorf("apply catalog %s %q: %w", e.Kind, e.Name, err))
					}
					applied = append(applied, stored)
				}
				return writeApplied(cmd.OutOrStdout(), format, applied)
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "YAML or JSON file with the entries; - reads standard input")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list [KIND]", Short: "List the entries of one kind, or of every kind", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := ""
			if len(args) == 1 {
				var err error
				if kind, err = parseKind(args[0]); err != nil {
					return err
				}
			}
			return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
				entries, err := listEntries(ctx, c, kind)
				if err != nil {
					return fmt.Errorf("list the catalog: %w", err)
				}
				if format == clioutput.FormatJSON {
					return clioutput.WriteJSON(cmd.OutOrStdout(), entries)
				}
				return writeTable(cmd.OutOrStdout(), entries)
			})
		},
	}
}

func newDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use: "delete KIND NAME", Short: "Delete a catalog entry", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind, err := parseKind(args[0])
			if err != nil {
				return err
			}
			name := args[1]
			return withClient(cmd, func(ctx context.Context, c *client.CatalogClient, format clioutput.Format) error {
				if _, err := c.DeleteCatalogResource(ctx, &apiv1.DeleteCatalogResourceRequest{Kind: kind, Name: name}); err != nil {
					return fmt.Errorf("delete catalog %s %q: %w", kind, name, err)
				}
				if format == clioutput.FormatJSON {
					return clioutput.WriteJSON(cmd.OutOrStdout(), map[string]string{"kind": kind, "name": name, "status": "deleted"})
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %q deleted\n", kind, name)
				return err
			})
		},
	}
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

func readFile(file string, stdin io.Reader) ([]byte, error) {
	if file == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, fmt.Errorf("read entries from standard input: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read entries file: %w", err)
	}
	return data, nil
}

func writeApplied(out io.Writer, format clioutput.Format, entries []entry) error {
	if format == clioutput.FormatJSON {
		return clioutput.WriteJSON(out, entries)
	}
	for _, e := range entries {
		if _, err := fmt.Fprintf(out, "%s %q applied\n", e.Kind, e.Name); err != nil {
			return err
		}
		if key := e.generatedKey(); key != "" {
			if _, err := fmt.Fprintf(out, "key: %s\n", key); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeTable(out io.Writer, entries []entry) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "KIND\tNAME\tSOURCE\tREVISION"); err != nil {
		return err
	}
	for _, e := range entries {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Kind, e.Name, strings.Join(e.sources(), ","), e.Revision); err != nil {
			return err
		}
	}
	return w.Flush()
}
