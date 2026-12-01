# Frequently asked questions

Short answers to the questions that come up when evaluating RateGate. For the
full picture, see [architecture](architecture.md),
[CONFIGURATION](CONFIGURATION.md), and [DEPLOYMENT](DEPLOYMENT.md). For the
interactive version, open the [playground](https://abolfazlrwm.github.io/rategate/).

## Which store backend should I pick?

`memory`, `redis`, or `redis-cluster` — pick by deployment shape and consistency
needs.

- **`memory`** — fastest, no external dependency, but state lives in the process.
  Use it for a single instance, for dev, or for a sidecar co-located with each
  app instance where per-instance limits are acceptable. State is lost on
  restart.
- **`redis`** — shared state across multiple RateGate instances. Use it whenever
  you run more than one replica or need limits to survive restarts. Atomicity is
  provided by Lua scripts ([ADR-0002](adr/0002-redis-lua-scripts.md)).
- **`redis-cluster`** — sharded Redis for horizontal scale. The client discovers
  nodes via `CLUSTER SLOTS` and reuses single-key Lua scripts without cross-slot
  operations ([ADR-0003](adr/0003-redis-cluster-single-key-lua.md)). Use it when
  a single Redis node is the bottleneck.

## gRPC or REST — which should I use?

gRPC is the primary API and the lower-overhead path for high-throughput
check calls (one persistent stream, protobuf, no JSON marshalling). Use REST
(`/v1/check`) when integrating with a system that speaks HTTP natively, for
ad-hoc `curl`, or for the admin API (`/v1/admin/*`). Both enforce the same
policies and the same auth (`api_key`). See the
[API reference](api-reference.md) for the request/response shapes.

## Which algorithm should I pick?

- **`tokenbucket`** (default) — allows short bursts up to `limit` and refills
  at `refill_per_second` tok/s. The right default for almost everything.
- **`slidingwindow`** — a strict cap per window (e.g. "3 SMS per 60s") with no
  burst tolerance. Use when the limit is a hard compliance boundary.
- **`adaptive`** (AIMD) — the effective limit adapts in
  `[limit, limit*max_factor]` to actual demand, growing when traffic is healthy
  and backing off quickly on errors. In-memory only, because it tracks per-key
  recent error rates in process memory ([ADR-0004](adr/0004-adaptive-aimd-limiter.md)).
  Use it for bursty, best-effort traffic where a fixed limit is either too loose
  or too tight.

The playground lets you tune all three side-by-side and watch each request
admitted or denied in real time.

## Does it scale horizontally?

Yes, with the `redis` or `redis-cluster` backend: every replica talks to the
same shared store, so a `key` is rate-limited consistently no matter which
instance receives the check. The in-memory backend is per-instance and will
not agree across replicas — do not use it for a multi-replica deployment unless
you intend per-instance limits. The Kubernetes manifest runs 3 replicas against
a shared Redis by default.

## What happens when Redis is down?

Controlled by `store.fail_open`. The default is `false` (fail **closed**): if
the store errors, the request is **denied** — the safer choice, because an
unbounded failure mode is worse than a temporary deny. Set `fail_open: true`
only when you have decided that availability outranks correctness for this
traffic (e.g. a best-effort feature gate where a temporary over-admit is
preferable to a hard outage). Prometheus exposes `rategate_store_errors_total`
so you can alert either way.

## Can I use RateGate as a library?

Yes. The public packages are:

- [`pkg/middleware`](../pkg/middleware) — drop-in Gin middleware (see
  [`examples/gin-middleware`](../examples/gin-middleware)).
- [`pkg/client`](../pkg/client) — Go client for the gRPC API.
- [`examples/standalone-server`](../examples/standalone-server) — embed the
  limiter directly in your own Go binary, no separate server.

The server (`cmd/rategate-server`) is just one way to run it; the core
`internal/algorithms` + `internal/store` packages are importable.

## How is authentication handled?

Two optional credentials, both empty by default (dev only):

- `server.api_key` — required on `/v1/check` and gRPC `CheckRateLimit`.
- `server.admin_api_key` — required on `/v1/admin/*` and gRPC `AdminService`.
  If empty, it falls back to `api_key`; a distinct admin key is strongly
  recommended so a leaked check-key cannot mutate policies.

In Kubernetes, inject the key from a secret (`rategate-secrets/api-key`). See
[SECURITY](../SECURITY.md) for the reporting policy and [CONFIGURATION](CONFIGURATION.md#server)
for the keys.

## What observability does it ship with?

Prometheus metrics at `GET /metrics` (`observability.metrics_enabled: true` by
default), and optional OTLP trace export (`observability.tracing_enabled: true`
+ `otlp_endpoint`). The Kubernetes manifest is annotated for Prometheus
scraping. The compose stack includes an optional Prometheus container behind
the `observability` profile.

## Can policies change at runtime?

Yes — through the REST admin API (`POST/GET/PUT/DELETE /v1/admin/policies`,
requires `admin_api_key`). Changes take effect immediately without a restart,
but are **not** written back to the config file. To make a runtime change
permanent, mirror it in `rategate.yaml` and reload.

## Is the playground a real simulation?

Yes. The playground is a faithful port of the server's token-bucket,
sliding-window, and adaptive algorithms to JavaScript, running entirely in the
browser. It is not a mock or a slideshow — the same math that decides
admit/deny on the server decides it in the page, and the same unit tests
(`playground/test/`) cover both. It needs no backend and makes no external
runtime requests.

## What clients can talk to it?

Anything that speaks gRPC or HTTP. The first-class SDK is Go
([`pkg/client`](../pkg/client)), but because the API is gRPC + protobuf, you
can generate a client for any language from [`api/proto`](../api/proto), and
the REST gateway means any HTTP client works out of the box.
