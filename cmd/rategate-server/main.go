// Command rategate-server runs the RateGate gRPC + REST server.
//
// Flags:
//
//	--config <path>         path to a YAML config file (optional)
//	--store <memory|redis|redis-cluster>  overrides store.backend
//	--redis-addr <host:port>  overrides redis.addr (single-node redis only)
//	--grpc-port <n>         overrides server.grpc_port
//	--rest-port <n>         overrides server.rest_port
//	--version               print version and exit
//
// Environment variables (RATEGATE_*) take precedence over the config file
// but are overridden by flags. See internal/config for the full schema.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/server"
	"github.com/Abolfazlrwm/rategate/internal/store"
	"github.com/Abolfazlrwm/rategate/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "rategate-server: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "", "path to a YAML config file")
	storeBackend := flag.String("store", "", "override store.backend (memory|redis|redis-cluster)")
	redisAddr := flag.String("redis-addr", "", "override redis.addr")
	grpcPort := flag.Int("grpc-port", 0, "override server.grpc_port")
	restPort := flag.Int("rest-port", 0, "override server.rest_port")
	versionFlag := flag.Bool("version", false, "print rategate-server version and exit")
	flag.Parse()

	if *versionFlag {
		fmt.Println(version.String())
		return nil
	}

	v := config.New()
	if *cfgPath != "" {
		v.SetConfigFile(*cfgPath)
	}
	cfg, err := config.Load(v)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	applyFlags(cfg, *storeBackend, *redisAddr, *grpcPort, *restPort)
	// Flags are applied after config.Load validated the file/env values, so
	// validate again: `--store=redis-cluster` without cluster.addrs, or
	// `--store=redis` with an adaptive policy, must fail fast here.
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	logger := observability.NewLogger(cfg.Log.Level, cfg.Log.Format)
	logger.Info("starting rategate-server", "version", version.String(), "config", redactedSnapshot(cfg))

	// Observability. Metrics and tracing are each honored only when enabled
	// in config; disabled tracing installs a no-op provider.
	var metrics *observability.Metrics
	var metricsHandler http.Handler
	if cfg.Observability.MetricsEnabled {
		var reg *prometheus.Registry
		metrics, reg = observability.NewMetrics()
		metricsHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg})
	}
	otlpEndpoint := ""
	if cfg.Observability.TracingEnabled {
		otlpEndpoint = cfg.Observability.OTLPEndpoint
	}
	tp, err := observability.InitTracingWithRatio(context.Background(), otlpEndpoint,
		cfg.Observability.ServiceName, cfg.Observability.TraceSampleRatio)
	if err != nil {
		return fmt.Errorf("init tracing: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tp.Shutdown(shutdownCtx)
	}()

	// Store
	s, err := buildStore(cfg)
	if err != nil {
		return fmt.Errorf("build store: %w", err)
	}
	defer s.Close()

	// Core server
	core := server.New(cfg, s, metrics, logger)

	// set once the janitor starts; stop is invoked on shutdown
	var janitorStop func()

	// gRPC listener
	grpcAddr := fmt.Sprintf("%s:%d", cfg.Server.GRPCHost, cfg.Server.GRPCPort)
	grpcLis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", grpcAddr)
	if err != nil {
		return fmt.Errorf("listen grpc: %w", err)
	}

	// gRPC server with the RateGateService + health, plus the admin service
	// (Phase 2) for runtime policy CRUD alongside the check API. Keepalive
	// enforcement guards against misbehaving clients that ping too aggressively;
	// the server parameters tell clients to ping every 30s and declare the
	// connection dead after 10s without a pong (so stale connections are
	// reaped without waiting for a TCP timeout).
	grpcOpts := append(core.ServerOptions(),
		grpc.MaxRecvMsgSize(int(cfg.Server.EffectiveMaxRequestBytes())),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second, // reject pings more frequent than this
			PermitWithoutStream: true,             // allow pings even when no RPC is active
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second, // suggest a ping after 30s idle
			Timeout: 10 * time.Second, // wait 10s for a pong before closing
		}),
	)
	grpcSrv := grpc.NewServer(grpcOpts...)
	grpcAdapter := server.NewGRPCServer(core)
	grpcAdapter.RegisterServer(grpcSrv)
	server.NewGRPCAdminServer(core).RegisterServer(grpcSrv)

	// REST server (Gin) with the /metrics handler bound to our private
	// registry (nil when metrics are disabled).
	restAdapter := server.NewHTTPServer(core, metricsHandler)
	restAddr := fmt.Sprintf("%s:%d", cfg.Server.RESTHost, cfg.Server.RESTPort)
	restSrv := &http.Server{
		Addr:         restAddr,
		Handler:      restAdapter.Engine(),
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		// ReadHeaderTimeout bounds slow-header (Slowloris) clients even if
		// read_timeout is configured as 0; IdleTimeout reaps idle
		// keep-alive connections.
		ReadHeaderTimeout: readHeaderTimeout(cfg.Server.ReadTimeout),
		IdleTimeout:       cfg.Server.EffectiveIdleTimeout(),
		MaxHeaderBytes:    64 << 10,
	}

	core.MarkReady()

	// Janitor: the memory backend has no per-key TTL, so without periodic
	// sweeps the state maps grow once for every unique identifier ever seen.
	// Only the memory backend needs this; Redis keys carry TTLs already.
	janitorStop = startMemoryJanitor(cfg, s, logger)

	// Start listeners
	errCh := make(chan error, 2)
	go func() {
		logger.Info("grpc listening", "addr", grpcLis.Addr().String())
		if err := grpcSrv.Serve(grpcLis); err != nil {
			errCh <- fmt.Errorf("grpc serve: %w", err)
		}
	}()
	go func() {
		logger.Info("rest listening", "addr", restAddr)
		if err := restSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("rest serve: %w", err)
		}
	}()

	// Graceful shutdown on SIGINT/SIGTERM
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		logger.Info("received signal, shutting down", "signal", sig.String())
	case err := <-errCh:
		logger.Error("server error", "error", err)
	}

	core.MarkNotReady()
	janitorStop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	grpcSrv.GracefulStop()
	_ = restSrv.Shutdown(shutdownCtx)
	logger.Info("shutdown complete")
	return nil
}

