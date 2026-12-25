/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/core/pkg/auth/providers"
	"github.com/kagent-dev/kagent/go/core/pkg/config"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

// runController is Run, replaced in tests to observe the options the controller starts with.
var runController = Run

// Main starts the controller the way the kagent controller binary does: it
// registers and parses the controller flags on flag.CommandLine, loads and
// checks the configuration and its Secrets, sets up logging, and runs the
// controller until SIGINT or SIGTERM.
//
// An embedding binary passes customize to change the Options the controller
// starts with. It receives the loaded configuration and the Options the
// kagent controller would use, and returns the Options to run with. It is not
// called with --check-config. customize may be nil.
func Main(customize func(*configv1.ControllerConfig, Options) (Options, error)) error {
	path := flag.String("config", "/etc/kagent/controller.yaml", "Controller configuration file")
	check := flag.Bool("check-config", false, "Validate configuration and referenced files, then exit")
	level := flag.String("log-level", "", "Override the configured logging level")
	flag.Parse()
	return run(*path, *check, *level, customize)
}

func run(path string, check bool, level string, customize func(*configv1.ControllerConfig, Options) (Options, error)) error {
	cfg := &configv1.ControllerConfig{}
	if err := config.Load(path, cfg); err != nil {
		return err
	}
	config.DefaultController(cfg)
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "log-level" {
			cfg.Logging.Level = &level
		}
	})
	if err := config.Validate(cfg); err != nil {
		return err
	}
	config.ResolveControllerPaths(cfg, path)
	paths := []string{cfg.GetDatabase().GetReadWrite().GetUrlFile(), cfg.GetPush().GetSigningPrivateKeyFile()}
	// The owner login is unused when migrations are skipped, and its Secret may not be mounted.
	if !cfg.GetDatabase().GetSkipMigrations() {
		paths = append(paths, cfg.GetDatabase().GetOwner().GetUrlFile())
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, err := config.ReadSecret(path); err != nil {
			return err
		}
	}
	if path := cfg.GetPush().GetPreviousSigningPrivateKeyFile(); path != "" {
		if _, err := config.ReadSecret(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	anthropicSelfHostedSandboxesConfig, err := loadAnthropicSelfHostedSandboxesConfig(os.Getenv) //nolint:forbidigo // Registered integration settings read once at the executable boundary.
	if err != nil {
		slog.Default().Error("anthropic self-hosted sandboxes disabled due to invalid configuration", "error", err)
		anthropicSelfHostedSandboxesConfig = nil
	}
	if check {
		return nil
	}
	if err := SetupLogger(cfg.GetLogging().GetLevel(), logging.WithOTLP(cfg.GetTelemetry().GetBridgeLogs())); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	authenticator, err := controllerAuthenticator(cfg.GetServer().GetAuth().GetMode(), cfg.GetServer().GetAuth().GetUserIdClaim())
	if err != nil {
		return err
	}
	// These downward-API inputs describe this pod, not runtime defaults.
	podTelemetryDefaults(cfg, os.Getenv) //nolint:forbidigo // Private pod identity supplied by Helm.
	options := Options{Authenticator: authenticator, AnthropicSelfHostedSandboxes: anthropicSelfHostedSandboxesConfig}
	if customize != nil {
		if options, err = customize(cfg, options); err != nil {
			return err
		}
	}
	if err := runController(ctx, cfg, options); err != nil {
		slog.Default().ErrorContext(ctx, "controller stopped", "error", err)
		return err
	}
	return nil
}

func controllerAuthenticator(mode, userIDClaim string) (auth.AuthProvider, error) {
	switch mode {
	case "insecure":
		return providers.NewInsecure(), nil
	case "trusted-proxy":
		return providers.NewTrustedProxy(userIDClaim), nil
	default:
		return nil, fmt.Errorf("unsupported server.auth.mode %q", mode)
	}
}

func podTelemetryDefaults(cfg *configv1.ControllerConfig, getenv func(string) string) {
	if cfg.Telemetry.ResourceAttributes == nil {
		cfg.Telemetry.ResourceAttributes = map[string]string{}
	}
	for key, value := range map[string]string{
		"k8s.pod.name":        getenv("K8S_POD_NAME"),
		"k8s.pod.uid":         getenv("K8S_POD_UID"),
		"service.instance.id": getenv("K8S_POD_UID"),
		"k8s.node.name":       getenv("K8S_NODE_NAME"),
		"k8s.namespace.name":  cfg.GetKubernetes().GetNamespace(),
		"k8s.container.name":  "controller",
	} {
		if _, set := cfg.Telemetry.ResourceAttributes[key]; !set && value != "" {
			cfg.Telemetry.ResourceAttributes[key] = value
		}
	}
}
