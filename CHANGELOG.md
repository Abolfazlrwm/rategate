# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed
- Deleting the last shared policy no longer lets a restarting replica restore
  deleted policies from its config file. Existing Redis namespaces need no
  migration. A deletion made before this fix that left no Redis key cannot
  be distinguished retroactively from a new namespace.
- If Redis was offline at startup, the next synchronization now retries the
  conditional seed before replacing the in-memory policy cache.
- `--config` now requires the specified file to exist, including when used
  with `--validate`. Starting without `--config` still supports env-only
  configuration.

### Planned (Phase 3)
- Per-tenant quotas with serial enforcement (multi-tenancy).
- gRPC streaming for live rate-limit decision observation.
- Congestion-response adaptive limiting (downstream latency feedback via
  an `Algorithm.Record` completion hook — see ADR-0004 scope note).
- HCL-based policy configuration.
- WASM filter for Envoy.
- Head-to-head benchmarks against Stripe, Cloudflare, Upstash.

## [0.5.0] - 2026-12-07

### Added
- **Shared policy store** (`policy_store.backend: redis`). Policies live in
  the limiter's Redis or Redis Cluster; admin API changes are written there
  atomically and announced over Pub/Sub, and every instance re-reads the set
  when notified and every `policy_store.resync_interval`. The config file
  seeds an empty store once; afterwards restarts and reloads do not overwrite
  API changes. Invalid stored entries are skipped, not fatal; an unreachable
  store at startup falls back to the file's policies. New metric
  `rategate_policy_syncs_total{result}`.
- **OpenAPI 3.1 description** of the REST API (`api/openapi.yaml`), checked
  against the server's registered routes by a test and linted in CI.

