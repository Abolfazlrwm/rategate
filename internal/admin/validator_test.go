package admin

import (
	"errors"
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/config"
)

func TestRegistry_WithValidator(t *testing.T) {
	errNoAdaptive := errors.New("adaptive not supported")
	r := NewRegistry(nil, WithValidator(func(p config.PolicyConfig) error {
		if p.Algorithm == "adaptive" {
			return errNoAdaptive
		}
		return nil
	}))
	adaptive := config.PolicyConfig{Name: "a", Algorithm: "adaptive", Limit: 1, Window: time.Second}
	if err := r.Create(adaptive); !errors.Is(err, errNoAdaptive) {
		t.Fatalf("Create: want validator error, got %v", err)
	}
	tb := config.PolicyConfig{Name: "a", Algorithm: "tokenbucket", Limit: 1, RefillPerSecond: 1}
	if err := r.Create(tb); err != nil {
		t.Fatalf("Create valid: %v", err)
	}
	if err := r.Update(adaptive); !errors.Is(err, errNoAdaptive) {
		t.Fatalf("Update: want validator error, got %v", err)
	}
	if p, _ := r.Get("a"); p.Algorithm != "tokenbucket" {
		t.Fatalf("rejected update must not apply; got %+v", p)
	}
	// Built-in validation still runs before the custom validator.
	if err := r.Create(config.PolicyConfig{Name: "b", Algorithm: "tokenbucket"}); err == nil {
		t.Fatal("built-in validation skipped")
	}
}
