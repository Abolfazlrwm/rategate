# Configuration

RateGate is configured by a YAML file, environment variables, and optional
command-line flags. This document is the complete reference for every option.
For the interactive experience, open the [live playground][play]; for request
flow and components, see [architecture](architecture.md).

[play]: https://abolfazlrwm.github.io/rategate/

## Precedence

Highest to lowest:

1. **Flag** — e.g. `rategate-server --config /etc/rategate/rategate.yaml`
2. **Environment** — any `RATEGATE_*` variable (see below)
3. **Config file** — `rategate.yaml` in `.`, `./config`, or `/etc/rategate`
4. **Built-in defaults** — sane values baked into `internal/config`

A flag wins over an env var, which wins over the file, which wins over the
default. This lets you ship one image and tune it per environment: put the
stable base in the file, and override the per-deployment bits (Redis address,
API keys, log level) with env vars.

## Configuration sources

| Source | Where | Use it for |
| --- | --- | --- |
| Config file | `rategate.yaml` (see [`config.example.yaml`](../config.example.yaml)) | the full, commented baseline |
| Env vars | `RATEGATE_*` | per-deployment overrides in containers / k8s |
| Flags | `rategate-server --help` | one-off runs, debug |

### Environment variable mapping

The config loader is viper with `SetEnvPrefix("RATEGATE")`,
`SetEnvKeyReplacer(strings.NewReplacer(".", "_"))`, and `AutomaticEnv()`. That
means **every** config key is reachable as an env var: uppercase the key and
replace `.` with `_`, then prefix with `RATEGATE_`.

| Config key | Env var |
| --- | --- |
| `server.grpc_port` | `RATEGATE_SERVER_GRPC_PORT` |
| `server.rest_port` | `RATEGATE_SERVER_REST_PORT` |
| `server.api_key` | `RATEGATE_SERVER_API_KEY` |
| `server.admin_api_key` | `RATEGATE_SERVER_ADMIN_API_KEY` |
| `store.backend` | `RATEGATE_STORE_BACKEND` |
| `store.default_algorithm` | `RATEGATE_STORE_DEFAULT_ALGORITHM` |
| `store.fail_open` | `RATEGATE_STORE_FAIL_OPEN` |
| `redis.addr` | `RATEGATE_REDIS_ADDR` |
| `redis.password` | `RATEGATE_REDIS_PASSWORD` |
| `redis.db` | `RATEGATE_REDIS_DB` |
| `redis.pool_size` | `RATEGATE_REDIS_POOL_SIZE` |
| `observability.metrics_enabled` | `RATEGATE_OBSERVABILITY_METRICS_ENABLED` |
| `observability.tracing_enabled` | `RATEGATE_OBSERVABILITY_TRACING_ENABLED` |
| `observability.otlp_endpoint` | `RATEGATE_OBSERVABILITY_OTLP_ENDPOINT` |
| `observability.trace_sample_ratio` | `RATEGATE_OBSERVABILITY_TRACE_SAMPLE_RATIO` |
| `server.require_named_policies` | `RATEGATE_SERVER_REQUIRE_NAMED_POLICIES` |
| `server.max_key_length` | `RATEGATE_SERVER_MAX_KEY_LENGTH` |
| `server.max_request_bytes` | `RATEGATE_SERVER_MAX_REQUEST_BYTES` |
| `server.idle_timeout` | `RATEGATE_SERVER_IDLE_TIMEOUT` |
| `server.shutdown_delay` | `RATEGATE_SERVER_SHUTDOWN_DELAY` |
| `server.shutdown_timeout` | `RATEGATE_SERVER_SHUTDOWN_TIMEOUT` |
| `server.config_poll_interval` | `RATEGATE_SERVER_CONFIG_POLL_INTERVAL` |
| `policy_store.backend` | `RATEGATE_POLICY_STORE_BACKEND` |
| `policy_store.resync_interval` | `RATEGATE_POLICY_STORE_RESYNC_INTERVAL` |
| `log.level` | `RATEGATE_LOG_LEVEL` |
| `log.format` | `RATEGATE_LOG_FORMAT` |

Slice and map keys (e.g. `cluster.addrs`, `policies`) are awkward to express as
a single env var and are best set in the file. See [`.env.example`](../.env.example)
for a ready-to-copy starter.

