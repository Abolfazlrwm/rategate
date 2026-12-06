<p align="center">
  <img src="docs/assets/banner.svg" alt="RateGate — distributed rate limiting for Go" width="820" />
</p>

<p align="center">
  <strong>Rate limiting you can watch work.</strong><br/>
  A production-grade, distributed rate-limiter for Go — token bucket, sliding window, and adaptive (AIMD) — over gRPC and REST, in-memory or Redis/Cluster.
</p>

<p align="center">
  <a href="https://github.com/Abolfazlrwm/rategate/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/Abolfazlrwm/rategate/ci.yml?branch=main&logo=github&label=CI"></a>
  <a href="https://github.com/Abolfazlrwm/rategate/actions/workflows/codeql.yml"><img alt="CodeQL" src="https://img.shields.io/github/actions/workflow/status/Abolfazlrwm/rategate/codeql.yml?branch=main&logo=github&label=CodeQL"></a>
  <a href="https://codecov.io/gh/Abolfazlrwm/rategate"><img alt="Coverage" src="https://codecov.io/gh/Abolfazlrwm/rategate/branch/main/graph/badge.svg"></a>
  <a href="https://github.com/Abolfazlrwm/rategate/releases"><img alt="Release" src="https://img.shields.io/github/v/release/Abolfazlrwm/rategate?logo=github&color=22d3ee"></a>
  <a href="https://pkg.go.dev/github.com/Abolfazlrwm/rategate"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/Abolfazlrwm/rategate.svg"></a>
  <img alt="License" src="https://img.shields.io/github/license/Abolfazlrwm/rategate?color=blue">
  <img alt="Go Version" src="https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white">
  <a href="https://github.com/Abolfazlrwm/rategate/discussions"><img alt="Discussions" src="https://img.shields.io/github/discussions/Abolfazlrwm/rategate?logo=github"></a>
  <a href="https://github.com/Abolfazlrwm/rategate/stargazers"><img alt="stars" src="https://img.shields.io/github/stars/Abolfazlrwm/rategate?style=social"></a>
  <a href="https://abolfazlrwm.github.io/rategate/"><img alt="Live Demo" src="https://img.shields.io/badge/%E2%96%B6-live_demo-22d3ee?logo=githubpages&logoColor=white"></a>
  <a href="https://rategate-zeta.vercel.app/"><img alt="Vercel Mirror" src="https://img.shields.io/badge/%E2%96%B6-vercel_mirror-000?logo=vercel&logoColor=white"></a>
  <br/>
  <img alt="Downloads" src="https://img.shields.io/github/downloads/Abolfazlrwm/rategate/total?logo=github&label=downloads&color=22d3ee">
  <img alt="Code size" src="https://img.shields.io/github/languages/code-size/Abolfazlrwm/rategate?logo=github&color=blue">
  <img alt="Last commit" src="https://img.shields.io/github/last-commit/Abolfazlrwm/rategate?logo=github&label=last%20commit">
  <img alt="Contributors" src="https://img.shields.io/github/contributors/Abolfazlrwm/rategate?logo=github&color=22d3ee">
  <a href="https://github.com/Abolfazlrwm/rategate/issues"><img alt="Issues" src="https://img.shields.io/github/issues/Abolfazlrwm/rategate?logo=github"></a>
  <img alt="PRs welcome" src="https://img.shields.io/badge/PRs-welcome-22d3ee?logo=github">
</p>

<p align="center">
  Read this in: <a href="README.md">English</a> · <a href="README.fa.md">فارسی</a>
</p>

---

