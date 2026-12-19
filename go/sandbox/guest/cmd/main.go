// Copyright 2026 The kagent Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/agent-substrate/env/guest"
	"github.com/agent-substrate/env/guest/filesystem"
	ateenvv1alpha "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"google.golang.org/protobuf/encoding/protojson"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/pkg/logging"
	"github.com/kagent-dev/kagent/go/pkg/workspace"
)

func main() {
	cfg := guest.Config{EnableProcess: true, EnableFileSystem: true}
	flag.StringVar(&cfg.ListenAddr, "listen", ":80", "address to serve the guest API on")
	flag.StringVar(&cfg.Workspace, "workspace", "/data/workspace", "default process working directory and file API root")
	flag.StringVar(&cfg.LogDir, "log-dir", "/data/guest-logs", "directory for process output logs")
	logLevel := flag.String("log-level", "info", "logging level (debug, info, warn, error)")
	source := flag.String("workspace-source", "", "compiled Git workspace source (JSON)")
	flag.Parse()
	workingDirectory := cfg.Workspace

	logger, err := logging.New(os.Stderr, *logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(logging.IntoContext(context.Background(), logger), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *source != "" {
		var compiled configv1.GitWorkspaceConfig
		if err := protojson.Unmarshal([]byte(*source), &compiled); err != nil {
			logger.ErrorContext(ctx, "invalid workspace source", "error", err)
			os.Exit(1)
		}
		if cfg.Workspace != workspace.Path("/data") {
			logger.ErrorContext(ctx, "repository workspace must be /data/workspace")
			os.Exit(1)
		}
		if err := workspace.Initialize(ctx, "/data", &compiled); err != nil {
			logger.ErrorContext(ctx, "failed to initialize workspace", "error", err)
			os.Exit(1)
		}
		workingDirectory, err = workspace.ResolveWorkingDirectory("/data", &compiled)
		if err != nil {
			logger.ErrorContext(ctx, "invalid workspace working directory", "error", err)
			os.Exit(1)
		}
	}
	if err := run(ctx, cfg, workingDirectory); err != nil {
		logger.ErrorContext(ctx, "sandbox guest stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg guest.Config, workingDirectory string) error {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("failed to listen for guest API: %w", err)
	}
	return serve(ctx, cfg, listener, workingDirectory)
}

// serve owns the listener, including cleanup when service initialization fails.
func serve(ctx context.Context, cfg guest.Config, listener net.Listener, workingDirectory string) error {
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			logging.FromContext(ctx).ErrorContext(ctx, "failed to close guest listener", "error", err)
		}
	}()
	// A fresh durable volume mounted at /data has no workspace directory, even
	// if the image included /data/workspace. Create it before readiness because
	// StartProcess uses it as the default working directory and does not create it.
	if cfg.Workspace != "" {
		if err := os.MkdirAll(cfg.Workspace, 0o755); err != nil {
			return fmt.Errorf("failed to create guest workspace: %w", err)
		}
	}
	// Keep file access rooted at the complete workspace when commands start below it.
	processConfig := cfg
	if workingDirectory != "" {
		processConfig.Workspace = workingDirectory
	}
	processConfig.EnableFileSystem = false
	grpcServer, cleanup, err := guest.NewServer(processConfig)
	if err != nil {
		return fmt.Errorf("failed to initialize guest services: %w", err)
	}
	defer cleanup()
	if cfg.EnableFileSystem {
		ateenvv1alpha.RegisterFileSystemServiceServer(grpcServer, filesystem.NewService(filesystem.Config{RootDirectory: cfg.Workspace}))
	}
	// End output observers before upstream cleanup waits for RPCs to finish.
	defer grpcServer.Stop()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("ok\n")); err != nil {
			logging.FromContext(ctx).DebugContext(r.Context(), "failed to write readiness response", "error", err)
		}
	})
	mux.Handle("/", grpcServer)

	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{
		Handler:           mux,
		Protocols:         &protocols,
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- server.Serve(listener) }()
	logging.FromContext(ctx).InfoContext(ctx, "starting sandbox guest", "listen_address", listener.Addr().String(), "workspace", cfg.Workspace, "log_dir", cfg.LogDir)

	select {
	case err = <-serveErrors:
	case <-ctx.Done():
		logging.FromContext(ctx).InfoContext(ctx, "stopping sandbox guest")
		grpcServer.Stop()
		if err := server.Close(); err != nil {
			return fmt.Errorf("failed to close guest listener: %w", err)
		}
		err = <-serveErrors
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("failed to serve guest API: %w", err)
	}
	return nil
}
