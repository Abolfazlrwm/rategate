// Package config loads RateGate configuration from environment variables,
// config files, and command-line flags using Viper.
//
// Precedence (highest first): explicit override (flag) -> env (RATEGATE_*)
// -> config file -> defaults.
//
// Environment variables are uppercased and prefixed with RATEGATE_, with
// underscores separating nested keys. For example:
//
//	RATEGATE_SERVER_GRPC_PORT=9090
//	RATEGATE_STORE_BACKEND=redis
//	RATEGATE_REDIS_ADDR=redis:6379
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/Abolfazlrwm/rategate/internal/store"
)

// Defaults centralize the default values applied before env/file loading.
const (
	DefaultGRPCHost = "0.0.0.0"
	DefaultGRPCPort = 9090
	DefaultRESTHost = "0.0.0.0"
	DefaultRESTPort = 8080

	DefaultStoreBackend   = "memory"
	DefaultAlgorithm      = "tokenbucket"
	DefaultLogLevel       = "info"
	DefaultMetricsEnabled = true
	DefaultTracingEnabled = false

	DefaultRedisAddr     = "localhost:6379"
	DefaultRedisDB       = 0
	DefaultRedisPoolSize = 0 // 0 => runtime.GOMAXPROCS * 10
	DefaultRedisPrefix   = "rategate"

	DefaultAPIKey = "" // empty disables API-key auth
)

// Config is the fully-resolved configuration for a rategate-server process.
type Config struct {
	Server        ServerConfig        `mapstructure:"server"`
	Store         StoreConfig         `mapstructure:"store"`
	Redis         RedisConfig         `mapstructure:"redis"`
	Cluster       RedisClusterConfig  `mapstructure:"cluster"`
	Policies      []PolicyConfig      `mapstructure:"policies"`
	PolicyStore   PolicyStoreConfig   `mapstructure:"policy_store"`
	Observability ObservabilityConfig `mapstructure:"observability"`
	Log           LogConfig           `mapstructure:"log"`
}

// PolicyStoreConfig selects where the runtime policy set lives.
//
// With "local" (the default) each instance holds its own copy: the config
// file is the source of truth (reloaded on SIGHUP or polling) and admin API
// changes affect only the instance that receives them. With "redis" the
// policies live in the store's Redis (or Redis Cluster), admin API changes
// reach every instance, and the file's policies only seed an empty store.
type PolicyStoreConfig struct {
	Backend string `mapstructure:"backend"`

	// ResyncInterval is how often an instance re-reads the shared store even
	// without a change notification, bounding staleness if a notification
	// is missed. Zero falls back to 30s.
	ResyncInterval time.Duration `mapstructure:"resync_interval"`
}

// Policy store backends.
const (
	PolicyStoreLocal = "local"
	PolicyStoreRedis = "redis"
)

// Shared reports whether policies live in a store shared by all instances.
func (p PolicyStoreConfig) Shared() bool { return p.Backend == PolicyStoreRedis }

// EffectiveResyncInterval returns ResyncInterval, or 30s when unset.
func (p PolicyStoreConfig) EffectiveResyncInterval() time.Duration {
	if p.ResyncInterval > 0 {
		return p.ResyncInterval
	}
	return 30 * time.Second
}

