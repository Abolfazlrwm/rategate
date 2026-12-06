# API Reference

RateGate exposes two transports with identical semantics: gRPC and REST.
Both accept a `Check` call that atomically evaluates whether one unit (or
`cost` units) of work may proceed for a given `(key, policy)` pair.

## gRPC

Service: `rategate.v1.RateGateService`

### `CheckRateLimit(CheckRateLimitRequest) -> CheckRateLimitResponse`

Evaluates the rate limit for `key` under the named policy (or, if
`limit_name` is empty, the inline fields).

**Request fields**

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `key` | string | yes | Rate-limit identity, e.g. `user:42`, `ip:10.0.0.1`, `tenant:acme:api:write`. |
| `limit_name` | string | no | Name of a pre-configured policy. Overrides inline fields. |
| `algorithm` | string | no* | `tokenbucket`, `slidingwindow`, or `adaptive`. Defaults to the server's configured default. |
| `limit` | int64 | no* | Burst capacity (token bucket) or window count (sliding window). |
| `refill_per_second` | double | no* | Token refill rate. Token bucket only. |
| `window_ms` | int64 | no* | Window duration in ms. Sliding window and adaptive. |
| `cost` | int64 | no | Units this check consumes (request weight). `0`/absent means 1. Applies to named and inline policies; must be `<= limit`. A denied request consumes nothing. |

\* Inline fields are required only when `limit_name` is empty. When the
server sets `server.require_named_policies: true`, requests without
`limit_name` are rejected.

Keys longer than `server.max_key_length` bytes (default 1024) are rejected.

**Response fields**

| Field | Type | Description |
| --- | --- | --- |
| `allowed` | bool | Whether the request is admitted. |
| `remaining` | int64 | Units left after this check (>= 0). |
| `limit` | int64 | The configured limit for surfacing headers. |
| `reset_at_unix_ms` | int64 | When the limit fully resets. |
| `retry_after_ms` | int64 | Suggested wait when denied. 0 when allowed. |
| `algorithm` | string | The algorithm actually applied. |

### `HealthCheck(HealthCheckRequest) -> HealthCheckResponse`

Returns `SERVING` when the server is ready and the store is reachable,
`NOT_SERVING` otherwise.

### Error codes

| Condition | gRPC code | REST status |
| --- | --- | --- |
| Missing or over-long `key` | `InvalidArgument` | 400 |
| Unknown `limit_name` | `InvalidArgument` | 400 |
| Invalid inline policy (limit <= 0, refill not a finite number > 0, missing window, ...) | `InvalidArgument` | 400 |
| Unknown algorithm, or one the store backend does not implement (`adaptive` on Redis) | `InvalidArgument` | 400 |
| `cost` negative or greater than the limit | `InvalidArgument` | 400 |
| Inline policy while `require_named_policies` is on | `InvalidArgument` | 400 |
| Missing / wrong API key | `Unauthenticated` | 401 |
| Request body over `server.max_request_bytes` | `ResourceExhausted` (message size) | 413 (or 400 if streamed) |
| Store error (Redis down), with `fail_open: false` | `Internal` | 500 |
| Unexpected panic in a handler | `Internal` | 500 |

Input errors are **never** subject to `store.fail_open` — only genuine store
failures are. Store-failure responses carry a generic message
(`rate-limit store failure`); the underlying error is logged server-side.

## Admin gRPC API

Service `rategate.v1.AdminService` mirrors the REST admin API and shares the
same thread-safe Registry, so a policy created via gRPC is immediately visible
to REST, to `CheckRateLimit`, and vice versa.

| RPC | Request | Response | Error codes |
| --- | --- | --- | --- |
| `ListPolicies` | `ListPoliciesRequest` | `ListPoliciesResponse{repeated Policy}` | — |
| `CreatePolicy` | `CreatePolicyRequest{policy}` | `Policy` | `AlreadyExists`, `InvalidArgument` |
| `GetPolicy` | `GetPolicyRequest{name}` | `Policy` | `NotFound` |
| `UpdatePolicy` | `UpdatePolicyRequest{name, policy}` | `Policy` | `NotFound`, `InvalidArgument` (incl. name mismatch) |
| `DeletePolicy` | `DeletePolicyRequest{name}` | `DeletePolicyResponse` | `NotFound` |
| `ResetKey` | `ResetKeyRequest{key, algorithm}` | `ResetKeyResponse{existed}` | `InvalidArgument`, `Unimplemented`, `Internal` |

