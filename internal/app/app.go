// Package app assembles a rategate-server from its configuration and owns the
// process lifecycle: binding listeners, readiness, graceful shutdown and
// configuration reloads. cmd/rategate-server is a thin wrapper around it,
// which keeps the lifecycle testable.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/policystore"
	"github.com/Abolfazlrwm/rategate/internal/server"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// App is a fully wired, not yet serving, rategate-server.
type App struct {
	cfg    *config.Config
	loader *config.Loader
	logger *slog.Logger

	store  store.Store
	core   *server.Server
	tracer *observability.TracerProvider

	grpcSrv    *grpc.Server
	grpcHealth interface{ Shutdown() }
	grpcLis    net.Listener
	restSrv    *http.Server
	restLis    net.Listener

	reloadMu    sync.Mutex
	fingerprint []byte

	// sharedPolicies is set when policy_store.backend is "redis".
	sharedPolicies *policystore.Redis
}

// New builds the store, observability and both transports, and binds the
// listeners. Binding here (rather than in Run) means a busy port or a bad
// address is reported before the process claims to be ready.
//
// loader may be nil, in which case Reload is unavailable.
func New(ctx context.Context, cfg *config.Config, loader *config.Loader, logger *slog.Logger) (*App, error) {
	a := &App{cfg: cfg, loader: loader, logger: logger}
	if err := a.build(ctx); err != nil {
		a.release(context.WithoutCancel(ctx))
		return nil, err
	}
	return a, nil
}

func (a *App) build(ctx context.Context) error {
	cfg := a.cfg
	var err error

	var metrics *observability.Metrics
	var metricsHandler http.Handler
	if cfg.Observability.MetricsEnabled {
		var reg *prometheus.Registry
		metrics, reg = observability.NewMetrics()
		metricsHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg})
	}

	endpoint := ""
	if cfg.Observability.TracingEnabled {
		endpoint = cfg.Observability.OTLPEndpoint
	}
	if a.tracer, err = observability.InitTracingWithRatio(ctx, endpoint,
		cfg.Observability.ServiceName, cfg.Observability.TraceSampleRatio); err != nil {
		return fmt.Errorf("init tracing: %w", err)
	}

	if a.store, err = buildStore(cfg); err != nil {
		return err
	}
	a.core = server.New(cfg, a.store, metrics, a.logger)
	if cfg.PolicyStore.Shared() {
		if err := a.attachSharedPolicies(ctx); err != nil {
			return err
		}
	}

	lc := net.ListenConfig{}
	if a.grpcLis, err = lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.Server.GRPCHost, fmt.Sprint(cfg.Server.GRPCPort))); err != nil {
		return fmt.Errorf("listen grpc: %w", err)
	}
	if a.restLis, err = lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.Server.RESTHost, fmt.Sprint(cfg.Server.RESTPort))); err != nil {
		return fmt.Errorf("listen rest: %w", err)
	}

	opts := append(a.core.ServerOptions(),
		grpc.MaxRecvMsgSize(int(cfg.Server.EffectiveMaxRequestBytes())),
		// Reject clients that ping more often than every 10s; ask idle
		// clients to ping every 30s and drop them after 10s without a reply.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
	)
	a.grpcSrv = grpc.NewServer(opts...)
	check := server.NewGRPCServer(a.core)
	check.RegisterServer(a.grpcSrv)
	a.grpcHealth = check.HealthServer()
	server.NewGRPCAdminServer(a.core).RegisterServer(a.grpcSrv)

	a.restSrv = &http.Server{
		Handler:      server.NewHTTPServer(a.core, metricsHandler).Engine(), //nolint:contextcheck // handlers use each request's own context
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
		// Bound header reads even when read_timeout is 0 (slowloris).
		ReadHeaderTimeout: readHeaderTimeout(cfg.Server.ReadTimeout),
		IdleTimeout:       cfg.Server.EffectiveIdleTimeout(),
		MaxHeaderBytes:    64 << 10,
	}

	if a.loader != nil {
		a.fingerprint, _ = a.loader.Fingerprint()
	}
	a.probeStore(ctx)
	return nil
}

// GRPCAddr is the bound gRPC address (useful with port 0).
func (a *App) GRPCAddr() string { return a.grpcLis.Addr().String() }

// RESTAddr is the bound REST address (useful with port 0).
func (a *App) RESTAddr() string { return a.restLis.Addr().String() }