// ServerConfig holds the network listener settings.
type ServerConfig struct {
	GRPCHost string `mapstructure:"grpc_host"`
	GRPCPort int    `mapstructure:"grpc_port"`
	RESTHost string `mapstructure:"rest_host"`
	RESTPort int    `mapstructure:"rest_port"`

	// APIKey, if non-empty, requires clients to send `x-api-key` (REST) or
	// an `x-api-key` metadata key (gRPC) matching this value. Empty disables
	// auth — suitable only for trusted sidecar deployments.
	APIKey string `mapstructure:"api_key"`

	// AdminAPIKey, if non-empty, is the credential required by the admin
	// endpoints (/v1/admin/* REST, rategate.v1.AdminService gRPC). When empty,
	// admin endpoints fall back to APIKey so a deployment that only sets
	// server.api_key keeps working unchanged. Setting a distinct admin key
	// is strongly recommended in production: check clients and policy
	// operators then hold separate, least-privilege credentials.
	AdminAPIKey string `mapstructure:"admin_api_key"`

	// ReadTimeout / WriteTimeout bound the REST handlers.
	ReadTimeout  time.Duration `mapstructure:"read_timeout"`
	WriteTimeout time.Duration `mapstructure:"write_timeout"`

	// IdleTimeout bounds how long an idle keep-alive REST connection is
	// kept open. Zero falls back to 60s.
	IdleTimeout time.Duration `mapstructure:"idle_timeout"`

	// RequireNamedPolicies, when true, rejects check requests that do not
	// reference a configured policy via limit_name (400 / InvalidArgument).
	// By default clients may send inline parameters (algorithm, limit,
	// refill_per_second, window_ms) — which means a client chooses its own
	// limit. Enable this when check clients are not fully trusted so that
	// limits are owned by operators (config file or admin API).
	RequireNamedPolicies bool `mapstructure:"require_named_policies"`

	// MaxKeyLength caps the rate-limit key size in bytes (both transports).
	// Keys are stored per unique value in memory or Redis, so unbounded keys
	// are a memory-exhaustion vector. Zero falls back to 1024.
	MaxKeyLength int `mapstructure:"max_key_length"`

	// MaxRequestBytes caps REST request bodies and inbound gRPC messages.
	// Zero falls back to 64 KiB.
	MaxRequestBytes int64 `mapstructure:"max_request_bytes"`

	// ShutdownDelay is how long the server keeps serving after it starts
	// reporting not-ready on shutdown, so load balancers and Kubernetes can
	// stop routing to it before connections are closed. Default 0; 5s is a
	// good value behind a Kubernetes Service.
	ShutdownDelay time.Duration `mapstructure:"shutdown_delay"`

	// ShutdownTimeout bounds the graceful drain of in-flight requests after
	// the listeners stop accepting. Remaining connections are then closed.
	// Zero falls back to 10s.
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`

	// ConfigPollInterval, when positive, makes the server re-read its config
	// file at this interval and apply policy changes when the contents
	// change. SIGHUP triggers the same reload on demand. Zero disables
	// polling.
	ConfigPollInterval time.Duration `mapstructure:"config_poll_interval"`

	// TrustedProxies lists proxy IPs/CIDRs whose X-Forwarded-For /
	// X-Real-IP headers are believed when determining the client IP that is
	// logged. Empty (default) trusts no proxy, so the logged client_ip is
	// the TCP peer and cannot be spoofed with a header.
	TrustedProxies []string `mapstructure:"trusted_proxies"`
}

// Defaults applied when the corresponding ServerConfig field is zero.
const (
	DefaultIdleTimeout     = 60 * time.Second
	DefaultMaxKeyLength    = 1024
	DefaultMaxRequestBytes = 64 << 10
)

// EffectiveMaxKeyLength returns MaxKeyLength, or the default when unset.
func (s ServerConfig) EffectiveMaxKeyLength() int {
	if s.MaxKeyLength > 0 {
		return s.MaxKeyLength
	}
	return DefaultMaxKeyLength
}

// EffectiveMaxRequestBytes returns MaxRequestBytes, or the default when unset.
func (s ServerConfig) EffectiveMaxRequestBytes() int64 {
	if s.MaxRequestBytes > 0 {
		return s.MaxRequestBytes
	}
	return DefaultMaxRequestBytes
}

// EffectiveShutdownTimeout returns ShutdownTimeout, or 10s when unset.
func (s ServerConfig) EffectiveShutdownTimeout() time.Duration {
	if s.ShutdownTimeout > 0 {
		return s.ShutdownTimeout
	}
	return 10 * time.Second
}

// EffectiveIdleTimeout returns IdleTimeout, or the default when unset.
func (s ServerConfig) EffectiveIdleTimeout() time.Duration {
	if s.IdleTimeout > 0 {
		return s.IdleTimeout
	}
	return DefaultIdleTimeout
}

// StoreConfig selects the persistence backend.
type StoreConfig struct {
	// Backend is "memory", "redis", or "redis-cluster".
	Backend string `mapstructure:"backend"`

	// DefaultAlgorithm is applied when a Check request omits it.
	// One of "tokenbucket", "slidingwindow", "adaptive".
	DefaultAlgorithm string `mapstructure:"default_algorithm"`

	// Memory options (only used when Backend == "memory").
	MemoryShards   int  `mapstructure:"memory_shards"`
	MemorySWShards int  `mapstructure:"memory_sw_shards"`
	MemorySWGran   int  `mapstructure:"memory_sw_granularity"`
	MemorySWApprox bool `mapstructure:"memory_sw_approximate"`

	// Adaptive options (used when an "adaptive" policy is evaluated against
	// the memory backend).
	MemoryAdaptiveShards    int     `mapstructure:"memory_adaptive_shards"`
	MemoryAdaptiveMaxFactor float64 `mapstructure:"memory_adaptive_max_factor"`

	// MemorySweepInterval is how often the server janitor sweeps idle key
	// state out of the memory backend (memory backend only). Zero falls
	// back to 1 minute; negative disables the janitor entirely (not
	// recommended: unique-identifier floods then grow memory unboundedly).
	MemorySweepInterval time.Duration `mapstructure:"memory_sweep_interval"`

	// MemorySweepIdle is the inactivity threshold after which a key's state
	// is eligible for eviction. Zero falls back to 1 hour.
	MemorySweepIdle time.Duration `mapstructure:"memory_sweep_idle"`

	// FailOpen controls the Check behavior when the backing store returns an
	// error (e.g. Redis unreachable). The default (false) is fail-closed: the
	// check surfaces the error and the request is not admitted (the limiter is
	// treated as broken, not as silently denying). Setting fail_open=true makes
	// the server admit the request instead, so a limiter outage does not take
	// down the protected service — a tradeoff of safety for availability that
	// each deployment must make deliberately.
	FailOpen bool `mapstructure:"fail_open"`
}

// RedisConfig holds the Redis connection parameters.
type RedisConfig struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	DB       int    `mapstructure:"db"`
	PoolSize int    `mapstructure:"pool_size"`
	Prefix   string `mapstructure:"prefix"`
}

// RedisClusterConfig holds Redis Cluster connection parameters. It is used
// only when store.backend == "redis-cluster". At least one seed Addr is
// required; the go-redis ClusterClient discovers the remaining nodes via
// CLUSTER SLOTS. See ADR-0003 for the single-key-Lua rationale that lets the
// cluster backend reuse the RedisStore scripts unchanged.
type RedisClusterConfig struct {
	// Addrs is the seed list of cluster nodes (host:port). Required for the
	// redis-cluster backend.
	Addrs []string `mapstructure:"addrs"`

	// Password for AUTH, applied to every node in the cluster.
	Password string `mapstructure:"password"`

	// PoolSize is the per-node connection pool size. Zero falls back to
	// 10 * runtime.GOMAXPROCS.
	PoolSize int `mapstructure:"pool_size"`

	// RouteRandomly spreads commands across masters and replicas. See
	// store.ClusterOptions.RouteRandomly for the rate-limiting tradeoff.
	RouteRandomly bool `mapstructure:"route_randomly"`

	// MaxRedirects bounds MOVED/ASK retries. Defaults to 3.
	MaxRedirects int `mapstructure:"max_redirects"`

	// Prefix namespaces all keys. Defaults to "rategate".
	Prefix string `mapstructure:"prefix"`
}

// PolicyConfig is a named, pre-loaded limit policy that clients can reference
// by name in a Check request instead of supplying the limit inline.
type PolicyConfig struct {
	Name            string        `mapstructure:"name"`
	Algorithm       string        `mapstructure:"algorithm"`
	Limit           int64         `mapstructure:"limit"`
	RefillPerSecond float64       `mapstructure:"refill_per_second"`
	Window          time.Duration `mapstructure:"window"`
}

// Validate checks a single policy for internal consistency: a non-empty name,
// a positive limit, and the algorithm-specific field (refill for tokenbucket,
// window for slidingwindow / adaptive). It is used by [Config.Validate] at
// startup and by the admin Registry on Create/Update so that runtime-created
// policies are held to the same rules as file-loaded ones.
func (p PolicyConfig) Validate() error {
	if p.Name == "" {
		return fmt.Errorf("policy: name is required")
	}
	if p.Limit <= 0 {
		return fmt.Errorf("policy %q: limit must be > 0", p.Name)
	}
	switch p.Algorithm {
	case "tokenbucket":
		if p.RefillPerSecond <= 0 || math.IsNaN(p.RefillPerSecond) || math.IsInf(p.RefillPerSecond, 0) {
			return fmt.Errorf("policy %q: refill_per_second must be a finite number > 0 for tokenbucket", p.Name)
		}
	case "slidingwindow":
		if p.Window <= 0 {
			return fmt.Errorf("policy %q: window must be > 0 for slidingwindow", p.Name)
		}
	case "adaptive":
		if p.Window <= 0 {
			return fmt.Errorf("policy %q: window must be > 0 for adaptive", p.Name)
		}
	default:
		return fmt.Errorf("policy %q: unknown algorithm %q", p.Name, p.Algorithm)
	}
	return nil
}

// ObservabilityConfig toggles metrics/tracing.
type ObservabilityConfig struct {
	// MetricsEnabled exposes Prometheus metrics at GET /metrics. When false
	// the route is not registered and no metrics are recorded.
	MetricsEnabled bool `mapstructure:"metrics_enabled"`

	// TracingEnabled turns on OpenTelemetry tracing: spans for every check
	// and admin call, exported over OTLP/gRPC to OTLPEndpoint, with W3C
	// traceparent propagation on both transports. Requires OTLPEndpoint.
	TracingEnabled bool   `mapstructure:"tracing_enabled"`
	OTLPEndpoint   string `mapstructure:"otlp_endpoint"`
	ServiceName    string `mapstructure:"service_name"`

	// TraceSampleRatio is the fraction of root traces sampled, in [0, 1].
	// Requests carrying a sampled traceparent are always recorded.
	TraceSampleRatio float64 `mapstructure:"trace_sample_ratio"`
}

// LogConfig controls structured logging.
type LogConfig struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"` // "json" or "text"
}