### Fixed
- **Admin API changes did not reach other replicas.** Policies were written
  to the memory of the instance that served the request, so with several
  replicas (the Helm chart's default is three) an API-created policy existed
  on one pod and checks routed elsewhere failed with "unknown policy". Use
  `policy_store.backend: redis` for API-managed policies; the default
  (`local`) is unchanged, and the Helm chart's NOTES now warn when it runs
  several replicas in local mode.

### Testing
- Two full instances sharing policies over miniredis (propagation through
  Pub/Sub with the periodic resync disabled), over real Redis and over a real
  Redis Cluster in CI, and on kind: a policy created through the Service is
  served by every pod individually.

## [0.4.0] - 2026-12-06

Operability release: the server behaves correctly under an orchestrator, is
tested against real Redis and on Kubernetes, and ships with deployment and
monitoring assets.

### Added
- **Live policy reload.** `SIGHUP`, or `server.config_poll_interval`, re-reads
  the config file and swaps the policy set atomically after validating all of
  it; an invalid file keeps the running policies. Works with Kubernetes
  ConfigMap volumes. Counted in `rategate_config_reloads_total{result}`.
- **Graceful drain.** `server.shutdown_delay` keeps serving after the server
  reports not-ready (REST `/readyz` and gRPC health), and
  `server.shutdown_timeout` bounds the drain.
- **`--validate`** checks a configuration (including flags and environment)
  and exits.
- **Helm chart** (`deployments/helm/rategate`): named policies required by
  default, non-root read-only pods, PDB, topology spread, optional HPA,
  ServiceMonitor, PrometheusRule and Grafana dashboard. Policy edits go live
  without restarting pods.
- **Monitoring assets:** Prometheus alert rules with `promtool` unit tests, a
  Grafana dashboard, and a docker-compose observability profile that wires
  both up.
- `rategate_store_errors_total{store,operation}`, plus Go runtime and process
  metrics (`go_*`, `process_*`).

### Fixed
- A listener failing at runtime made the process exit with status 0.
- The REST port was bound after readiness was reported, so a busy port failed
  late; both listeners are now bound before the server reports ready.
- Shutdown could hang indefinitely on long-lived gRPC streams.
- Container images are tagged `0.4.0` (no `v`) by the publish workflow, but the
  Kubernetes manifest and docs referenced `:v0.3.0`, which did not exist.
  Images are now published under both forms.
- Documentation: release asset names and the checksum command in
  DEPLOYMENT.md, metric names in the production checklist, and package docs
  that described a "HyperLogLog" sliding window.

### Testing
- Integration tests against Redis 7 and a 3-node Redis Cluster in CI,
  including exact admission under 320 concurrent checks per algorithm.
- The Helm chart is installed on a kind cluster in CI and exercised end to
  end, including a live policy change.
- `govulncheck` and a `go mod tidy` check run on every pull request.

### Changed
- Dependencies: go-redis 9.24.1, OpenTelemetry 1.48.0, miniredis 2.41.0.
- Server lifecycle moved from `main` into `internal/app`.

## [0.3.0] - 2026-12-06

An engineering audit release. Every fix below was reproduced with a failing
test before it was changed. **Upgrading from 0.2.x is strongly recommended**
— see *Security* and *Upgrade notes*.

### Security
- **Fail-open bypass of the limiter.** With `store.fail_open: true`, any
  client could skip rate limiting entirely by sending an inline policy with
  `limit: 0`, a zero/NaN refill rate, or an unknown algorithm: the resulting
  validation error was treated like a store outage and the request admitted.
  Requests are now resolved and validated before the store is consulted;
  input errors (`ErrInvalidArgument`) are always rejected and never failed
  open. Only genuine store failures (`ErrStoreFailure`) are.
- **Middleware admitted every request when used with the HTTP client**
  (regression in 0.2.2). `client.HTTPClient` reports a denial as an
  `*HTTPError` (HTTP 429) and `GinMiddleware` / `StdlibMiddleware` treated
  every error as an outage and failed open. Denials are now recognized via
  the new `client.DeniedDecision`.
- **Limit evasion by reconnecting.** The middleware's default key was
  `RemoteAddr` including the ephemeral source port, so every new TCP
  connection got a fresh bucket. The default is now `middleware.ClientIPKey`
  (port stripped).
- **Timing-unsafe API key comparison** on REST and gRPC replaced with
  `crypto/subtle.ConstantTimeCompare`.
- **gRPC handler panics crashed the process** (grpc-go does not recover).
  Unary and stream recovery interceptors now return `Internal` and log the
  stack.
- Store-failure responses no longer echo backend error text (hostnames,
  driver internals); details are logged server-side.
- New hardening options (all default to previous behavior or safe limits):
  `server.require_named_policies`, `server.max_key_length` (1024),
  `server.max_request_bytes` (64 KiB, REST and gRPC), `server.idle_timeout`,
  `server.trusted_proxies` (Gin trusted every proxy, so the logged client IP
  was spoofable), plus a REST `ReadHeaderTimeout` and `MaxHeaderBytes`.

### Added
- **Weighted checks.** Optional `cost` on `POST /v1/check`,
  `CheckRateLimitRequest` (proto field 7), `client.CheckRequest` and
  `middleware.Options` (`Cost` / `CostFunc`). One check consumes `cost` units
  atomically in every algorithm and store; denied requests consume nothing;
  `RetryAfter` reports when `cost` units become available. A cost above the
  policy limit is rejected (400) since it could never be admitted.
- **Admin key reset.** `POST /v1/admin/keys/reset` and
  `AdminService.ResetKey` clear one key's limiter state (optionally per
  algorithm) without touching other keys; audit-logged and counted in
  `rategate_admin_operations_total{operation="reset_key"}`. New
  `store.KeyResetter` interface (memory: per-algorithm `Forget`; Redis /
  Redis Cluster: single-key `DEL`).
- **gRPC client options:** `WithGRPCAPIKey`, `WithGRPCTransportCredentials`
  (TLS), `WithGRPCTimeout`, `WithGRPCDialOptions`. The client previously could
  not authenticate at all.
