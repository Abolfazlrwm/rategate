package config

import (
	"strings"
	"testing"
	"time"
)

func validBase(backend string) *Config {
	c := &Config{}
	c.Store.Backend = backend
	c.Store.DefaultAlgorithm = "tokenbucket"
	if backend == "redis-cluster" {
		c.Cluster.Addrs = []string{"localhost:7000"}
	}
	return c
}

func TestValidate_AdaptiveRejectedOnRedisBackends(t *testing.T) {
	adaptive := PolicyConfig{Name: "a", Algorithm: "adaptive", Limit: 10, Window: time.Second}
	for _, backend := range []string{"redis", "redis-cluster"} {
		c := validBase(backend)
		c.Policies = []PolicyConfig{adaptive}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("%s: adaptive policy must be rejected, got %v", backend, err)
		}
		c = validBase(backend)
		c.Store.DefaultAlgorithm = "adaptive"
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "default_algorithm") {
			t.Fatalf("%s: adaptive default must be rejected, got %v", backend, err)
		}
	}
	c := validBase("memory")
	c.Policies = []PolicyConfig{adaptive}
	c.Store.DefaultAlgorithm = "adaptive"
	if err := c.Validate(); err != nil {
		t.Fatalf("memory supports adaptive: %v", err)
	}
}

func TestValidate_DuplicatePolicyNames(t *testing.T) {
	c := validBase("memory")
	p := PolicyConfig{Name: "dup", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1}
	c.Policies = []PolicyConfig{p, p}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate-name error, got %v", err)
	}
}

func TestValidate_NegativeTimeouts(t *testing.T) {
	c := validBase("memory")
	c.Server.ReadTimeout = -time.Second
	if err := c.Validate(); err == nil {
		t.Fatal("negative read_timeout must be rejected")
	}
}

func TestValidate_ServerLimitsAndProxies(t *testing.T) {
	c := validBase("memory")
	c.Server.MaxKeyLength = -1
	if err := c.Validate(); err == nil {
		t.Fatal("negative max_key_length must be rejected")
	}
	c = validBase("memory")
	c.Server.TrustedProxies = []string{"10.0.0.0/8", "192.168.1.1", "::1"}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid proxies rejected: %v", err)
	}
	c.Server.TrustedProxies = []string{"proxy.internal"}
	if err := c.Validate(); err == nil {
		t.Fatal("hostname in trusted_proxies must be rejected")
	}
}

func TestServerConfig_Effective(t *testing.T) {
	var s ServerConfig
	if s.EffectiveMaxKeyLength() != DefaultMaxKeyLength || s.EffectiveMaxRequestBytes() != DefaultMaxRequestBytes || s.EffectiveIdleTimeout() != DefaultIdleTimeout {
		t.Fatal("zero values must fall back to defaults")
	}
	s = ServerConfig{MaxKeyLength: 10, MaxRequestBytes: 20, IdleTimeout: time.Second}
	if s.EffectiveMaxKeyLength() != 10 || s.EffectiveMaxRequestBytes() != 20 || s.EffectiveIdleTimeout() != time.Second {
		t.Fatal("explicit values must be honored")
	}
}

func TestValidate_Observability(t *testing.T) {
	c := validBase("memory")
	c.Observability.TracingEnabled = true
	if err := c.Validate(); err == nil {
		t.Fatal("tracing without an endpoint must be rejected")
	}
	c.Observability.OTLPEndpoint = "collector:4317"
	c.Observability.TraceSampleRatio = 0.5
	if err := c.Validate(); err != nil {
		t.Fatalf("valid tracing config rejected: %v", err)
	}
	c.Observability.TraceSampleRatio = 1.5
	if err := c.Validate(); err == nil {
		t.Fatal("sample ratio > 1 must be rejected")
	}
}

func TestValidate_PolicyStore(t *testing.T) {
	c := validBase("memory")
	c.PolicyStore.Backend = PolicyStoreRedis
	if err := c.Validate(); err == nil {
		t.Fatal("a shared policy store needs a Redis backend")
	}
	for _, backend := range []string{"redis", "redis-cluster"} {
		c = validBase(backend)
		c.PolicyStore.Backend = PolicyStoreRedis
		if err := c.Validate(); err != nil {
			t.Fatalf("%s: %v", backend, err)
		}
		if !c.PolicyStore.Shared() {
			t.Fatal("Shared() must report true for redis")
		}
	}
	c = validBase("memory")
	c.PolicyStore.Backend = "etcd"
	if err := c.Validate(); err == nil {
		t.Fatal("unknown policy store backend accepted")
	}
	c = validBase("memory")
	c.PolicyStore.ResyncInterval = -time.Second
	if err := c.Validate(); err == nil {
		t.Fatal("negative resync interval accepted")
	}
	if (PolicyStoreConfig{}).EffectiveResyncInterval() != 30*time.Second ||
		(PolicyStoreConfig{ResyncInterval: time.Second}).EffectiveResyncInterval() != time.Second {
		t.Fatal("EffectiveResyncInterval")
	}
}

func TestBackendSupports(t *testing.T) {
	if !BackendSupports("memory", "adaptive") || BackendSupports("redis", "adaptive") || BackendSupports("nope", "tokenbucket") {
		t.Fatal("BackendSupports matrix is wrong")
	}
}
