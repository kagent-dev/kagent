package session

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/cli/internal/connection"
	clioutput "github.com/kagent-dev/kagent/go/core/cli/internal/output"
)

type lifecycleClient interface {
	CreateSession(context.Context, *apiv1.CreateSessionRequest) (*apiv1.CreateSessionResponse, error)
	DeleteSession(context.Context, *apiv1.DeleteSessionRequest) (*apiv1.DeleteSessionResponse, error)
	UpgradeSession(context.Context, *apiv1.UpgradeSessionRequest) (*apiv1.UpgradeSessionResponse, error)
}

// CreateCfg configures Session creation.
type CreateCfg struct {
	OutputFormat string
	Agent        string
	RequestID    string
}

// DeleteCfg configures Session deletion.
type DeleteCfg struct {
	OutputFormat string
	SessionID    string
	Force        bool
}

// UpgradeCfg configures a Session upgrade.
type UpgradeCfg struct {
	OutputFormat string
	SessionID    string
}

// runCreate creates a Session.
func runCreate(
	ctx context.Context,
	options connection.Options,
	cfg *CreateCfg,
	out io.Writer,
) (err error) {
	format, err := clioutput.Parse(cfg.OutputFormat)
	if err != nil {
		return err
	}
	ensureRequestID(cfg)

	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, session.Close())
	}()
	return create(ctx, session.API.Session, session.Namespace, cfg, format, out)
}

func ensureRequestID(cfg *CreateCfg) {
	if cfg.RequestID == "" {
		cfg.RequestID = uuid.NewString()
	}
}

// runDelete deletes a Session.
func runDelete(
	ctx context.Context,
	options connection.Options,
	cfg *DeleteCfg,
	out io.Writer,
) (err error) {
	format, err := clioutput.Parse(cfg.OutputFormat)
	if err != nil {
		return err
	}
	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, session.Close())
	}()
	return deleteSession(ctx, session.API.Session, cfg, format, out)
}

// runUpgrade moves a Session to a newer revision of its Agent.
func runUpgrade(
	ctx context.Context,
	options connection.Options,
	cfg *UpgradeCfg,
	out io.Writer,
) (err error) {
	format, err := clioutput.Parse(cfg.OutputFormat)
	if err != nil {
		return err
	}
	session, err := connection.OpenAPI(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, session.Close())
	}()
	return upgradeSession(ctx, session.API.Session, cfg, format, out)
}

func create(
	ctx context.Context,
	client lifecycleClient,
	namespace string,
	cfg *CreateCfg,
	format clioutput.Format,
	out io.Writer,
) error {
	response, err := createSession(ctx, client, namespace, cfg)
	if err != nil {
		return err
	}
	return writeLifecycleResult(out, format, response, response.GetSession())
}

func createSession(
	ctx context.Context,
	client lifecycleClient,
	namespace string,
	cfg *CreateCfg,
) (*apiv1.CreateSessionResponse, error) {
	response, err := client.CreateSession(ctx, &apiv1.CreateSessionRequest{
		Agent: &apiv1.ResourceReference{Namespace: namespace, Name: cfg.Agent}, RequestId: cfg.RequestID,
	})
	if err != nil {
		return nil, fmt.Errorf("create Session: %w", err)
	}
	if response.GetSession() == nil {
		return nil, errors.New("create Session returned no Session")
	}
	return response, nil
}

func deleteSession(
	ctx context.Context,
	client lifecycleClient,
	cfg *DeleteCfg,
	format clioutput.Format,
	out io.Writer,
) error {
	response, err := client.DeleteSession(ctx, &apiv1.DeleteSessionRequest{
		SessionId: cfg.SessionID, Force: cfg.Force,
	})
	if status.Code(err) == codes.Aborted {
		return fmt.Errorf("delete Session: work is active or pending; stop active turns or use --force, and retry any pending lifecycle operation: %w", err)
	}
	if err != nil {
		return fmt.Errorf("delete Session: %w", err)
	}
	if response.GetSession() == nil {
		return errors.New("delete Session returned no Session")
	}
	return writeLifecycleResult(out, format, response, response.GetSession())
}

func upgradeSession(
	ctx context.Context,
	client lifecycleClient,
	cfg *UpgradeCfg,
	format clioutput.Format,
	out io.Writer,
) error {
	response, err := client.UpgradeSession(ctx, &apiv1.UpgradeSessionRequest{
		SessionId: cfg.SessionID,
	})
	switch status.Code(err) {
	case codes.Aborted:
		return fmt.Errorf("upgrade Session: other lifecycle work is in progress; retry once it finishes: %w", err)
	case codes.Unavailable:
		return fmt.Errorf("upgrade Session: the upgrade may still be pending; run the command again to continue it: %w", err)
	}
	if err != nil {
		return fmt.Errorf("upgrade Session: %w", err)
	}
	if response.GetSession() == nil {
		return errors.New("upgrade Session returned no Session")
	}
	return writeLifecycleResult(out, format, response, response.GetSession())
}

func writeLifecycleResult(
	w io.Writer,
	format clioutput.Format,
	response proto.Message,
	session *apiv1.Session,
) error {
	if format == clioutput.FormatJSON {
		return clioutput.WriteProto(w, response)
	}
	return writeSessionsTable(w, []*apiv1.Session{session}, "")
}

func newCreateCmd() *cobra.Command {
	cfg := &CreateCfg{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a Session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			format, err := clioutput.FromCommand(cmd)
			if err != nil {
				return err
			}
			cfg.OutputFormat = format
			return runCreate(cmd.Context(), options, cfg, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&cfg.Agent, "agent", "", "Agent name")
	cmd.Flags().StringVar(&cfg.RequestID, "request-id", "", "Idempotency key (generated when omitted)")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func newDeleteCmd() *cobra.Command {
	cfg := &DeleteCfg{}
	cmd := &cobra.Command{
		Use:   "delete ID",
		Short: "Delete a Session",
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
			cfg.OutputFormat = format
			cfg.SessionID = args[0]
			return runDelete(cmd.Context(), options, cfg, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&cfg.Force, "force", false, "Terminate ongoing turns and delete the Session")
	return cmd
}

func newUpgradeCmd() *cobra.Command {
	cfg := &UpgradeCfg{}
	cmd := &cobra.Command{
		Use:   "upgrade ID",
		Short: "Upgrade a Session to a newer revision of its Agent",
		Long: `Upgrade a Session to a newer revision of its Agent, keeping the conversation.

The Session must be idle: finish, answer, or cancel any turn first. If the new
revision cannot run the Session, it stays on its current revision.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			options, err := connection.OptionsFromCommand(cmd)
			if err != nil {
				return err
			}
			format, err := clioutput.FromCommand(cmd)
			if err != nil {
				return err
			}
			cfg.OutputFormat = format
			cfg.SessionID = args[0]
			return runUpgrade(cmd.Context(), options, cfg, cmd.OutOrStdout())
		},
	}
	return cmd
}