// Run serves until ctx is canceled or a listener fails, then shuts down
// gracefully. It returns the listener error, if any, so the process can exit
// non-zero; a shutdown requested through ctx returns nil.
func (a *App) Run(ctx context.Context) error {
	errCh := make(chan error, 2)
	go func() {
		if err := a.grpcSrv.Serve(a.grpcLis); err != nil {
			errCh <- fmt.Errorf("grpc server: %w", err)
		}
	}()
	go func() {
		if err := a.restSrv.Serve(a.restLis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("rest server: %w", err)
		}
	}()

	a.core.MarkReady()
	a.logger.Info("serving", "grpc", a.GRPCAddr(), "rest", a.RESTAddr())

	bg, stopBackground := context.WithCancel(ctx)
	var wg sync.WaitGroup
	if sweeper, ok := a.store.(interface {
		Sweep(now time.Time, idle time.Duration) int
	}); ok && a.cfg.Store.MemorySweepInterval >= 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.runJanitor(bg, sweeper)
		}()
	}
	if a.sharedPolicies != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.followSharedPolicies(bg, &wg)
		}()
	}
	if a.loader != nil && a.cfg.Server.ConfigPollInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.pollConfig(bg)
		}()
	}

	var runErr error
	select {
	case <-ctx.Done():
		a.logger.Info("shutdown requested")
	case runErr = <-errCh:
		a.logger.Error("listener failed; shutting down", "error", runErr)
	}

	stopBackground()
	wg.Wait()
	// ctx may already be canceled; shutdown needs a live context of its own.
	a.shutdown(context.WithoutCancel(ctx))
	return runErr
}

// shutdown drains traffic: report not-ready first, keep serving for
// shutdown_delay so load balancers stop routing here, then stop accepting and
// wait up to shutdown_timeout for in-flight requests.
func (a *App) shutdown(ctx context.Context) {
	a.core.MarkNotReady()
	a.grpcHealth.Shutdown()
	if d := a.cfg.Server.ShutdownDelay; d > 0 {
		a.logger.Info("draining before shutdown", "delay", d.String())
		time.Sleep(d)
	}

	ctx, cancel := context.WithTimeout(ctx, a.cfg.Server.EffectiveShutdownTimeout())
	defer cancel()

	grpcDone := make(chan struct{})
	go func() {
		a.grpcSrv.GracefulStop()
		close(grpcDone)
	}()
	if err := a.restSrv.Shutdown(ctx); err != nil {
		a.logger.Warn("rest server did not drain in time", "error", err)
	}
	select {
	case <-grpcDone:
	case <-ctx.Done():
		// Long-lived streams (health Watch, reflection) never finish on
		// their own; cut them off once the deadline passes.
		a.logger.Warn("grpc server did not drain in time; closing remaining connections")
		a.grpcSrv.Stop()
		<-grpcDone
	}
	a.release(ctx)
	a.logger.Info("shutdown complete")
}

// release frees resources owned by the App. Safe to call on a partially
// constructed App.
func (a *App) release(ctx context.Context) {
	if a.grpcLis != nil {
		_ = a.grpcLis.Close()
	}
	if a.restLis != nil {
		_ = a.restLis.Close()
	}
	if a.store != nil {
		if err := a.store.Close(); err != nil {
			a.logger.Warn("closing store", "error", err)
		}
	}
	if a.tracer != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = a.tracer.Shutdown(ctx)
	}
}

// Reload re-reads the configuration and applies policy changes. Other
// settings need a restart; differences are logged so an operator notices.
// On any error the running policies are kept.
func (a *App) Reload() error {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	if a.loader == nil {
		return errors.New("reload: no configuration loader")
	}
	next, err := a.loader.Load()
	if err != nil {
		a.core.RecordConfigReload("error")
		a.logger.Error("config reload failed; keeping current policies", "error", err)
		return err
	}
	if a.sharedPolicies != nil {
		// The shared store is the source of truth; file policies only seed
		// an empty store.
		if !reflect.DeepEqual(a.cfg.Policies, next.Policies) {
			a.logger.Warn("policies in the config file changed but were not applied: policy_store.backend is redis; manage policies through the admin API")
		}
		a.core.RecordConfigReload("unchanged")
	} else if err := a.core.ReloadPolicies(next); err != nil {
		a.logger.Error("config reload rejected; keeping current policies", "error", err)
		return err
	}
	if changed := restartOnlyChanges(a.cfg, next); len(changed) > 0 {
		a.logger.Warn("config changes that need a restart were not applied", "sections", changed)
	}
	a.fingerprint, _ = a.loader.Fingerprint()
	return nil
}

