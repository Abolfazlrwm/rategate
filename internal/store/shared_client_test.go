package store

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisStore_SharedClientAndPrefix(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	s := NewRedisStoreWithClient(client, "tenant-a")
	if c, ok := s.SharedClient(); !ok || c != client {
		t.Fatal("a *redis.Client must be exposed as a UniversalClient")
	}
	if s.KeyPrefix() != "tenant-a" {
		t.Fatalf("prefix=%q", s.KeyPrefix())
	}
	if p := NewRedisStore(RedisOptions{Addr: mr.Addr()}).KeyPrefix(); p != "rategate" {
		t.Fatalf("default prefix=%q", p)
	}
	// A plain Cmdable (here a pipeline) has no Pub/Sub.
	if _, ok := NewRedisStoreWithClient(client.Pipeline(), "").SharedClient(); ok {
		t.Fatal("a pipeline must not be reported as a shared client")
	}
}