`Policy` fields: `name`, `algorithm` (`tokenbucket` | `slidingwindow` |
`adaptive`), `limit`, `refill_per_second`, `window_ms`. On `UpdatePolicy`,
`name` must equal `policy.name` (no rename via Update), mirroring the REST PUT
rule. Policies whose algorithm the store backend cannot evaluate (e.g.
`adaptive` on Redis) are rejected with `InvalidArgument`.

## REST

Base URL: `http://<host>:8080`

### `POST /v1/check`

JSON body mirrors the gRPC request:

```json
{
  "key": "user:42",
  "limit_name": "strict"
}
```

or inline:

```json
{
  "key": "ip:10.0.0.1",
  "algorithm": "tokenbucket",
  "limit": 100,
  "refill_per_second": 10
}
```

or weighted (one check consuming 25 units, e.g. a 25-row bulk insert):

```json
{
  "key": "tenant:acme:bulk-insert",
  "limit_name": "rows-per-minute",
  "cost": 25
}
```

**Response** (200 when allowed, 429 when denied):

```json
{
  "allowed": true,
  "remaining": 4,
  "limit": 5,
  "reset_at_unix_ms": 1731400000000,
  "retry_after_ms": 0,
  "algorithm": "tokenbucket"
}
```

**Headers on every response**

| Header | Description |
| --- | --- |
| `X-RateLimit-Limit` | The configured limit. |
| `X-RateLimit-Remaining` | Units remaining. |
| `X-RateLimit-Reset` | Unix seconds when the limit resets. |

**Headers on 429**

| Header | Description |
| --- | --- |
| `Retry-After` | Whole seconds to wait before retrying (ceil). |

### `GET /healthz`

Liveness. Always 200 once the process is up.

```json
{"status":"alive","started_at":"2025-11-12T09:30:00Z"}
```

### `GET /readyz`

Readiness. 200 when the server is ready and the store is reachable; 503
otherwise.

### `GET /metrics`

Prometheus exposition. Metrics:

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `rategate_requests_total` | counter | store, algorithm, decision | Total checks. |
| `rategate_allowed_total` | counter | store, algorithm | Admitted checks. |
| `rategate_denied_total` | counter | store, algorithm | Denied checks. |
| `rategate_request_duration_seconds` | histogram | store, algorithm | End-to-end Check latency. |
| `rategate_store_latency_seconds` | histogram | store, operation | Store backend latency. |
| `rategate_policies` | gauge | — | Currently registered policies. |
| `rategate_admin_operations_total` | counter | operation, status | Admin API calls (`list`, `get`, `create`, `update`, `delete`, `reset_key`). |
| `rategate_store_errors_total` | counter | store, operation | Backend failures (`check`, `reset`); input errors are not counted. |
| `rategate_config_reloads_total` | counter | result | Config reloads (`success`, `unchanged`, `error`). |

The route is absent when `observability.metrics_enabled` is `false`.

### Tracing

With `observability.tracing_enabled: true` (and an `otlp_endpoint`), every
REST request and gRPC call gets a server span, and each evaluation a child
`rategate.Check` span with `rategate.store`, `rategate.algorithm`,
`rategate.policy`, `rategate.allowed`, `rategate.limit` and
`rategate.remaining` attributes. An incoming W3C `traceparent` (HTTP header or
gRPC metadata) is continued, and sampled parents are always recorded. The
rate-limit key is never recorded.

## Admin REST API