- **Working OpenTelemetry tracing:** REST and gRPC server spans that continue
  an incoming W3C `traceparent`, and a `rategate.Check` span with store,
  algorithm, policy and decision attributes (the key is never recorded).
  Parent-based sampling with `observability.trace_sample_ratio`.
- `store.AlgorithmSupporter` and `store.SupportedAlgorithms` describe which
  algorithms a backend implements.

### Fixed
- **Tracing could not be enabled:** setting `observability.otlp_endpoint`
  made the server exit at startup (semconv schema-URL conflict in the trace
  resource). `observability.tracing_enabled` and `metrics_enabled` were also
  ignored; both are now honored.
- **Redis token bucket `ResetAt`** was truncated to whole seconds before
  scaling (capacity 1 at 4/s reported "reset now" instead of 250 ms) and
  ignored the current fill level; it now matches the memory store.
- Lua replies were parsed with `Sscanf("%d")`, which read Lua's `1e+15` as 1
  and turned malformed values into 0; replies are parsed as floats and
  malformed values are errors.
- **Lowering a policy's limit** did not apply to a token bucket checked again
  in the same instant (memory and Redis): it could spend tokens above the new
  capacity.
- **Changing a sliding window's duration** left the ring geometry of existing
  keys at the old width, dropping events still inside the new window
  (over-admission). The ring is re-sliced conservatively.
- Invalid inline policies and unknown algorithms returned 500 / `Internal`;
  they are now 400 / `InvalidArgument`. NaN / Inf refill rates are rejected.
- `adaptive` policies (or `default_algorithm`) with a Redis backend passed
  validation and then failed every check; they are rejected at startup and by
  the admin API. Duplicate policy names are rejected. Configuration is
  re-validated after CLI flags are applied (`--store=redis-cluster` without
  `cluster.addrs` used to start anyway).
- `window_ms` conversion no longer overflows for huge values.
- `HTTPClient` tolerates a trailing slash in the base URL.
- The stdlib middleware's 429 response is JSON with a `Content-Type` and
  `retry_after_ms`, matching the Gin adapter.
- `.github/labeler.yml` used an option labeler v5 does not support, failing
  the label job on every PR.
- `make proto` used unpinned `@latest` plugins and a different source path;
  it now reproduces the committed generated code byte-for-byte.
- `make lint` installs golangci-lint v2.15.0, matching the v2 configuration
  and CI gate.

### Changed
- Docs: API reference (cost, error mapping, key reset, tracing),
  configuration reference (new keys, validation rules; corrected the
  `memory_sw_granularity` and adaptive-tuning descriptions), architecture
  (request validation, transport chain), security hardening notes.

### Upgrade notes
- A configuration combining a Redis backend with `adaptive` policies or
  `default_algorithm: adaptive` now **fails at startup** instead of failing
  those checks at runtime.
- Invalid check requests now return **400 / `InvalidArgument`** (previously
  500 / `Internal`), and are never admitted under `fail_open`.
- `observability.tracing_enabled: true` now requires `otlp_endpoint`, and
  tracing is off unless `tracing_enabled` is true (previously an endpoint
  alone attempted — and failed — to enable it).
- Keys longer than 1024 bytes and REST bodies over 64 KiB are rejected by
  default; raise `server.max_key_length` / `server.max_request_bytes` if you
  rely on larger values.
- Middleware users relying on the implicit `RemoteAddr` key now get the
  client IP without the port — the intended behavior.
- Performance: token-bucket micro-benchmarks are within ~10 ns/op of 0.2.2
  (cost support and the unconditional capacity clamp); zero allocations are
  preserved and the REST end-to-end path is unchanged within measurement
  noise.

## [0.2.2] - 2026-11-26