// New returns a Viper instance pre-configured with defaults, env binding,
// and config-file search paths. Callers should Unmarshal into *Config.
func New() *viper.Viper {
	v := viper.New()

	// Defaults
	v.SetDefault("server.grpc_host", DefaultGRPCHost)
	v.SetDefault("server.grpc_port", DefaultGRPCPort)
	v.SetDefault("server.rest_host", DefaultRESTHost)
	v.SetDefault("server.rest_port", DefaultRESTPort)
	v.SetDefault("server.api_key", DefaultAPIKey)
	v.SetDefault("server.admin_api_key", "") // empty => admin falls back to server.api_key
	v.SetDefault("server.read_timeout", 5*time.Second)
	v.SetDefault("server.write_timeout", 5*time.Second)
	v.SetDefault("server.idle_timeout", DefaultIdleTimeout)
	v.SetDefault("server.require_named_policies", false)
	v.SetDefault("server.max_key_length", DefaultMaxKeyLength)
	v.SetDefault("server.max_request_bytes", DefaultMaxRequestBytes)
	v.SetDefault("server.trusted_proxies", []string{})
	v.SetDefault("server.shutdown_delay", time.Duration(0))
	v.SetDefault("server.shutdown_timeout", 10*time.Second)
	v.SetDefault("server.config_poll_interval", time.Duration(0))

	v.SetDefault("store.backend", DefaultStoreBackend)
	v.SetDefault("store.default_algorithm", DefaultAlgorithm)
	v.SetDefault("store.fail_open", false) // fail-closed by default
	v.SetDefault("store.memory_shards", 256)
	v.SetDefault("store.memory_sw_shards", 256)
	v.SetDefault("store.memory_sw_granularity", 60)
	v.SetDefault("store.memory_sw_approximate", false)
	v.SetDefault("store.memory_adaptive_shards", 256)
	v.SetDefault("store.memory_adaptive_max_factor", 4.0)
	v.SetDefault("store.memory_sweep_interval", time.Minute)
	v.SetDefault("store.memory_sweep_idle", time.Hour)

	v.SetDefault("redis.addr", DefaultRedisAddr)
	v.SetDefault("redis.password", "")
	v.SetDefault("redis.db", DefaultRedisDB)
	v.SetDefault("redis.pool_size", DefaultRedisPoolSize)
	v.SetDefault("redis.prefix", DefaultRedisPrefix)

	// Redis Cluster defaults (used only when store.backend == "redis-cluster").
	// addrs defaults to empty so Validate can surface a clear error if the
	// cluster backend is selected without any seed nodes configured.
	v.SetDefault("cluster.addrs", []string{})
	v.SetDefault("cluster.password", "")
	v.SetDefault("cluster.pool_size", DefaultRedisPoolSize)
	v.SetDefault("cluster.route_randomly", false)
	v.SetDefault("cluster.max_redirects", 3)
	v.SetDefault("cluster.prefix", DefaultRedisPrefix)

	v.SetDefault("policy_store.backend", PolicyStoreLocal)
	v.SetDefault("policy_store.resync_interval", 30*time.Second)

	v.SetDefault("observability.metrics_enabled", DefaultMetricsEnabled)
	v.SetDefault("observability.tracing_enabled", DefaultTracingEnabled)
	v.SetDefault("observability.otlp_endpoint", "")
	v.SetDefault("observability.service_name", "rategate")
	v.SetDefault("observability.trace_sample_ratio", 0.1)

	v.SetDefault("log.level", DefaultLogLevel)
	v.SetDefault("log.format", "json")

	// Environment: RATEGATE_SERVER_GRPC_PORT etc.
	v.SetEnvPrefix("RATEGATE")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Config file search
	v.SetConfigName("rategate")
	v.SetConfigType("yaml")
	v.AddConfigPath(".")
	v.AddConfigPath("./config")
	v.AddConfigPath("/etc/rategate")

	return v
}

