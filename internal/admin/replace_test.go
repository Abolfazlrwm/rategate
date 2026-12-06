package admin

import (
	"testing"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/config"
)

func TestRegistry_Replace(t *testing.T) {
	tb := func(name string, limit int64) config.PolicyConfig {
		return config.PolicyConfig{Name: name, Algorithm: "tokenbucket", Limit: limit, RefillPerSecond: 1}
	}
	r := NewRegistry(map[string]config.PolicyConfig{"keep": tb("keep", 1), "change": tb("change", 1), "drop": tb("drop", 1)})

	added, changed, removed, err := r.Replace(map[string]config.PolicyConfig{
		"keep": tb("keep", 1), "change": tb("change", 2), "new": tb("new", 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if added != 1 || changed != 1 || removed != 1 {
		t.Fatalf("added=%d changed=%d removed=%d, want 1/1/1", added, changed, removed)
	}
	if _, ok := r.Get("drop"); ok {
		t.Fatal("dropped policy still present")
	}
	if p, _ := r.Get("change"); p.Limit != 2 {
		t.Fatalf("changed policy not updated: %+v", p)
	}

	// All-or-nothing: one invalid policy leaves the registry untouched.
	before := r.List()
	bad := map[string]config.PolicyConfig{
		"ok":  tb("ok", 1),
		"bad": {Name: "bad", Algorithm: "slidingwindow", Limit: 1}, // no window
	}
	if _, _, _, err := r.Replace(bad); err == nil {
		t.Fatal("invalid policy accepted")
	}
	if _, _, _, err := r.Replace(map[string]config.PolicyConfig{"a": tb("b", 1)}); err == nil {
		t.Fatal("mismatched key/name accepted")
	}
	if got := r.List(); len(got) != len(before) {
		t.Fatalf("registry changed after a rejected replace: %v", got)
	}

	// The registry's extra validator applies to Replace too.
	strict := NewRegistry(nil, WithValidator(func(p config.PolicyConfig) error {
		if p.Algorithm == "adaptive" {
			return errTest
		}
		return nil
	}))
	if _, _, _, err := strict.Replace(map[string]config.PolicyConfig{
		"a": {Name: "a", Algorithm: "adaptive", Limit: 1, Window: time.Second},
	}); err == nil {
		t.Fatal("validator not applied by Replace")
	}
}

var errTest = errTestType{}

type errTestType struct{}

func (errTestType) Error() string { return "rejected" }
