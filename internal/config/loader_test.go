package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoader_OverridesAreValidated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rategate.yaml")
	if err := os.WriteFile(path, []byte("store: {backend: memory}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLoader(path, func(c *Config) { c.Store.Backend = "redis-cluster" })
	if _, err := l.Load(); err == nil {
		t.Fatal("an override producing an invalid config must fail validation")
	}
	l = NewLoader(path, func(c *Config) { c.Server.RESTPort = 1234 })
	cfg, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.RESTPort != 1234 {
		t.Fatalf("override not applied: %d", cfg.Server.RESTPort)
	}
	if l.File() != path {
		t.Fatalf("File()=%q want %q", l.File(), path)
	}
}

func TestLoader_Fingerprint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rategate.yaml")
	if err := os.WriteFile(path, []byte("store: {backend: memory}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLoader(path, nil)
	if _, err := l.Load(); err != nil {
		t.Fatal(err)
	}
	a, err := l.Fingerprint()
	if err != nil || len(a) == 0 {
		t.Fatalf("fingerprint: %v %v", a, err)
	}
	if err := os.WriteFile(path, []byte("store: {backend: memory}\nlog: {level: debug}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := l.Fingerprint()
	if bytes.Equal(a, b) {
		t.Fatal("fingerprint unchanged after an edit")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if fp, err := l.Fingerprint(); err != nil || fp != nil {
		t.Fatalf("missing file: fp=%v err=%v, want nil/nil", fp, err)
	}

	// No config file at all: nothing to fingerprint.
	t.Chdir(t.TempDir())
	none := NewLoader("", nil)
	if _, err := none.Load(); err != nil {
		t.Fatal(err)
	}
	if fp, err := none.Fingerprint(); err != nil || fp != nil {
		t.Fatalf("no file: fp=%v err=%v", fp, err)
	}
}
