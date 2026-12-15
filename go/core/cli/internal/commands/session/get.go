// Package session implements Session CLI commands.
package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	clioutput "github.com/kagent-dev/kagent/go/core/cli/internal/output"
)

const maxPageSize = 100

type getClient interface {
	GetSession(context.Context, *apiv1.GetSessionRequest) (*apiv1.GetSessionResponse, error)
	ListSessions(context.Context, *apiv1.ListSessionsRequest) (*apiv1.ListSessionsResponse, error)
}

// GetCfg configures Session get and list operations.
type GetCfg struct {
	OutputFormat string
	SessionID    string
	PageSize     int32
	PageToken    string
}

// runGet gets one Session or lists the caller's Sessions.
func runGet(
	ctx context.Context,
	options connection.Options,
	cfg *GetCfg,
	out io.Writer,
) (err error) {
	format, err := clioutput.Parse(cfg.OutputFormat)
	if err != nil {
		return err
	}
	if err := validateGetCfg(cfg); err != nil {
		return err
	}

	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, session.Close())
	}()
	return get(ctx, session.API.Session, cfg, format, out)
}

func validateGetCfg(cfg *GetCfg) error {
	if cfg.PageSize < 0 || cfg.PageSize > maxPageSize {
		return fmt.Errorf("page size must be between 1 and %d, or 0 for the server default", maxPageSize)
	}
	if cfg.SessionID == "" {
		return nil
	}
	sessionID, err := uuid.Parse(cfg.SessionID)
	if err != nil {
		return fmt.Errorf("invalid Session ID %q: %w", cfg.SessionID, err)
	}
	cfg.SessionID = sessionID.String()
	if cfg.PageSize != 0 || cfg.PageToken != "" {
		return errors.New("pagination flags cannot be used when getting one Session")
	}
	return nil
}

func get(
	ctx context.Context,
	client getClient,
	cfg *GetCfg,
	format clioutput.Format,
	out io.Writer,
) error {
	if cfg.SessionID != "" {
		response, err := client.GetSession(ctx, &apiv1.GetSessionRequest{
			SessionId: cfg.SessionID,
		})
		if err != nil {
			return fmt.Errorf("get Session: %w", err)
		}
		if response.GetSession() == nil {
			return errors.New("get Session returned no Session")
		}
		if format == clioutput.FormatJSON {
			return clioutput.WriteProto(out, response)
		}
		return writeSessionsTable(out, []*apiv1.Session{response.GetSession()}, "")
	}

	response, err := client.ListSessions(ctx, &apiv1.ListSessionsRequest{

		Page: &apiv1.PageRequest{Limit: cfg.PageSize, PageToken: cfg.PageToken},
	})
	if err != nil {
		return fmt.Errorf("list Sessions: %w", err)
	}
	if response == nil {
		return errors.New("list Sessions returned no response")
	}
	if format == clioutput.FormatJSON {
		return clioutput.WriteProto(out, response)
	}
	return writeSessionsTable(out, response.GetSessions(), response.GetPage().GetNextPageToken())
}

func writeSessionsTable(w io.Writer, sessions []*apiv1.Session, nextPageToken string) error {
	tw := table.NewWriter()
	tw.AppendHeader(table.Row{"ID", "AGENT", "STATE", "CREATED", "UPGRADE"})
	for _, session := range sessions {
		if session == nil {
			continue
		}
		tw.AppendRow(table.Row{
			session.GetId(),
			session.GetAgent().GetRef().GetNamespace() + "/" + session.GetAgent().GetRef().GetName(),
			strings.TrimPrefix(session.GetState().String(), "RUNTIME_STATE_"),
			formatTimestamp(session.GetCreatedAt()),
			upgradeHint(session),
		})
	}
	output := tw.Render()
	if nextPageToken != "" {
		output += "\nNext page token: " + nextPageToken
	}
	if _, err := fmt.Fprintln(w, output); err != nil {
		return fmt.Errorf("write Session output: %w", err)
	}
	return nil
}

// upgradeHint abbreviates the newer Agent revision a Session can upgrade to.
func upgradeHint(session *apiv1.Session) string {
	revision := session.GetAvailableRevision()
	if len(revision) > 12 {
		revision = revision[:12]
	}
	return revision
}

func formatTimestamp(timestamp *timestamppb.Timestamp) string {
	if timestamp == nil {
		return ""
	}
	return timestamp.AsTime().UTC().Format(time.RFC3339)
}

func newReadCmd(list bool) *cobra.Command {
	cfg := &GetCfg{}
	cmd := &cobra.Command{
		Use:   "get ID",
		Short: "Get a Session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			format, err := clioutput.FromCommand(cmd)
			if err != nil {
				return err
			}
			var sessionID string
			if len(args) == 1 {
				sessionID = args[0]
				if sessionID == "" {
					return errors.New("session ID must not be empty")
				}
			}
			cfg.OutputFormat = format
			cfg.SessionID = sessionID
			return runGet(cmd.Context(), options, cfg, cmd.OutOrStdout())
		},
	}
	if list {
		cmd.Use = "list"
		cmd.Short = "List your Sessions"
		cmd.Args = cobra.NoArgs
		cmd.Flags().Int32Var(&cfg.PageSize, "page-size", 0, "Number of Sessions to return (default 50, maximum 100)")
		cmd.Flags().StringVar(&cfg.PageToken, "page-token", "", "Token returned by the previous page")
	}
	return cmd
}