// attachSharedPolicies connects the policy registry to the shared store in
// the limiter's Redis. A Redis outage at startup is not fatal: the instance
// serves the file's policies until the first successful sync.
func (a *App) attachSharedPolicies(ctx context.Context) error {
	rs, ok := a.store.(interface {
		SharedClient() (redis.UniversalClient, bool)
		KeyPrefix() string
	})
	if !ok {
		return fmt.Errorf("policy_store.backend=redis needs a Redis store, got %s", a.store.Name())
	}
	client, ok := rs.SharedClient()
	if !ok {
		return errors.New("policy_store.backend=redis: the Redis client does not support Pub/Sub")
	}
	a.sharedPolicies = policystore.NewRedis(client, rs.KeyPrefix())
	a.core.UseSharedPolicies(a.sharedPolicies)

	seeded, err := a.sharedPolicies.Seed(ctx, a.cfg.Policies)
	switch {
	case err != nil:
		a.logger.Warn("could not seed the shared policy store", "error", err)
	case seeded:
		a.logger.Info("seeded the shared policy store from the config file", "policies", len(a.cfg.Policies))
	}
	if err := a.core.SyncPolicies(ctx); err != nil {
		a.logger.Warn("shared policy store unreachable; serving file policies until it is", "error", err)
	}
	return nil
}

// followSharedPolicies keeps the local cache in sync with the shared store:
// immediately on change notifications, and every resync_interval regardless.
func (a *App) followSharedPolicies(ctx context.Context, wg *sync.WaitGroup) {
	changed := make(chan struct{}, 1)
	signal := func() {
		select {
		case changed <- struct{}{}:
		default: // a sync is already pending
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			if err := a.sharedPolicies.Watch(ctx, signal); err != nil {
				a.logger.Warn("policy change notifications interrupted; retrying", "error", err)
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
		}
	}()

	t := time.NewTicker(a.cfg.PolicyStore.EffectiveResyncInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-t.C:
		}
		if err := a.core.SyncPolicies(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("policy sync failed", "error", err)
		}
	}
}

// pollConfig reloads when the config file's contents change.
func (a *App) pollConfig(ctx context.Context) {
	t := time.NewTicker(a.cfg.Server.ConfigPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fp, err := a.loader.Fingerprint()
			if err != nil {
				a.logger.Warn("config poll failed", "error", err)
				continue
			}
			a.reloadMu.Lock()
			same := bytes.Equal(fp, a.fingerprint)
			a.reloadMu.Unlock()
			if !same {
				_ = a.Reload()
			}
		}
	}
}

// runJanitor periodically evicts idle key state from the memory store, which
// has no per-key TTL. Redis keys expire on their own.
func (a *App) runJanitor(ctx context.Context, s interface {
	Sweep(now time.Time, idle time.Duration) int
}) {
	interval := a.cfg.Store.MemorySweepInterval
	if interval == 0 {
		interval = time.Minute
	}
	idle := a.cfg.Store.MemorySweepIdle
	if idle <= 0 {
		idle = time.Hour
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n := s.Sweep(time.Now(), idle); n > 0 {
				a.logger.Info("evicted idle keys", "count", n, "idle", idle.String())
			}
		}
	}
}

// probeStore logs whether the backend is reachable at startup. It does not
// fail startup: Redis may come up after RateGate, and /readyz reports the
// live state.
func (a *App) probeStore(ctx context.Context) {
	p, ok := a.store.(server.Pinger)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := p.Ping(ctx); err != nil {
		a.logger.Warn("store not reachable at startup; readiness will fail until it is", "store", a.store.Name(), "error", err)
	}
}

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

// restartOnlyChanges lists the config sections that differ between cur and
// next and are only read at startup.
func restartOnlyChanges(cur, next *config.Config) []string {
	var out []string
	sections := []struct {
		name      string
		cur, next any
	}{
		{"server", cur.Server, next.Server},
		{"store", cur.Store, next.Store},
		{"redis", cur.Redis, next.Redis},
		{"cluster", cur.Cluster, next.Cluster},
		{"observability", cur.Observability, next.Observability},
		{"log", cur.Log, next.Log},
	}
	for _, s := range sections {
		if !reflect.DeepEqual(s.cur, s.next) {
			out = append(out, s.name)
		}
	}
	return out
}

func readHeaderTimeout(read time.Duration) time.Duration {
	if read > 0 {
		return read
	}
	return 5 * time.Second
}