> ▶ **Try it live:** the [in-browser playground](https://abolfazlrwm.github.io/rategate/)
> (also mirrored on [Vercel](https://rategate-zeta.vercel.app/))
> runs a *faithful port* of the server's token-bucket, sliding-window, and
> adaptive algorithms in your browser — tune a policy, fire bursts, and watch
> each request admitted or denied in real time. No backend, no signup.

<p align="center">
  <a href="https://abolfazlrwm.github.io/rategate/">
    <img src="docs/assets/screenshot.png" alt="The RateGate live playground — gate particle field, liquid bucket, window strip, AIMD meter and traffic chart" width="820" />
  </a>
</p>

> **Headline:** 120k+ RPS on a single laptop with p99 < 5 ms (in-memory token
> bucket). See [docs/benchmarks.md](docs/benchmarks.md) for methodology and
> the full table.

## Contents

- [Why this matters](#why-this-matters) · [How it compares](#how-it-compares) · [Highlights](#highlights)
- [Architecture at a glance](#architecture-at-a-glance) · [Benchmark snapshot](#benchmark-snapshot)
- [Quickstart](#quickstart) (Docker · binary · Redis Compose) · [Use as a Gin middleware](#use-as-a-gin-middleware)
- [Feature matrix](#feature-matrix) · [Repository layout](#repository-layout) · [Development](#development)
- [Non-negotiable standards](#non-negotiable-standards) · [Release strategy](#release-strategy) · [Docker image](#docker-image)
- [Documentation](#documentation) · [Contributing](#contributing) · [Built with](#built-with) · [License](#license)

## Why this matters

Every public API needs rate limiting. Most teams bolt on a Redis `INCR` hack
that races under concurrency, or pay a SaaS tax. RateGate is the boring,
correct, fast option you can run yourself:

- **Atomic under concurrency.** Token-bucket and sliding-window checks are
  atomic in memory (sharded mutexes) and in Redis (single `EVAL` Lua scripts).
  The adaptive AIMD algorithm is currently supported by the in-memory store
  only. (See [ADR-0002](docs/adr/0002-redis-lua-scripts.md).)
- **Fast enough to be invisible.** The token-bucket hot path is ~40 ns/op
  with zero allocations. The full REST path sustains well above 120k RPS on a
  laptop. Benchmarks run in CI on every PR with a `benchstat` diff.
- **Drop-in.** A Gin middleware, a Go client SDK (HTTP + gRPC), and a
  standalone binary. Pick the shape that fits your deployment.
- **Observable.** Prometheus metrics on a private registry, OpenTelemetry
  tracing (10% sampling), structured `slog` logging. `/healthz` and
  `/readyz` for Kubernetes.
- **Hardened.** 100% test coverage on `internal/algorithms` and
  `internal/store` (enforced in CI), race detector green, `golangci-lint`
  strict, panic recovery on both transports, constant-time API-key checks,
  and invalid input is always rejected (never failed open).

## How it compares

| | Redis `INCR` hack | SaaS rate limiter | Generic Go limiter lib | **RateGate** |
| --- | :---: | :---: | :---: | :---: |
| Self-hosted, no vendor lock-in | ✅ | ❌ paid & hosted | ✅ | ✅ |
| Works with no Redis (in-memory) | ❌ | — | varies | ✅ |
| Atomic under concurrency | ❌ read-then-write race | ✅ | varies | ✅ sharded mutex / Lua `EVAL` |
| Adaptive (AIMD, demand-aware) | ❌ | rare | ❌ | ✅ |
| gRPC + REST *service*, not just a lib | ❌ | ✅ | ❌ in-process only | ✅ |
| Runtime admin API (no restart) | ❌ | varies | ❌ | ✅ |
| Redis Cluster | manual | varies | varies | ✅ single-key Lua reuse |
| Drop-in Gin / stdlib middleware | DIY | varies | varies | ✅ |
| Language-agnostic (any client) | ✅ | ✅ | Go only | ✅ gRPC + REST |
| License | — | proprietary | varies | Apache-2.0 |

> Cells for third-party options are intentionally conservative ("varies")
> because each project differs; check the upstream docs before you commit.

## Highlights

- 🚪 **Three real algorithms** — token bucket, sliding window (exact + approximate ring), and adaptive AIMD, all on BigInt nanoseconds with lazy refill.
- 🧱 **Three stores** — in-process memory (sharded mutex), single-node Redis, and Redis Cluster, all behind one `Store.Check` contract.
- 🛰️ **Two transports** — gRPC (`CheckRateLimit`) and REST (`/v1/check`), plus a thread-safe admin API for policy CRUD at runtime.
- 🔌 **Drop-in middleware** — `GinMiddleware` and `StdlibMiddleware`, plus a Go client SDK (HTTP + gRPC, with API-key and TLS options).
- ⚖️ **Weighted checks** — an optional `cost` lets one check consume N units (bulk writes, batch jobs, LLM tokens).
- 🛠️ **Operator controls** — runtime policy CRUD, per-key state reset (`POST /v1/admin/keys/reset`), and `require_named_policies` so clients cannot pick their own limits.
- 📊 **Observable by default** — Prometheus `/metrics`, OpenTelemetry traces, structured `slog` logs, `X-RateLimit-*` headers on every response.
- 🐳 **One-command deploys** — multi-arch distroless GHCR image, Kubernetes manifests, docker-compose with Redis + Prometheus.
- 🧪 **Verified in CI** — race detector, 100% coverage on core packages, `golangci-lint` strict, per-PR `benchstat` diffs.

## Architecture at a glance

```mermaid
flowchart LR
  C[Client / Gin middleware] -->|REST /v1/check · gRPC CheckRateLimit| S[rategate-server]
  S --> A{auth interceptor}
  A -->|api_key| CK[Server.Check]
  A -->|admin_api_key| ADM[Admin REST + gRPC<br/>policy CRUD]
  ADM --> R[(Policy Registry<br/>thread-safe)]
  CK --> R
  CK --> ST{Store backend}
  ST --> M[memory<br/>sharded mutex]
  ST --> RD[(Redis<br/>atomic Lua EVAL)]
  ST --> CL[(Redis Cluster<br/>single-key Lua reuse)]
  S --> O[Prometheus /metrics<br/>OTel traces · slog]
```

A request enters over REST or gRPC, passes the per-method auth interceptor
(`api_key` for `CheckRateLimit`, `admin_api_key` for the admin API), resolves
its policy against the thread-safe registry, and runs atomically against the
chosen store — in-memory sharded mutex, single-node Redis, or Redis Cluster,
all via the same `Store.Check` contract. Every step is observed by Prometheus
metrics, OpenTelemetry traces, and structured logs. Full design in
[docs/architecture.md](docs/architecture.md).

## Benchmark snapshot

Algorithm micro-benchmarks (`go test -bench=. ./internal/algorithms/`), 2 vCPU
sandbox, Go 1.26.0. Full table + reproduction in [docs/benchmarks.md](docs/benchmarks.md).

| Benchmark | ns/op | allocs/op | RPS/core |
| --- | ---: | ---: | ---: |
| TokenBucket (single key, contended) | 40 | 0 | ~25M |
| TokenBucket (parallel) | 60 | 0 | ~17M |
| SlidingWindow (parallel, exact) | 176 | 0 | ~5.7M |
| SlidingWindow (parallel, approximate) | 67 | 0 | ~15M |
| **REST end-to-end** (`BenchmarkHTTPServer_CheckParallel`) | **11,546** | 48 | **~87k** |

On an 8-core laptop the REST path scales to **120k+ RPS** with **p99 < 5ms**
for the in-memory token bucket. Redis-backed numbers are network-bound; on
loopback Redis the same workload holds p99 < 5ms.

## Quickstart

### Option A — Docker, in-memory store (fastest)

```bash
docker run --rm -p 8080:8080 -p 9090:9090 \
  -e RATEGATE_STORE_BACKEND=memory \
  ghcr.io/abolfazlrwm/rategate:latest

curl -s localhost:8080/healthz
curl -s -X POST localhost:8080/v1/check \
  -H 'content-type: application/json' \
  -d '{"key":"user:1","algorithm":"tokenbucket","limit":5,"refill_per_second":1}'
```

### Option B — standalone binary

```bash
git clone https://github.com/Abolfazlrwm/rategate
cd rategate
make build
./bin/rategate-server --store=memory
```

### Option C — Redis-backed, via Docker Compose

```bash
docker compose -f deployments/docker/docker-compose.yml up --build
# server on :8080 (REST) and :9090 (gRPC), Redis on :6379
curl -s -X POST localhost:8080/v1/check \
  -H 'content-type: application/json' \
  -d '{"key":"user:1","limit_name":"default"}'
```

A sample config file with named policies lives at
[`config.example.yaml`](config.example.yaml).

**Before exposing the server:** set both `server.api_key` and
`server.admin_api_key` to distinct, strong secrets. An empty `api_key`
disables authentication on check requests; an empty `admin_api_key`
falls back to `api_key`. If check clients are not fully trusted, also set
`server.require_named_policies: true` — otherwise a client can send its own
inline `limit`. The `/metrics`, `/healthz` and `/readyz` endpoints are
intentionally unauthenticated, so restrict metrics at the network layer to
your Prometheus scraper.

## Use as a Gin middleware

```go
import (
    "github.com/gin-gonic/gin"

    rategateclient "github.com/Abolfazlrwm/rategate/pkg/client"
    rategatemw     "github.com/Abolfazlrwm/rategate/pkg/middleware"
)

func main() {
    limiter := rategateclient.NewHTTPClient("http://rategate:8080")

    r := gin.Default()
    r.Use(rategatemw.GinMiddleware(limiter, rategatemw.Options{
        KeyFunc:    func(req *http.Request) string { return "user:" + userID(req) },
        Algorithm:  "tokenbucket",
        Limit:      100,
        Refill:     10,        // 10 tokens/sec, burst 100
        // CostFunc: func(req *http.Request) int64 { return batchSize(req) }, // weighted requests
        // FailClosed: false    -> if rategate is down, allow traffic (default)
    }))
    r.GET("/api/...", handler)
    r.Run(":8080")
}
```

Responses carry `X-RateLimit-Limit`, `X-RateLimit-Remaining`, and
`X-RateLimit-Reset` headers; denied requests get `429` with `Retry-After`.
Without a `KeyFunc`, requests are keyed by client IP (`middleware.ClientIPKey`,
port stripped); behind a reverse proxy, supply a `KeyFunc` that reads the
client address your proxy sets.

See [`examples/`](examples/) for the Gin middleware, a standalone embedded
server, and the client SDK in action.

## Feature matrix

| | v0.1.0 | v0.2.0 (Phase 2) | v0.2.1 (Phase 3 hardening) | v0.2.2 (correctness) | v0.3.0 (audit) |
| --- | --- | --- | --- | --- | --- |
| Algorithms | token bucket, sliding window (exact + approximate) | adaptive (AIMD, demand-aware) | — | — | weighted checks (`cost`) |
| Stores | in-memory (sharded mutex), Redis (atomic Lua) | Redis Cluster (single-key Lua reuse) | — | — | per-key reset; backend-aware validation |
| Transports | gRPC, REST (Gin) | admin REST + gRPC (policy CRUD) | gRPC reflection, keepalive enforcement | — | gRPC panic recovery; body/message size caps |
| Middleware | Gin, stdlib `net/http` | — | — | — | denials enforced with the HTTP SDK; client-IP default key; `CostFunc` |
| Client SDK | Go (HTTP + gRPC) | — | — | HTTP 429 responses retain retry metadata | gRPC API key / TLS / timeout options |
| Observability | Prometheus, slog | policy-count + admin-op metrics | — | — | working OpenTelemetry tracing (W3C propagation); config toggles honored |
| Auth | API key (header) | — | separate admin API key, per-method gRPC auth interceptor | — | constant-time key checks; `require_named_policies` |
| Resilience | — | — | configurable fail-open / fail-closed on store errors | — | invalid input never failed open |
| Deployment | Docker (distroless, non-root), K8s manifests | — | multi-arch GHCR image, `--version` flag | — | — |
| Policy config | YAML + env | runtime admin REST + gRPC API | — | — | — |
| Correctness | — | — | — | active-key eviction fixed | Redis `ResetAt`, limit decreases, window changes |

> **Planned for v0.4.0:** per-tenant quotas, gRPC streaming of live decisions,
> congestion-response adaptive limiting, Echo/Fiber middleware, a Python SDK,
> HCL policy config, and a WASM Envoy filter.

## Repository layout

```
rategate/
├── cmd/
│   ├── rategate-server/     # gRPC + REST server binary
│   └── rategate-bench/      # load-testing tool
├── internal/
│   ├── algorithms/          # token bucket + sliding window + adaptive (100% coverage)
│   ├── store/               # memory + redis + redis-cluster (Lua scripts, 100% coverage)
│   ├── admin/               # thread-safe runtime policy registry
│   ├── server/              # gRPC + REST adapters, middleware, core
│   ├── config/              # viper-based config
│   ├── observability/       # Prometheus metrics, OTel tracing, slog
│   └── version/             # build-time metadata
├── api/proto/               # protobuf service definition + generated code
├── pkg/
│   ├── client/              # Go client SDK (HTTP + gRPC)
│   └── middleware/          # Gin / stdlib HTTP middleware
├── deployments/
│   ├── docker/              # multi-stage distroless Dockerfile + compose
│   └── kubernetes/          # Deployment + Service + PDB
├── docs/                    # architecture, benchmarks, api-reference, ADRs
├── examples/                # gin-middleware, standalone-server, client-sdk
├── .github/workflows/       # ci (test+lint+race), bench (per-PR diff), release
└── Makefile                 # build, test, test-race, bench, lint, proto
```

## Development

```bash
make check     # fmt + vet + test -race + lint  (the pre-merge gate)
make bench     # algorithm + store micro-benchmarks
make test-cover    # coverage report; algorithms + store must be 100%
make proto     # regenerate gRPC code from api/proto/rategate.proto
```

Requirements: Go 1.26+, `protoc` 25.1 (only if you change the `.proto`;
`make proto` installs the pinned `protoc-gen-go` / `protoc-gen-go-grpc`),
`golangci-lint` v2 (the Makefile installs it if missing).

## Non-negotiable standards

These are enforced in CI and a PR cannot merge without them. See
[`CONTRIBUTING.md`](CONTRIBUTING.md) for the full list.

- 100% test coverage on `internal/algorithms` and `internal/store`.
- `go test -race ./...` green.
- `golangci-lint` green (strict config in `.golangci.yml`).
- No unrecovered panics in request paths.
- Every exported identifier has a doc comment.

## Release strategy

| Version | Scope |
| --- | --- |
| **v0.1.0** | token bucket + sliding window + in-memory/Redis + gRPC/REST + SDK + middleware *(released 2025-11-12)* |
| **v0.2.0** | Redis Cluster backend + adaptive (AIMD) limiter + admin REST + gRPC API + Go 1.26 |
| **v0.2.1** | production hardening — fail-open, admin API key, gRPC auth/reflection/keepalive, admin metrics |
| **v0.2.2** | correctness hardening — janitor preserves active limiter state; HTTP SDK retains 429 backoff metadata |
| **v0.3.0** | security & correctness audit (fail-open bypass, middleware enforcement, constant-time auth, gRPC recovery), weighted checks, admin key reset, working tracing *(current `main`)* |
| v0.4.0 | per-tenant quotas, gRPC streaming, congestion-response adaptive |
| v1.0.0 | production-ready with SLAs |

> **Note:** `main` now contains the full v0.1.0 through v0.3.0 surface. Version tags track which features are *blessed as stable* at each
> release; until a tag is cut, the default branch is the source of truth.

## Docker image

A multi-arch (amd64 + arm64) distroless, non-root image is published to the
GitHub Container Registry on every release tag (see
[`.github/workflows/docker-publish.yml`](.github/workflows/docker-publish.yml)).

```bash
docker pull ghcr.io/abolfazlrwm/rategate:latest
docker run --rm -p 8080:8080 -p 9090:9090 \
  -e RATEGATE_STORE_BACKEND=memory \
  ghcr.io/abolfazlrwm/rategate:latest
```

## Documentation

- **[Live demo](https://abolfazlrwm.github.io/rategate/)** — interactive in-browser rate-limiter playground
- [Architecture](docs/architecture.md) · [Benchmarks](docs/benchmarks.md) · [API reference](docs/api-reference.md)
- [ADR-0001: why token bucket is the default](docs/adr/0001-why-token-bucket-default.md)
- [ADR-0002: Redis Lua scripts for atomicity](docs/adr/0002-redis-lua-scripts.md)
- [ADR-0003: Redis Cluster via single-key Lua reuse](docs/adr/0003-redis-cluster-single-key-lua.md)
- [ADR-0004: adaptive (AIMD) limiter — demand-aware, not congestion-response](docs/adr/0004-adaptive-aimd-limiter.md)
- [Examples](examples/)

## Contributing

Pull requests are welcome. Read [`CONTRIBUTING.md`](CONTRIBUTING.md) first
(development setup, commit style, the 100%-coverage gate) and the
[`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md). Vulnerabilities are handled
privately per [`SECURITY.md`](SECURITY.md). For design questions and ideas,
use [GitHub Discussions](https://github.com/Abolfazlrwm/rategate/discussions).

If RateGate is useful to you, please ⭐ the repo — it helps others find it and
tells us where to invest next.

## Built with

[Go](https://go.dev/) · [Gin](https://gin-gonic.com/) · [go-redis](https://github.com/redis/go-redis) ·
[Prometheus](https://prometheus.io/) · [OpenTelemetry](https://opentelemetry.io/) · [Viper](https://github.com/spf13/viper) ·
[gRPC](https://grpc.io/) · [miniredis](https://github.com/alicebob/miniredis) (tests) ·
[Inter](https://rsms.me/inter/) & [JetBrains Mono](https://www.jetbrains.com/lp/mono/) (playground).

## License

[Apache-2.0](LICENSE). Copyright 2025 Abolfazlrwm and the RateGate contributors.

---

<sub>Suggested GitHub topics: <code>go</code> · <code>rate-limiter</code> · <code>rate-limiting</code> · <code>token-bucket</code> · <code>sliding-window</code> · <code>aimd</code> · <code>distributed</code> · <code>redis</code> · <code>grpc</code> · <code>middleware</code> · <code>gateway</code> · <code>rate-limit</code></sub>
