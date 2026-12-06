// Package server implements the gRPC + REST server for RateGate.
//
// The package is organized around a single [Server] type that owns the
// store, policy registry, observability, and both transport listeners.
// gRPC handlers live in grpc.go, REST handlers in http.go, and transport
// middleware (auth, logging, recovery) in middleware.go.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/Abolfazlrwm/rategate/internal/admin"
	"github.com/Abolfazlrwm/rategate/internal/algorithms"
	"github.com/Abolfazlrwm/rategate/internal/config"
	"github.com/Abolfazlrwm/rategate/internal/observability"
	"github.com/Abolfazlrwm/rategate/internal/store"
)

// Server is the core RateGate service. It is transport-agnostic; both the
// gRPC and REST handlers delegate to its Check method.
type Server struct {
	cfg       *config.Config
	store     store.Store
	policies  *admin.Registry
	metrics   *observability.Metrics
	logger    *slog.Logger
	ready     atomic.Bool
	startedAt time.Time
	shared    *sharedState // non-nil when policies live in a shared store
}

// New constructs a Server from the resolved config. The caller is
// responsible for constructing the store (so it can choose memory vs redis
// based on cfg.Store.Backend) and passing it in.
//
// The configured policies are copied into a thread-safe [admin.Registry] so
// they can be mutated at runtime via the admin REST API without restarting.
func New(cfg *config.Config, s store.Store, m *observability.Metrics, logger *slog.Logger) *Server {
	srv := &Server{
		cfg:       cfg,
		store:     s,
		metrics:   m,
		logger:    logger,
		startedAt: time.Now(),
	}
	srv.policies = admin.NewRegistry(cfg.PolicyMap(), admin.WithValidator(srv.validatePolicyForStore))
	// Seed the policy-count gauge so it reflects file-loaded policies before
	// any admin mutation refreshes it.
	if srv.metrics != nil {
		srv.metrics.SetPolicyCount(srv.policies.Size())
	}
	return srv
}

// validatePolicyForStore rejects runtime-created policies whose algorithm the
// active store cannot evaluate, so the admin API answers 400 up front instead
// of accepting a policy that would fail every check.
func (s *Server) validatePolicyForStore(p config.PolicyConfig) error {
	if sup, ok := s.store.(store.AlgorithmSupporter); ok && !sup.Supports(p.Algorithm) {
		return fmt.Errorf("policy %q: algorithm %q is not supported by the %s store", p.Name, p.Algorithm, s.store.Name())
	}
	return nil
}

// ReloadPolicies replaces the runtime policy set with the policies of cfg (a
// freshly loaded configuration). Runtime changes made through the admin API
// are discarded: the file is the source of truth. The registry is unchanged
// if any policy is invalid.
func (s *Server) ReloadPolicies(cfg *config.Config) error {
	added, changed, removed, err := s.policies.Replace(cfg.PolicyMap())
	if err != nil {
		s.RecordConfigReload("error")
		return err
	}
	result := "success"
	if added+changed+removed == 0 {
		result = "unchanged"
	}
	s.RecordConfigReload(result)
	s.refreshPolicyCount()
	s.logger.Info("policies reloaded", "added", added, "changed", changed, "removed", removed, "total", s.policies.Size())
	return nil
}

// RecordConfigReload counts a reload attempt in rategate_config_reloads_total.
// It is nil-safe with respect to metrics.
func (s *Server) RecordConfigReload(result string) {
	if s.metrics != nil {
		s.metrics.RecordConfigReload(result)
	}
}

// Policies returns the runtime policy registry, so the admin REST handlers
// can create/update/delete policies concurrently with Check traffic.
func (s *Server) Policies() *admin.Registry { return s.policies }

// recordAdminOp increments the admin operations counter for a given
// operation ("list"|"get"|"create"|"update"|"delete") and status
// ("success"|"error"). It is nil-safe so handlers can call it unconditionally.
func (s *Server) recordAdminOp(operation, status string) {
	if s.metrics != nil {
		s.metrics.RecordAdminOp(operation, status)
	}
}

// refreshPolicyCount updates the policy-count gauge to the current Registry
// size. Called after any size-changing admin mutation (create/delete).
func (s *Server) refreshPolicyCount() {
	if s.metrics != nil {
		s.metrics.SetPolicyCount(s.policies.Size())
	}
}

// MarkReady flips the readiness flag to true. Called after both listeners
// are bound.
func (s *Server) MarkReady() { s.ready.Store(true) }

// MarkNotReady flips the readiness flag to false. Called on shutdown.
func (s *Server) MarkNotReady() { s.ready.Store(false) }

// IsReady reports whether the server should receive traffic.
func (s *Server) IsReady() bool { return s.ready.Load() }

// CheckRequest is the transport-agnostic input to a Check.
//
// Either PolicyName or (Algorithm + Policy) must be supplied. When PolicyName
// is set, the named pre-configured policy overrides the inline fields.
type CheckRequest struct {
	Key        string
	PolicyName string
	Algorithm  string
	Policy     algorithms.Policy

	// Cost is the number of units the check consumes (0 means 1). It
	// applies to named and inline policies alike.
	Cost int64
}

