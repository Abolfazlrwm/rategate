package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/spf13/viper"
)

// Loader loads the configuration and can load it again later, which is how
// the server picks up policy changes without a restart.
//
// Viper is not safe for concurrent use, so every read goes through mu.
type Loader struct {
	mu       sync.Mutex
	v        *viper.Viper
	override func(*Config)
}

// NewLoader returns a Loader. path selects an explicit config file; when empty
// the default search paths apply (see New). override, if non-nil, is applied
// to every loaded config before validation — main uses it for CLI flags so a
// reload never silently drops a flag.
func NewLoader(path string, override func(*Config)) *Loader {
	v := New()
	if path != "" {
		v.SetConfigFile(path)
	}
	return &Loader{v: v, override: override}
}

// Load reads and validates the configuration.
func (l *Loader) Load() (*Config, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Defaults are valid when the initial search finds no file. An explicit
	// path, or a file selected by a previous load, must remain readable.
	return load(l.v, l.override, l.v.ConfigFileUsed() == "")
}

// File returns the config file in use, or "" when running on defaults and
// environment variables only. Valid after the first Load.
func (l *Loader) File() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.v.ConfigFileUsed()
}

// Fingerprint returns a digest of the config file's current contents, or nil
// when there is no file. Comparing fingerprints is how the poller detects
// edits; it works with Kubernetes ConfigMap volumes, which replace files via
// symlink swaps that are awkward for inotify-style watchers.
func (l *Loader) Fingerprint() ([]byte, error) {
	path := l.File()
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	return sum[:], nil
}
