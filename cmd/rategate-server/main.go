// Command rategate-server runs the RateGate gRPC + REST server.
//
// Usage:
//
//	rategate-server [flags]
//
// Flags:
//
//	--config <path>       YAML config file (default: ./rategate.yaml, ./config/, /etc/rategate/)
//	--store <backend>     override store.backend (memory | redis | redis-cluster)
//	--redis-addr <addr>   override redis.addr
//	--grpc-port <n>       override server.grpc_port
//	--rest-port <n>       override server.rest_port
//	--validate            load and validate the configuration, then exit
//	--version             print the version and exit
//
// Precedence is flag > RATEGATE_* environment > config file > defaults.
//
// Signals: SIGINT/SIGTERM shut down gracefully; SIGHUP reloads policies from
// the config file.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Abolfazlrwm/rategate/internal/app"
	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "rategate-server: %v\n", err)
		os.Exit(1)
	}
}

type flags struct {
	config, store, redisAddr string
	grpcPort, restPort       int
	validate, version        bool
}

func parseFlags(args []string) (flags, error) {
	var f flags
	fs := flag.NewFlagSet("rategate-server", flag.ContinueOnError)
	fs.StringVar(&f.config, "config", "", "path to a YAML config file")
	fs.StringVar(&f.store, "store", "", "override store.backend (memory|redis|redis-cluster)")
	fs.StringVar(&f.redisAddr, "redis-addr", "", "override redis.addr")
	fs.IntVar(&f.grpcPort, "grpc-port", 0, "override server.grpc_port")
	fs.IntVar(&f.restPort, "rest-port", 0, "override server.rest_port")
	fs.BoolVar(&f.validate, "validate", false, "validate the configuration and exit")
	fs.BoolVar(&f.version, "version", false, "print the version and exit")
	return f, fs.Parse(args)
}

// overrides applies command-line flags on top of file and environment values.
func (f flags) overrides(cfg *config.Config) {
	if f.store != "" {
		cfg.Store.Backend = f.store
	}
	if f.redisAddr != "" {
		cfg.Redis.Addr = f.redisAddr
	}
	if f.grpcPort > 0 {
		cfg.Server.GRPCPort = f.grpcPort
	}
	if f.restPort > 0 {
		cfg.Server.RESTPort = f.restPort
	}
}

func run(args []string) error {
	f, err := parseFlags(args)
	if err != nil {
		return err
	}
	if f.version {
		fmt.Println(version.String())
		return nil
	}

	loader := config.NewLoader(f.config, f.overrides)
	cfg, err := loader.Load()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if f.validate {
		file := loader.File()
		if file == "" {
			file = "(none; defaults and environment)"
		}
		fmt.Printf("configuration OK: file=%s backend=%s policies=%d\n", file, cfg.Store.Backend, len(cfg.Policies))
		return nil
	}

	logger := observability.NewLogger(cfg.Log.Level, cfg.Log.Format)
	logger.Info("starting rategate-server", "version", version.String(), "config_file", loader.File(), "config", redactedSnapshot(cfg))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx, cfg, loader, logger)
	if err != nil {
		return err
	}
	go reloadOnSIGHUP(ctx, a, logger)
	return a.Run(ctx)
}

func reloadOnSIGHUP(ctx context.Context, a *app.App, logger *slog.Logger) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
			logger.Info("SIGHUP received; reloading configuration")
			_ = a.Reload() // the outcome is logged by Reload
		}
	}
}

// redactedSnapshot is the subset of the configuration that is safe to log.
func redactedSnapshot(cfg *config.Config) map[string]any {
	return map[string]any{
		"store_backend":          cfg.Store.Backend,
		"default_algorithm":      cfg.Store.DefaultAlgorithm,
		"fail_open":              cfg.Store.FailOpen,
		"grpc_port":              cfg.Server.GRPCPort,
		"rest_port":              cfg.Server.RESTPort,
		"redis_addr":             cfg.Redis.Addr,
		"policies":               len(cfg.Policies),
		"metrics_enabled":        cfg.Observability.MetricsEnabled,
		"tracing_enabled":        cfg.Observability.TracingEnabled,
		"auth_enabled":           cfg.Server.APIKey != "",
		"admin_auth_enabled":     cfg.Server.AdminAPIKey != "",
		"require_named_policies": cfg.Server.RequireNamedPolicies,
		"max_key_length":         cfg.Server.EffectiveMaxKeyLength(),
		"config_poll_interval":   cfg.Server.ConfigPollInterval.String(),
	}
}