// CheckResult mirrors [algorithms.Decision] plus the algorithm name that was
// applied, for transport-layer serialization.
type CheckResult struct {
	Allowed    bool
	Remaining  int64
	Limit      int64
	ResetAt    time.Time
	RetryAfter time.Duration
	Algorithm  string
}

// ErrInvalidArgument is wrapped by every Check error caused by the caller's
// input: a missing key, an unknown policy name, a malformed inline policy, or
// an algorithm the server (or its store backend) does not implement.
// Transports map it to HTTP 400 / codes.InvalidArgument.
//
// Such errors are never subject to store.fail_open. Failing open is a
// deliberate availability trade-off for *backend outages*; applying it to bad
// input would let any client bypass the limiter just by sending limit=0 or an
// unknown algorithm.
var ErrInvalidArgument = errors.New("invalid argument")

// ErrStoreFailure is wrapped by Check errors caused by the backing store
// (e.g. Redis unreachable). Transports map it to HTTP 500 / codes.Internal
// with a generic message; the underlying error is logged server-side only so
// backend addresses and internals are not disclosed to clients.
var ErrStoreFailure = errors.New("rate-limit store failure")

func invalidArgument(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidArgument, fmt.Sprintf(format, args...))
}

// resolve turns a CheckRequest into the (algorithm, policy) pair to evaluate,
// validating everything that depends only on the request and server config.
func (s *Server) resolve(req CheckRequest) (string, algorithms.Policy, error) {
	if req.Key == "" {
		return "", algorithms.Policy{}, invalidArgument("key is required")
	}
	if maxLen := s.cfg.Server.EffectiveMaxKeyLength(); len(req.Key) > maxLen {
		return "", algorithms.Policy{}, invalidArgument("key exceeds the maximum length of %d bytes", maxLen)
	}
	if req.PolicyName == "" && s.cfg.Server.RequireNamedPolicies {
		return "", algorithms.Policy{}, invalidArgument("inline policies are disabled on this server; reference a configured policy with limit_name")
	}

	algo := req.Algorithm
	policy := req.Policy
	if req.PolicyName != "" {
		p, ok := s.policies.Get(req.PolicyName)
		if !ok {
			return "", algorithms.Policy{}, invalidArgument("unknown policy %q", req.PolicyName)
		}
		algo = p.Algorithm
		policy = algorithms.Policy{
			Limit:           p.Limit,
			RefillPerSecond: p.RefillPerSecond,
			Window:          p.Window,
		}
	}
	if algo == "" {
		algo = s.cfg.Store.DefaultAlgorithm
	}
	policy.Cost = req.Cost
	if !algorithms.IsKnown(algo) {
		return "", algorithms.Policy{}, invalidArgument("unknown algorithm %q", algo)
	}
	if sup, ok := s.store.(store.AlgorithmSupporter); ok && !sup.Supports(algo) {
		return "", algorithms.Policy{}, invalidArgument("algorithm %q is not supported by the %s store", algo, s.store.Name())
	}
	if err := policy.Validate(algo); err != nil {
		return "", algorithms.Policy{}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}
	return algo, policy, nil
}

// ErrNotSupported is wrapped by errors for operations the configured store
// cannot perform. Transports map it to HTTP 501 / codes.Unimplemented.
var ErrNotSupported = errors.New("not supported")