### Fixed
- **Rate-limit bypass via the janitor (security-relevant).** Both the
  sliding-window (exact mode) and the adaptive limiters keyed the `Sweep` idle
  check off a stamp that was not refreshed on every `Check`: `lastRotate` stayed
  at state creation (sliding-window), and `windowStart` only advanced on window
  rollover (adaptive; the doc claimed otherwise). An actively-used key could be
  evicted while still receiving traffic, and the next `Check` then rebuilt a
  fresh window (count 0) / reset the adaptive limit to the floor and counters to
  zero — letting traffic through that should have been denied. Fixed by stamping
  activity on every `Check` (`lastRotate` / a new `lastSeen`) and keying `Sweep`
  off it. The approximate sliding-window path already advanced `lastDecay` per
  `Check`, so it was already correct.
- **SDK lost rate-limit metadata on a 429.** The HTTP client treated every
  `>=400` status the same way: it read only the body's `error` string and
  returned an `*HTTPError`, discarding the structured decision (`remaining`,
  `limit`, `retry_after_ms`, `reset_at_unix_ms`) and never reading the
  `Retry-After` header (it was only read on the success path, where it never
  appears). Callers could tell a request was denied (`IsDenied`) but could not
  honour the backoff. The `*HTTPError` for a 429 now carries `Remaining`,
  `Limit`, `ResetAtUnixMs` and `RetryAfterMs` (the `Retry-After` header takes
  precedence over the body, matching the success path). The usage example now
  prints the real backoff instead of always 0.
- **Docs.** `docs/architecture.md` refreshed to reflect the shipped adaptive
  (AIMD) limiter, the Redis Cluster backend (`ClusterStore`), and the Go SDK
  (`pkg/client`) / middleware (`pkg/middleware`); the stale "Phase 2 wires Echo
  and Fiber" claim and the "adaptive is future" bullet were corrected.

## [0.2.1] - 2026-11-19

### Added
- Configurable store failure mode: `store.fail_open` (default `false`). When
  the backing store errors (e.g. Redis unreachable), the default (fail-closed)
  surfaces the error and denies the request; setting `fail_open=true` admits
  the request instead so a limiter outage does not take down the protected
  service (availability over safety — an explicit operator tradeoff).
- Separate admin API key: `server.admin_api_key`. Admin endpoints
  (`/v1/admin/*` REST, `rategate.v1.AdminService` gRPC) accept a credential
  distinct from check traffic; empty falls back to `server.api_key` (Phase 2
  behavior). A dedicated admin key is recommended in production.
- gRPC server reflection: RateGate gRPC servers are now discoverable by
  `grpcurl` (lists `RateGateService`, `AdminService`, health, reflection).
- gRPC keepalive enforcement + server parameters (`MinTime` 10s, `Time` 30s,
  `Timeout` 10s) to reap stale connections and reject overly frequent pings.
- `--version` flag on `rategate-server`.
- Policy-count gauge (`rategate_policies`) and admin operation counter
  (`rategate_admin_operations_total{operation,status}`) exported on `/metrics`.
- `SECURITY.md` and `CODE_OF_CONDUCT.md`.

### Changed
- REST auth is now per-route-group: `/v1/check` is gated by `server.api_key`,
  `/v1/admin/*` by `server.admin_api_key` (fallback `server.api_key`), and
  `/healthz`, `/readyz`, `/metrics` are public (kubelet probes and a scraped
  metrics endpoint no longer require a credential).
- `server.New` seeds the `rategate_policies` gauge with the file-loaded policy
  count at startup, so the gauge is correct before any admin mutation.

### Security
- The gRPC transport is no longer unauthenticated when `server.api_key` is set:
  a unary server interceptor enforces `server.api_key` on `CheckRateLimit` and
  `server.admin_api_key` on the `AdminService`, mirroring the REST auth gate.
  Health and reflection remain public. Previously a gRPC client could call
  `CheckRateLimit` / `AdminService` with no credential even when REST auth was
  enabled.