## Config file reference

The canonical, commented file is [`config.example.yaml`](../config.example.yaml).
The sections below explain what each block controls.

### `server`

gRPC and REST listen addresses, timeouts, and auth.

| Key | Default | Meaning |
| --- | --- | --- |
| `grpc_host` / `grpc_port` | `0.0.0.0:9090` | gRPC listener (the primary API) |
| `rest_host` / `rest_port` | `0.0.0.0:8080` | REST + admin listener |
| `api_key` | `""` (disabled) | if set, required on `/v1/check` and gRPC `CheckRateLimit` |
| `admin_api_key` | `""` → falls back to `api_key` | credential for `/v1/admin/*` and gRPC `AdminService` |
| `read_timeout` / `write_timeout` | `5s` | HTTP server timeouts (`read_timeout` also bounds header reads; `0` falls back to 5s for headers) |
| `idle_timeout` | `60s` | idle keep-alive REST connections are closed after this |
| `require_named_policies` | `false` | reject check requests without `limit_name` (clients cannot choose their own limits) |
| `max_key_length` | `1024` | maximum rate-limit key size in bytes; longer keys get 400 / `InvalidArgument` |
| `max_request_bytes` | `65536` | cap on REST request bodies (413) and inbound gRPC messages |
| `shutdown_delay` | `0s` | after SIGTERM, report not-ready but keep serving this long so load balancers stop routing here (use ~5s on Kubernetes) |
| `shutdown_timeout` | `10s` | maximum time to finish in-flight requests once listeners stop; remaining connections are then closed |
| `config_poll_interval` | `0s` (off) | re-read the config file at this interval and apply policy changes when its contents change |
| `trusted_proxies` | `[]` | proxy IPs/CIDRs whose `X-Forwarded-For` is believed for the logged `client_ip`; empty trusts none |

**Auth is strongly recommended in production.** Leave both empty only for a
local dev instance bound to loopback. A distinct `admin_api_key` is recommended
so a leaked check-key cannot mutate policies. See [Security](../SECURITY.md).

**Inline vs named policies.** By default a check may carry its own
`algorithm` / `limit` / `refill_per_second` / `window_ms`, which means the
*client* chooses its limit — fine for trusted internal callers. When check
clients are not fully trusted, set `require_named_policies: true` so limits
are owned by operators (config file or admin API).

### `store`

The core rate-limiting engine: backend, default algorithm, and in-memory tuning.

| Key | Default | Meaning |
| --- | --- | --- |
| `backend` | `memory` | `memory` \| `redis` \| `redis-cluster` |
| `default_algorithm` | `tokenbucket` | `tokenbucket` \| `slidingwindow` \| `adaptive` |
| `memory_shards` | `256` | shard count for the in-memory token-bucket map |
| `memory_sw_shards` | `256` | shards for the sliding-window map |
| `memory_sw_granularity` | `60` | number of sub-buckets each sliding window is divided into (higher = smoother boundary, more memory) |
| `memory_sw_approximate` | `false` | use the approximate sliding-window variant |
| `memory_adaptive_shards` | `256` | shards for the adaptive (AIMD) limiter |
| `memory_sweep_interval` | `1m` | janitor period for evicting idle key state |
| `memory_sweep_idle` | `1h` | keys idle this long are evicted |
| `memory_adaptive_max_factor` | `4.0` | adaptive effective limit ∈ `[floor, floor*max_factor]` |
| `fail_open` | `false` | `true` = admit on store error (e.g. Redis down); `false` (default) = deny |

`fail_open: false` is the safer default: if Redis is down, requests are denied
rather than allowed unbounded. Set `true` only when availability matters more
than correctness for your traffic (e.g. a best-effort feature gate).

### `redis`

Used when `store.backend` is `redis`. Atomicity is provided by Lua scripts —
see [ADR-0002](adr/0002-redis-lua-scripts.md).

| Key | Default | Meaning |
| --- | --- | --- |
| `addr` | `localhost:6379` | Redis address |
| `password` | `""` | AUTH password (leave empty if none) |
| `db` | `0` | Redis DB index |
| `pool_size` | `0` → `GOMAXPROCS*10` | connection pool size |
| `prefix` | `rategate` | key prefix for all RateGate keys |