Policies can be managed at runtime (no restart) under `/v1/admin/policies`.
With `policy_store.backend: redis` changes reach every instance; with the
default `local` they apply only to the instance that serves the request (see
[CONFIGURATION](CONFIGURATION.md#where-policies-live-policy_store)). The
OpenAPI 3.1 description of the REST API is in
[`api/openapi.yaml`](../api/openapi.yaml).
These endpoints are gated by `server.admin_api_key` when set (falling back to
`server.api_key`); see [Authentication](#authentication). Mutations are applied
to a thread-safe registry and
are visible to subsequent `/v1/check` calls immediately.

### `GET /v1/admin/policies`

List all policies, sorted by name.

```json
{"policies":[{"name":"strict","algorithm":"tokenbucket","limit":5,"refill_per_second":1,"window_ms":0}]}
```

### `POST /v1/admin/policies`

Create a policy. `201 Created` on success; `409 Conflict` if the name exists;
`400 Bad Request` if the policy fails validation (missing name, non-positive
limit, unknown algorithm, or missing the algorithm-specific field).

```json
{"name":"burst","algorithm":"adaptive","limit":200,"window_ms":10000}
```

### `GET /v1/admin/policies/:name`

Fetch one policy. `404` if missing.

### `PUT /v1/admin/policies/:name`

Update an existing policy. The `name` in the body must match the path (no
rename via PUT). `200` on success; `404` if missing; `400` on validation
failure or name mismatch.

### `DELETE /v1/admin/policies/:name`

Delete a policy. `204 No Content` on success; `404` if missing. A deleted
policy is immediately unknown to `/v1/check` (references return `400`).

**Policy JSON shape**

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `name` | string | yes | Unique policy name. |
| `algorithm` | string | yes | `tokenbucket`, `slidingwindow`, or `adaptive`. |
| `limit` | int64 | yes | `> 0`. Floor (adaptive) / burst (tokenbucket) / window count (slidingwindow). |
| `refill_per_second` | double | tokenbucket | `> 0` for tokenbucket. |
| `window_ms` | int64 | slidingwindow / adaptive | `> 0`. Window duration in ms. |

Runtime changes are not persisted back to the config file; a process restart
re-seeds from file/env.

### `POST /v1/admin/keys/reset`

Discard the stored limiter state of one key, so its next check starts fresh
(full bucket / empty window / adaptive floor). Use it to unblock a client after
a mistaken burst or a policy fix; other keys are untouched. Same
authentication as the policy endpoints. Idempotent.

```json
{"key": "tenant/acme:api", "algorithm": "tokenbucket"}
```

`algorithm` is optional — when empty the key is reset under every algorithm
the store backend implements. The key travels in the body because rate-limit
keys routinely contain `/` and `:`.

| Status | Body | When |
| --- | --- | --- |
| 200 | `{"existed": true}` / `{"existed": false}` | state was removed / there was nothing to remove |
| 400 | `{"error": ...}` | missing or over-long key, unknown or unsupported algorithm |
| 401 / 503 | `{"error": ...}` | wrong admin key / admin API disabled |
| 501 | `{"error": ...}` | the store cannot reset keys |
| 500 | `{"error":"rate-limit store failure"}` | backend error |

## Authentication

RateGate has two independent credentials, configured via `server.api_key`
(env `RATEGATE_SERVER_API_KEY`) and `server.admin_api_key`
(env `RATEGATE_SERVER_ADMIN_API_KEY`).

- **`server.api_key`** gates the data plane: `POST /v1/check` (REST) and
  `rategate.v1.RateGateService/CheckRateLimit` (gRPC).
- **`server.admin_api_key`** gates the admin plane: `/v1/admin/*` (REST) and
  `rategate.v1.AdminService` (gRPC). When empty, admin routes fall back to
  `server.api_key` (Phase 2 behavior). Setting a distinct admin key is strongly
  recommended so check clients cannot create or delete policies.

Both transports read the credential from the same place:

- REST: `x-api-key: <key>` header.
- gRPC: `x-api-key` metadata key (enforced by a unary server interceptor with
  per-method key selection).

`/healthz`, `/readyz`, and `/metrics` are intentionally **public** so kubelet
probes and a metrics scraper can reach them without a credential; restrict
`/metrics` at the network layer if your environment requires it. gRPC health
and reflection are likewise public.

Requests without a valid key get `401 Unauthorized` (REST) /
`Unauthenticated` (gRPC). Leaving both keys empty disables auth — suitable
only for trusted sidecar deployments where the network is isolated.

### Store failure mode

`store.fail_open` (default `false`) controls what happens when the backing
store errors mid-Check. Fail-closed (default) surfaces the error and denies the
request (`500` REST / `Internal` gRPC) — the limiter is treated as broken, not
as silently denying. `fail_open=true` admits the request instead, so a Redis
outage does not take down the protected service, at the cost of an unbounded
burst while the store is unavailable. Choose deliberately.

## Go client SDK

```go
import "github.com/Abolfazlrwm/rategate/pkg/client"

// REST
c := client.NewHTTPClient("http://localhost:8080",
    client.WithHTTPAPIKey("secret"),
    client.WithHTTPTimeout(2 * time.Second),
)
resp, err := c.Check(ctx, client.CheckRequest{
    Key:       "user:42",
    Algorithm: "tokenbucket",
    Limit:     100,
    RefillPerSecond: 10,
})

// gRPC (API key, TLS and a default per-call timeout are optional)
gc, _ := client.NewGRPCClient("rategate:9090",
    client.WithGRPCAPIKey("secret"),
    client.WithGRPCTransportCredentials(credentials.NewTLS(&tls.Config{})),
    client.WithGRPCTimeout(500*time.Millisecond),
)
defer gc.Close()
resp, err = gc.Check(ctx, client.CheckRequest{Key: "user:42", LimitName: "strict", Cost: 3})
```

Denials differ by transport: over gRPC a denial is a normal response with
`Allowed == false`; `HTTPClient.Check` returns an `*client.HTTPError` with
`IsDenied() == true` (carrying the backoff metadata). Use
`client.DeniedDecision(err)` to tell a denial apart from an unreachable
limiter.

## Configuration

See `internal/config/config.go` for the full schema. Key environment
variables:

| Env | Default | Description |
| --- | --- | --- |
| `RATEGATE_SERVER_GRPC_PORT` | 9090 | gRPC port. |
| `RATEGATE_SERVER_REST_PORT` | 8080 | REST port. |
| `RATEGATE_SERVER_API_KEY` | "" | API key (empty disables auth). |
| `RATEGATE_STORE_BACKEND` | memory | `memory`, `redis`, or `redis-cluster`. |
| `RATEGATE_STORE_DEFAULT_ALGORITHM` | tokenbucket | `tokenbucket`, `slidingwindow`, or `adaptive`. |
| `RATEGATE_REDIS_ADDR` | localhost:6379 | Redis host:port (single-node `redis` backend). |
| `RATEGATE_REDIS_PASSWORD` | "" | Redis AUTH password. |
| `RATEGATE_REDIS_PREFIX` | rategate | Key namespace. |
| `RATEGATE_CLUSTER_*` | — | Redis Cluster settings (`addrs`, `route_randomly`, `max_redirects`, `prefix`); see `config.example.yaml`. `addrs` is configured via file or env list. |
| `RATEGATE_STORE_MEMORY_ADAPTIVE_MAX_FACTOR` | 4.0 | Cap for the adaptive limiter: effective limit in `[floor, floor*max_factor]`. |
| `RATEGATE_LOG_LEVEL` | info | debug/info/warn/error. |
| `RATEGATE_LOG_FORMAT` | json | json or text. |
| `RATEGATE_SERVER_REQUIRE_NAMED_POLICIES` | false | Reject inline policies; clients must send `limit_name`. |
| `RATEGATE_SERVER_MAX_KEY_LENGTH` | 1024 | Maximum key size in bytes. |
| `RATEGATE_SERVER_MAX_REQUEST_BYTES` | 65536 | Cap on REST bodies and inbound gRPC messages. |
| `RATEGATE_OBSERVABILITY_METRICS_ENABLED` | true | Enable /metrics. |
| `RATEGATE_OBSERVABILITY_TRACING_ENABLED` | false | Enable OTel tracing (requires an endpoint). |
| `RATEGATE_OBSERVABILITY_OTLP_ENDPOINT` | "" | OTLP/gRPC collector endpoint. |
| `RATEGATE_OBSERVABILITY_TRACE_SAMPLE_RATIO` | 0.1 | Fraction of root traces sampled. |

See [CONFIGURATION.md](CONFIGURATION.md) for the complete reference.
