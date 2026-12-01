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
| `read_timeout` / `write_timeout` | `5s` | HTTP server timeouts |

**Auth is strongly recommended in production.** Leave both empty only for a
local dev instance bound to loopback. A distinct `admin_api_key` is recommended
so a leaked check-key cannot mutate policies. See [Security](../SECURITY.md).

### `store`

The core rate-limiting engine: backend, default algorithm, and in-memory tuning.

| Key | Default | Meaning |
| --- | --- | --- |
| `backend` | `memory` | `memory` \| `redis` \| `redis-cluster` |
| `default_algorithm` | `tokenbucket` | `tokenbucket` \| `slidingwindow` \| `adaptive` |
| `memory_shards` | `256` | shard count for the in-memory token-bucket map |
| `memory_sw_shards` | `256` | shards for the sliding-window map |
| `memory_sw_granularity` | `60` | sliding-window bucket granularity (seconds) |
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
| `metrics_enabled` | `true` | Prometheus metrics at `GET /metrics` |
| `tracing_enabled` | `false` | OTLP trace export |
| `otlp_endpoint` | `""` | e.g. `otel-collector:4317` |
| `service_name` | `rategate` | service name on exported spans |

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

The adaptive limiter holds a floor (`limit`) and grows toward `limit *
memory_adaptive_max_factor` when traffic is healthy (multiplicative increase),
backing off quickly on errors (multiplicative decrease). The `window` is the
AIMD sampling window. It is in-memory only because it tracks per-key recent
error rates in process memory.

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

Runtime changes take effect immediately without a restart, but are **not**
written back to the config file. To make a runtime change permanent, mirror it
in `rategate.yaml` and reload.

## Verifying your config

```bash
# start with an explicit file and watch the resolved config in the logs
rategate-server --config rategate.yaml
# or, env-only against the bundled defaults
RATEGATE_STORE_BACKEND=redis RATEGATE_REDIS_ADDR=redis:6379 rategate-server
```

The server logs the resolved backend, algorithm, and listener addresses at
startup. If a key is invalid, startup fails fast with a clear message.