### `cluster`

Used when `store.backend` is `redis-cluster`. The client discovers nodes via
`CLUSTER SLOTS` from the seed addrs. Single-key Lua scripts are reused without
cross-slot operations — see [ADR-0003](adr/0003-redis-cluster-single-key-lua.md).

| Key | Default | Meaning |
| --- | --- | --- |
| `addrs` | `[localhost:7000,7001,7002]` | seed node addresses |
| `password` | `""` | AUTH password |
| `pool_size` | `0` → `GOMAXPROCS*10` | per-node pool size |
| `route_randomly` | `false` | spread reads to replicas (latency vs. freshness tradeoff) |
| `max_redirects` | `3` | MOVED/ASK retries |
| `prefix` | `rategate` | key prefix |

### `policies`

A list of named rate-limit policies. Each request picks a policy by name
(REST `?policy=`, gRPC `CheckRateLimit.policy`); the default policy is `default`.

```yaml
policies:
  - name: "default"
    algorithm: tokenbucket
    limit: 100              # bucket capacity
    refill_per_second: 10   # tokens added per second
  - name: "sms-per-minute"
    algorithm: slidingwindow
    limit: 3
    window: 60s
  - name: "adaptive-burst"
    algorithm: adaptive
    limit: 200              # steady-state floor
    window: 10s             # AIMD sampling window
```