// ResetKey discards the limiter state of key under algo (or under every
// algorithm the store implements when algo is empty) and reports whether any
// state existed. The next check for the key starts fresh. Errors wrap
// ErrInvalidArgument, ErrNotSupported or ErrStoreFailure.
func (s *Server) ResetKey(ctx context.Context, key, algo string) (bool, error) {
	if key == "" {
		return false, invalidArgument("key is required")
	}
	if maxLen := s.cfg.Server.EffectiveMaxKeyLength(); len(key) > maxLen {
		return false, invalidArgument("key exceeds the maximum length of %d bytes", maxLen)
	}
	resetter, ok := s.store.(store.KeyResetter)
	if !ok {
		return false, fmt.Errorf("%w: the %s store cannot reset keys", ErrNotSupported, s.store.Name())
	}
	sup, _ := s.store.(store.AlgorithmSupporter)
	supported := func(a string) bool { return sup == nil || sup.Supports(a) }

	var targets []string
	switch {
	case algo == "":
		for _, a := range []string{algorithms.AlgorithmTokenBucket, algorithms.AlgorithmSlidingWindow, algorithms.AlgorithmAdaptive} {
			if supported(a) {
				targets = append(targets, a)
			}
		}
	case !algorithms.IsKnown(algo):
		return false, invalidArgument("unknown algorithm %q", algo)
	case !supported(algo):
		return false, invalidArgument("algorithm %q is not supported by the %s store", algo, s.store.Name())
	default:
		targets = []string{algo}
	}

	existed := false
	for _, a := range targets {
		removed, err := resetter.ResetKey(ctx, a, key)
		if err != nil {
			if s.metrics != nil {
				s.metrics.RecordStoreError(s.store.Name(), "reset")
			}
			s.logger.Error("admin key reset failed", "store", s.store.Name(), "algorithm", a, "error", err)
			return existed, fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
		existed = existed || removed
	}
	// Admin actions are audit-logged, including the key they touched.
	s.logger.Info("admin key reset", "key", key, "algorithms", targets, "existed", existed)
	return existed, nil
}

// check resolves the policy for a request and delegates to the store.
//
// If req.PolicyName is non-empty, the named policy is looked up; otherwise
// the inline req.Algorithm + req.Policy are used (algorithm defaults to the
// configured default). now is the authoritative clock for the check; pass
// time.Now() in production and a fixed time in tests.
//
// Errors wrap either [ErrInvalidArgument] (caller's fault, never failed open)
// or [ErrStoreFailure] (backend fault, failed open when store.fail_open).
func (s *Server) check(ctx context.Context, req CheckRequest, now time.Time) (CheckResult, error) {
	start := time.Now()
	algo, policy, err := s.resolve(req)
	if err != nil {
		return CheckResult{Algorithm: algo, Limit: req.Policy.Limit}, err
	}

	d, err := s.store.Check(ctx, algo, req.Key, policy, now)
	storeLatency := time.Since(start).Seconds()

	if err != nil {
		// Defense in depth: a store may still reject the input (e.g. a
		// third-party Store with stricter rules). That is a client error
		// and must not be failed open either.
		var invalidPolicy algorithms.ErrInvalidPolicy
		var unknownAlgo store.ErrUnknownAlgorithm
		if errors.As(err, &invalidPolicy) || errors.As(err, &unknownAlgo) {
			return CheckResult{Algorithm: algo, Limit: policy.Limit}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
		}
	}

	// fail-open: if the store errored and the operator opted in via
	// store.fail_open, admit the request so a limiter outage does not take
	// down the protected service (availability over safety). The default
	// (fail_open=false) keeps fail-closed semantics.
	allowed := d.Allowed
	if err != nil {
		allowed = s.cfg.Store.FailOpen
		if s.metrics != nil {
			s.metrics.RecordStoreError(s.store.Name(), "check")
		}
		s.logger.Warn("store check failed",
			"store", s.store.Name(), "algorithm", algo, "key", req.Key,
			"fail_open", s.cfg.Store.FailOpen, "error", err)
	}

	decision := "denied"
	if allowed {
		decision = "allowed"
	}
	if s.metrics != nil {
		s.metrics.RecordDecision(s.store.Name(), algo, decision)
		s.metrics.ObserveStoreLatency(s.store.Name(), "check", storeLatency)
		s.metrics.ObserveRequestLatency(s.store.Name(), algo, time.Since(start).Seconds())
	}

	if err != nil {
		if s.cfg.Store.FailOpen {
			// Admitted despite the store error; the refill/reset window is
			// unknown, so ResetAt falls back to now.
			return CheckResult{Allowed: true, Algorithm: algo, Limit: policy.Limit, ResetAt: now}, nil
		}
		// Fail-closed (default): surface the error so the transport returns
		// 500 / codes.Internal — the limiter is broken, not silently denying.
		return CheckResult{Algorithm: algo, Limit: policy.Limit}, fmt.Errorf("%w: %w", ErrStoreFailure, err)
	}
	return CheckResult{
		Allowed:    d.Allowed,
		Remaining:  d.Remaining,
		Limit:      d.Limit,
		ResetAt:    d.ResetAt,
		RetryAfter: d.RetryAfter,
		Algorithm:  algo,
	}, nil
}

// Health returns the serving status. The server is SERVING when ready and
// the store is reachable.
func (s *Server) Health(ctx context.Context) HealthStatus {
	if !s.IsReady() {
		return HealthNotServing
	}
	// For the memory store this is trivially true; for redis we probe with a
	// lightweight no-op (PING) when the store implements Pinger.
	if p, ok := s.store.(Pinger); ok {
		pingCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		if err := p.Ping(pingCtx); err != nil {
			s.logger.Warn("store ping failed", "error", err)
			return HealthNotServing
		}
	}
	return HealthServing
}

// Pinger is implemented by stores that can liveness-probe their backend.
type Pinger interface {
	Ping(ctx context.Context) error
}

// HealthStatus is the coarse serving status.
type HealthStatus int

const (
	HealthUnknown    HealthStatus = 0
	HealthServing    HealthStatus = 1
	HealthNotServing HealthStatus = 2
)

// String returns the proto-compatible status name.
func (h HealthStatus) String() string {
	switch h {
	case HealthServing:
		return "SERVING"
	case HealthNotServing:
		return "NOT_SERVING"
	default:
		return "SERVING_STATUS_UNSPECIFIED"
	}
}

// StartedAt returns the process start time, for /healthz and /readyz output.
func (s *Server) StartedAt() time.Time { return s.startedAt }

// Close releases store resources.
func (s *Server) Close() error {
	s.MarkNotReady()
	return s.store.Close()
}