// readHeaderTimeout derives the header-read deadline from read_timeout,
// falling back to 5s when read_timeout is disabled (0).
func readHeaderTimeout(read time.Duration) time.Duration {
	if read > 0 {
		return read
	}
	return 5 * time.Second
}

// applyFlags overlays command-line overrides on the loaded config.
func applyFlags(cfg *config.Config, backend, redisAddr string, grpcPort, restPort int) {
	if backend != "" {
		cfg.Store.Backend = backend
	}
	if redisAddr != "" {
		cfg.Redis.Addr = redisAddr
	}
	if grpcPort > 0 {
		cfg.Server.GRPCPort = grpcPort
	}
	if restPort > 0 {
		cfg.Server.RESTPort = restPort
	}
}

// buildStore constructs the Store based on the config backend.
func buildStore(cfg *config.Config) (store.Store, error) {
	switch cfg.Store.Backend {
	case "memory":
		return store.NewMemoryStore(store.MemoryOptions{
			TBShards:          cfg.Store.MemoryShards,
			SWShards:          cfg.Store.MemorySWShards,
			SWGranularity:     cfg.Store.MemorySWGran,
			SWApproximate:     cfg.Store.MemorySWApprox,
			AdaptiveShards:    cfg.Store.MemoryAdaptiveShards,
			AdaptiveMaxFactor: cfg.Store.MemoryAdaptiveMaxFactor,
		}), nil
	case "redis":
		return store.NewRedisStore(store.RedisOptions{
			Addr:      cfg.Redis.Addr,
			Password:  cfg.Redis.Password,
			DB:        cfg.Redis.DB,
			PoolSize:  cfg.Redis.PoolSize,
			KeyPrefix: cfg.Redis.Prefix,
		}), nil
	case "redis-cluster":
		return store.NewClusterStore(store.ClusterOptions{
			Addrs:         cfg.Cluster.Addrs,
			Password:      cfg.Cluster.Password,
			PoolSize:      cfg.Cluster.PoolSize,
			RouteRandomly: cfg.Cluster.RouteRandomly,
			MaxRedirects:  cfg.Cluster.MaxRedirects,
			KeyPrefix:     cfg.Cluster.Prefix,
		}), nil
	default:
		return nil, fmt.Errorf("unknown store backend %q", cfg.Store.Backend)
	}
}

// startMemoryJanitor sweeps idle key state out of the memory store on a
// fixed interval. Returns a stop func that terminates the goroutine.
func startMemoryJanitor(cfg *config.Config, st store.Store, logger *slog.Logger) func() {
	if cfg.Store.MemorySweepInterval < 0 || cfg.Store.Backend != "memory" {
		return func() {}
	}
	interval := cfg.Store.MemorySweepInterval
	if interval <= 0 {
		interval = time.Minute
	}
	idle := cfg.Store.MemorySweepIdle
	if idle <= 0 {
		idle = time.Hour
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				mem, ok := st.(interface {
					Sweep(now time.Time, idle time.Duration) int
				})
				if !ok {
					return
				}
				if removed := mem.Sweep(time.Now(), idle); removed > 0 {
					logger.Info("janitor swept idle keys", "removed", removed, "idle_threshold", idle.String())
				}
			}
		}
	}()
	return func() { close(stop); <-done }
}

// redactedSnapshot returns a map of non-sensitive config fields for logging.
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
	}
}

// keep slog referenced even if logging calls move into helpers.
var _ = slog.Info
