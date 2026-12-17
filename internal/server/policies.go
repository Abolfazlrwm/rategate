// Package server
//
// policies.go — policy mutations and synchronization with a shared store.
package server

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Abolfazlrwm/rategate/internal/admin"
	"github.com/Abolfazlrwm/rategate/internal/config"
)

// SharedPolicies is a policy store shared by every instance (see
// internal/policystore). When one is attached, admin mutations are written to
// it and the local registry becomes a cache refreshed by SyncPolicies.
type SharedPolicies interface {
	Seed(ctx context.Context, policies []config.PolicyConfig) (bool, error)
	Load(ctx context.Context) (map[string]config.PolicyConfig, map[string]error, error)
	Create(ctx context.Context, p config.PolicyConfig) error
	Update(ctx context.Context, p config.PolicyConfig) error
	Delete(ctx context.Context, name string) error
}

type sharedState struct {
	store       SharedPolicies
	mu          sync.Mutex // serializes initialization and cache replacement
	initialized bool       // Seed completed (or another replica already initialized the store)
}

// UseSharedPolicies attaches a shared policy store. Call it before serving.
func (s *Server) UseSharedPolicies(sp SharedPolicies) { s.shared = &sharedState{store: sp} }

// SharedPoliciesEnabled reports whether policies come from a shared store.
func (s *Server) SharedPoliciesEnabled() bool { return s.shared != nil }

// validatePolicy applies the same rules the registry applies on Create.
func (s *Server) validatePolicy(p config.PolicyConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}
	return s.validatePolicyForStore(p)
}

// CreatePolicy adds a policy. Errors: admin.ErrPolicyExists, validation
// errors, or ErrStoreFailure when the shared store is unreachable.
func (s *Server) CreatePolicy(ctx context.Context, p config.PolicyConfig) error {
	return s.mutate(ctx, p.Name, &p,
		func() error { return s.policies.Create(p) },
		func() error { return s.shared.store.Create(ctx, p) })
}

// UpdatePolicy overwrites a policy. Errors: admin.ErrPolicyNotFound,
// validation errors, or ErrStoreFailure.
func (s *Server) UpdatePolicy(ctx context.Context, p config.PolicyConfig) error {
	return s.mutate(ctx, p.Name, &p,
		func() error { return s.policies.Update(p) },
		func() error { return s.shared.store.Update(ctx, p) })
}

// DeletePolicy removes a policy. Errors: admin.ErrPolicyNotFound or
// ErrStoreFailure.
func (s *Server) DeletePolicy(ctx context.Context, name string) error {
	return s.mutate(ctx, name, nil,
		func() error { return s.policies.Delete(name) },
		func() error { return s.shared.store.Delete(ctx, name) })
}

// mutate runs the local or the shared variant of a change. In shared mode
// the policy (if any) is validated first, then written; any other error from
// the store is a backend failure. A successful shared write is followed by a
// resync so this instance serves the change immediately; other instances
// pick it up from the change notification.
func (s *Server) mutate(ctx context.Context, name string, p *config.PolicyConfig, local, shared func() error) error {
	if s.shared == nil {
		err := local()
		if err == nil {
			s.refreshPolicyCount()
		}
		return err
	}
	if p != nil {
		if err := s.validatePolicy(*p); err != nil {
			return err
		}
	}
	if err := s.initializePolicyStore(ctx); err != nil {
		return err
	}
	if err := shared(); err != nil {
		var exists admin.ErrPolicyExists
		var missing admin.ErrPolicyNotFound
		if errors.As(err, &exists) || errors.As(err, &missing) {
			return err
		}
		s.logger.Error("shared policy store write failed", "policy", name, "error", err)
		return fmt.Errorf("%w: %w", ErrStoreFailure, err)
	}
	if err := s.SyncPolicies(ctx); err != nil {
		// The write succeeded; the cache converges on the next notification
		// or resync.
		s.logger.Warn("policy written but local resync failed", "policy", name, "error", err)
	}
	return nil
}

// initializePolicyStore runs before the first read or mutation. If Redis is
// unavailable, leave initialization pending: a later sync must retry before
// it can replace the file policies with an empty snapshot.
func (s *Server) initializePolicyStore(ctx context.Context) error {
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	if s.shared.initialized {
		return nil
	}
	seeded, err := s.shared.store.Seed(ctx, s.cfg.Policies)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStoreFailure, err)
	}
	s.shared.initialized = true
	if seeded {
		s.logger.Info("seeded shared policy store", "policies", len(s.cfg.Policies))
	}
	return nil
}

// SyncPolicies replaces the local cache with the shared store's contents.
// Stored entries that are invalid for this instance (malformed, or using an
// algorithm the backend lacks) are skipped and logged, not fatal.
func (s *Server) SyncPolicies(ctx context.Context) error {
	if s.shared == nil {
		return nil
	}
	if err := s.initializePolicyStore(ctx); err != nil {
		s.recordPolicySync("error")
		return err
	}
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()

	stored, invalid, err := s.shared.store.Load(ctx)
	if err != nil {
		s.recordPolicySync("error")
		return fmt.Errorf("%w: %w", ErrStoreFailure, err)
	}
	valid := make(map[string]config.PolicyConfig, len(stored))
	for name, p := range stored {
		if err := s.validatePolicy(p); err != nil {
			invalid[name] = err
			continue
		}
		valid[name] = p
	}
	for name, err := range invalid {
		s.logger.Warn("skipping invalid policy from the shared store", "policy", name, "error", err)
	}
	if _, _, _, err := s.policies.Replace(valid); err != nil {
		s.recordPolicySync("error")
		return err
	}
	s.refreshPolicyCount()
	if len(invalid) > 0 {
		s.recordPolicySync("partial")
	} else {
		s.recordPolicySync("success")
	}
	return nil
}

func (s *Server) recordPolicySync(result string) {
	if s.metrics != nil {
		s.metrics.RecordPolicySync(result)
	}
}
