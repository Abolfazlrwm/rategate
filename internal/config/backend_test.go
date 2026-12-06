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

func TestBackendSupports(t *testing.T) {
	if !BackendSupports("memory", "adaptive") || BackendSupports("redis", "adaptive") || BackendSupports("nope", "tokenbucket") {
		t.Fatal("BackendSupports matrix is wrong")
	}
}