Policies can also be created, updated, and deleted at runtime via the REST
admin API without restarting (see [Runtime policy management](#runtime-policy-management)).
Runtime changes are **not** persisted to the file; reload to reseed.

### `observability`

| Key | Default | Meaning |
| --- | --- | --- |
| `metrics_enabled` | `true` | Prometheus metrics at `GET /metrics`; `false` removes the route and stops recording |
| `tracing_enabled` | `false` | OpenTelemetry tracing (server spans + `rategate.Check` spans, W3C propagation); requires `otlp_endpoint` |
| `otlp_endpoint` | `""` | OTLP/gRPC collector, e.g. `otel-collector:4317` |
| `service_name` | `rategate` | service name on exported spans |
| `trace_sample_ratio` | `0.1` | fraction of root traces sampled, in `[0, 1]`; requests with a sampled `traceparent` are always recorded |

### `log`

| Key | Default | Meaning |
| --- | --- | --- |
| `level` | `info` | `debug` \| `info` \| `warn` \| `error` |
| `format` | `json` | `json` \| `text` |

## Algorithms

| Algorithm | When to use |
| --- | --- |
| `tokenbucket` (default) | most cases — allows short bursts up to `limit`, refills at `refill_per_second` |
| `slidingwindow` | strict per-window caps (e.g. "3 SMS per 60s") with no burst tolerance |
| `adaptive` (AIMD) | demand-aware: effective limit adapts in `[limit, limit*max_factor]` to actual load. In-memory only — see [ADR-0004](adr/0004-adaptive-aimd-limiter.md) |

### Adaptive (AIMD) tuning

The adaptive limiter holds a floor (`limit`) and an effective limit that lives
in `[limit, limit * memory_adaptive_max_factor]`. At the end of each sampling
`window` it compares that window's demand (admitted + rejected units) with the
previous window's: rising demand grows the effective limit *additively*
(by `max(1, limit/4)`), falling demand retracts it *multiplicatively* (halving,
never below the floor). The signal is demand trend, not downstream errors or
latency — see [ADR-0004](adr/0004-adaptive-aimd-limiter.md). It is in-memory
only; configuring an `adaptive` policy or default with a Redis backend is
rejected at startup.

## Runtime policy management

Policies can be managed at runtime through the REST admin API (requires
`admin_api_key` when set):

| Method | Path | Action |
| --- | --- | --- |
| `POST` | `/v1/admin/policies` | create a policy |
| `GET` | `/v1/admin/policies` | list policies |
| `GET` | `/v1/admin/policies/:name` | read one policy |
| `PUT` | `/v1/admin/policies/:name` | update a policy |
| `DELETE` | `/v1/admin/policies/:name` | delete a policy |
| `POST` | `/v1/admin/keys/reset` | clear one key's limiter state (body `{"key", "algorithm"}`) |

Runtime changes take effect immediately without a restart, but are **not**
written back to the config file. To make a runtime change permanent, mirror it
in `rategate.yaml` and reload.

## Where policies live: `policy_store`

| Key | Default | Meaning |
| --- | --- | --- |
| `policy_store.backend` | `local` | `local` or `redis` (see below) |
| `policy_store.resync_interval` | `30s` | `redis` only: how often each instance re-reads the store even without a change notification |

**`local`** — each instance holds its own copy. The config file is the source
of truth and is re-applied on reload. Admin API changes affect only the
instance that receives the request, which is fine for a single instance and
wrong for several behind a load balancer: use the file (GitOps) or switch to
`redis`.

**`redis`** — policies live in a hash in the same Redis or Redis Cluster as
the limiter state (`{prefix}:policies`). Every admin API change is written
there atomically and announced on `{prefix}:policies:changed`; each instance
re-reads the hash when notified and every `resync_interval`, so a missed
notification only delays convergence. Consequences:

- The policies in the config file **seed an empty store once** (the first
  instance to start wins). After that the store is authoritative: restarts
  and file reloads do not overwrite admin API changes. Deleting the final
  policy leaves the shared set intentionally empty, even across restarts.
  This guarantee requires Redis to retain its data; it does not survive
  eviction, a database flush, or loss of the Redis volume.
- `GET /v1/admin/policies` on any instance reflects a change within
  milliseconds of the notification.
- A stored policy this instance cannot run (malformed, or `adaptive` on Redis)
  is skipped and logged; the rest still load.
- If Redis is unreachable at startup, the instance keeps the file policies
  in its cache and rejects admin writes with 503 while Redis is unavailable.
  On recovery it retries initialization before reading or mutating the
  shared set: a fresh store is seeded; existing admin edits are preserved.
  Rate-limit checks still need the Redis backend (see `store.fail_open`).
- `rategate_policy_syncs_total{result="success"|"partial"|"error"}` counts
  refreshes; `partial` means some stored entries were skipped.

## Reloading policies without a restart

Policies in the config file can be changed while the server runs:

- send `SIGHUP` (`kill -HUP <pid>`), or
- set `server.config_poll_interval` (e.g. `15s`) and edit the file. Polling
  compares file contents, so it also works with Kubernetes ConfigMap volumes
  (mount the directory, not a `subPath`).

A reload validates the whole new policy set and swaps it in atomically; if the
file is invalid the running policies are kept and the error is logged.
Policies created or changed through the admin API are replaced by the file's
— the file is the source of truth. (With `policy_store.backend: redis` a
reload does not touch policies; the shared store is authoritative.) Only `policies` is hot-reloadable; changes
to other sections are logged as needing a restart. Outcomes are counted in
`rategate_config_reloads_total{result="success"|"unchanged"|"error"}`.

## Verifying your config

```bash
rategate-server --validate --config rategate.yaml
# configuration OK: file=rategate.yaml backend=redis policies=4
```

When `--config` names a file, that file must exist and be readable, both at
startup and on reload. Without `--config`, the initial search may find no
file and use defaults plus environment variables. A failed reload keeps the
last accepted policy set.

`--validate` applies flags and environment exactly like a real start and exits
non-zero with the reason if anything is invalid — useful in CI before a
deploy.


```bash
# start with an explicit file and watch the resolved config in the logs
rategate-server --config rategate.yaml
# or, env-only against the bundled defaults
RATEGATE_STORE_BACKEND=redis RATEGATE_REDIS_ADDR=redis:6379 rategate-server
```

The server logs the resolved backend, algorithm, and listener addresses at
startup. If a key is invalid, startup fails fast with a clear message.
Validation runs again after command-line flags are applied, and rejects in
particular:

- an algorithm (policy or `store.default_algorithm`) the backend cannot
  evaluate — `adaptive` with `redis` / `redis-cluster`;
- duplicate policy names;
- `redis-cluster` without `cluster.addrs`;
- negative timeouts or limits, malformed `trusted_proxies` entries;
- `tracing_enabled` without `otlp_endpoint`, or a `trace_sample_ratio`
  outside `[0, 1]`.