## [0.2.0] - 2026-11-16

### Added
- Redis Cluster backend (`store.backend: redis-cluster`) — reuses the
  single-node atomic Lua scripts via `redis.Cmdable`; every `EVAL` is
  single-key so it maps to one cluster slot and runs atomically on the
  owning node. See [ADR-0003](docs/adr/0003-redis-cluster-single-key-lua.md).
- Adaptive (AIMD) limiter (`algorithm: adaptive`) — demand-aware effective
  limit in `[floor, floor*MaxFactor]`: additively grows headroom on rising
  demand, multiplicatively retracts toward the floor on falling demand,
  holds steady under constant load (hysteresis). In-memory only. See
  [ADR-0004](docs/adr/0004-adaptive-aimd-limiter.md).
- Runtime admin API (REST + gRPC): CRUD on policies backed by a thread-safe
  `internal/admin.Registry`; created/updated policies are immediately visible
  to `CheckRateLimit` / `/v1/check` without a restart. REST:
  `/v1/admin/policies` (GET list, POST create, GET/PUT/DELETE `:name`). gRPC:
  `rategate.v1.AdminService` (ListPolicies / CreatePolicy / GetPolicy /
  UpdatePolicy / DeletePolicy). Both transports share one Registry.
- `cluster.*` and `store.memory_adaptive_*` config sections; an adaptive
  policy example and a cluster section in `config.example.yaml`.

### Changed
- Toolchain: Go 1.26; CI pins Go 1.26 + `golangci-lint` v2.15.0; the
  `.golangci.yml` was migrated to the v2 schema (formatters moved under
  `formatters:`, `examples/` path exclusion fixed).
- The server holds policies in a thread-safe `admin.Registry` (was a plain
  map), so admin mutations are safe concurrent with Check traffic.
- `TestEndToEnd_RPS` floor is now CPU-scaled (`500/cpu`) instead of a fixed
  10k, matching its own "no hard floor" intent and stopping failures on
  small/throttled runners.
- `internal/algorithms` and `internal/store` remain at 100% test coverage
  (enforced in CI); the whole tree was re-gofmt'd to Go 1.26 `gofmt`.

## [0.1.0] - 2025-11-12

### Added
- Initial public release.
- `tokenbucket` algorithm with configurable refill rate and burst size.
- `slidingwindow` algorithm with exact counter (and optional HyperLogLog
  approximation for large scales).
- `memory` store with sharded mutex for single-node operation.
- `redis` store backed by atomic Lua scripts (no race conditions).
- gRPC service `RateGateService` with `CheckRateLimit` and `HealthCheck`.
- REST API: `POST /v1/check`, `GET /healthz`, `GET /readyz`, `GET /metrics`.
- HTTP middleware: auth (API key), structured logging (`slog`), panic recovery.
- Prometheus metrics: `requests_total`, `allowed_total`, `denied_total`,
  `latency_histogram`, `store_latency`.
- OpenTelemetry tracing spans for every request.
- Viper-based configuration (env, file, flags).
- `rategate-bench` load-testing tool with concurrency control.
- Go client SDK (`pkg/client`) and HTTP middleware for Gin/Echo/stdlib.
- Multi-stage distroless Dockerfile and docker-compose.
- Kubernetes `Deployment` + `Service` manifests.
- CI: `ci.yml` (test + lint + race), `bench.yml` (per-PR benchmark diff),
  `release.yml` (goreleaser).
- Docs: architecture, benchmarks, API reference, ADR-0001 (token bucket
  default), ADR-0002 (Redis Lua scripts).
- Apache-2.0 license.

### Performance
- Baseline on a single laptop node (see `docs/benchmarks.md`):
  in-memory token-bucket at ~1.2M RPS with p99 < 1ms in micro-benchmarks;
  Redis-backed token-bucket at ~120k+ RPS with p99 < 5ms in end-to-end
  bench (single Redis on loopback).