// Load reads configuration using v and returns a fully-resolved *Config.
// It is an error only if a config file is present but unreadable; a missing
// config file is fine (defaults + env apply).
func Load(v *viper.Viper) (*Config, error) {
	return load(v, nil, true)
}

// load reads v, applies override (if any) and validates the result. Overrides
// are applied before validation so that flag values are checked too.
func load(v *viper.Viper, override func(*Config), allowMissing bool) (*Config, error) {
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !allowMissing || (!errors.As(err, &notFound) && !errors.Is(err, fs.ErrNotExist)) {
			return nil, fmt.Errorf("read config: %w", err)
		}
		// missing file is fine
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	if override != nil {
		override(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate checks the resolved config for internal consistency.
func (c *Config) Validate() error {
	if err := c.validateStore(); err != nil {
		return err
	}
	if err := c.validateServer(); err != nil {
		return err
	}
	if err := c.validateObservability(); err != nil {
		return err
	}
	if err := c.validatePolicyStore(); err != nil {
		return err
	}
	return c.validatePolicies()
}

func (c *Config) validatePolicyStore() error {
	switch c.PolicyStore.Backend {
	case "", PolicyStoreLocal:
	case PolicyStoreRedis:
		if c.Store.Backend != "redis" && c.Store.Backend != "redis-cluster" {
			return fmt.Errorf("policy_store.backend=redis requires store.backend redis or redis-cluster, got %q", c.Store.Backend)
		}
	default:
		return fmt.Errorf("invalid policy_store.backend %q: want local|redis", c.PolicyStore.Backend)
	}
	if c.PolicyStore.ResyncInterval < 0 {
		return fmt.Errorf("policy_store.resync_interval must not be negative")
	}
	return nil
}

func (c *Config) validateObservability() error {
	o := c.Observability
	if o.TracingEnabled && o.OTLPEndpoint == "" {
		return fmt.Errorf("observability.tracing_enabled=true requires observability.otlp_endpoint")
	}
	if o.TraceSampleRatio < 0 || o.TraceSampleRatio > 1 || math.IsNaN(o.TraceSampleRatio) {
		return fmt.Errorf("observability.trace_sample_ratio must be within [0, 1], got %v", o.TraceSampleRatio)
	}
	return nil
}

func (c *Config) validateStore() error {
	switch c.Store.Backend {
	case "memory", "redis", "redis-cluster":
	default:
		return fmt.Errorf("invalid store.backend %q: want memory|redis|redis-cluster", c.Store.Backend)
	}
	if c.Store.Backend == "redis-cluster" && len(c.Cluster.Addrs) == 0 {
		return fmt.Errorf("cluster.addrs is required when store.backend=redis-cluster")
	}
	switch c.Store.DefaultAlgorithm {
	case "tokenbucket", "slidingwindow", "adaptive":
	default:
		return fmt.Errorf("invalid store.default_algorithm %q: want tokenbucket|slidingwindow|adaptive", c.Store.DefaultAlgorithm)
	}
	if !BackendSupports(c.Store.Backend, c.Store.DefaultAlgorithm) {
		return fmt.Errorf("store.default_algorithm %q is not supported by store.backend %q (supported: %s)",
			c.Store.DefaultAlgorithm, c.Store.Backend, strings.Join(store.SupportedAlgorithms(c.Store.Backend), ", "))
	}
	return nil
}

func (c *Config) validateServer() error {
	if c.Server.GRPCPort < 0 || c.Server.GRPCPort > 65535 {
		return fmt.Errorf("invalid server.grpc_port %d", c.Server.GRPCPort)
	}
	if c.Server.RESTPort < 0 || c.Server.RESTPort > 65535 {
		return fmt.Errorf("invalid server.rest_port %d", c.Server.RESTPort)
	}
	for name, d := range map[string]time.Duration{
		"read_timeout": c.Server.ReadTimeout, "write_timeout": c.Server.WriteTimeout,
		"idle_timeout": c.Server.IdleTimeout, "shutdown_delay": c.Server.ShutdownDelay,
		"shutdown_timeout": c.Server.ShutdownTimeout, "config_poll_interval": c.Server.ConfigPollInterval,
	} {
		if d < 0 {
			return fmt.Errorf("server.%s must not be negative", name)
		}
	}
	if c.Server.MaxKeyLength < 0 || c.Server.MaxRequestBytes < 0 {
		return fmt.Errorf("server.max_key_length and server.max_request_bytes must not be negative")
	}
	for _, p := range c.Server.TrustedProxies {
		if net.ParseIP(p) == nil {
			if _, _, err := net.ParseCIDR(p); err != nil {
				return fmt.Errorf("server.trusted_proxies: %q is not an IP address or CIDR", p)
			}
		}
	}
	return nil
}

func (c *Config) validatePolicies() error {
	seen := make(map[string]bool, len(c.Policies))
	for i, p := range c.Policies {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("policies[%d]: %w", i, err)
		}
		if err := p.ValidateForBackend(c.Store.Backend); err != nil {
			return fmt.Errorf("policies[%d]: %w", i, err)
		}
		// PolicyMap is keyed by name, so a duplicate would silently drop
		// all but the last definition.
		if seen[p.Name] {
			return fmt.Errorf("policies[%d]: duplicate policy name %q", i, p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

// BackendSupports reports whether the store backend can evaluate algo. The
// adaptive (AIMD) limiter is implemented by the memory store only; the Redis
// backends implement token bucket and sliding window (ADR-0004).
func BackendSupports(backend, algo string) bool {
	return slices.Contains(store.SupportedAlgorithms(backend), algo)
}

// ValidateForBackend rejects a policy whose algorithm the backend cannot run.
// Without it, such a policy loads (or is created via the admin API) fine and
// then fails every check that references it.
func (p PolicyConfig) ValidateForBackend(backend string) error {
	if !BackendSupports(backend, p.Algorithm) {
		return fmt.Errorf("policy %q: algorithm %q is not supported by store backend %q", p.Name, p.Algorithm, backend)
	}
	return nil
}

// PolicyMap indexes the configured policies by name for O(1) lookup in the
// hot path.
func (c *Config) PolicyMap() map[string]PolicyConfig {
	m := make(map[string]PolicyConfig, len(c.Policies))
	for _, p := range c.Policies {
		m[p.Name] = p
	}
	return m
}
