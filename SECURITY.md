# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in RateGate, **please do not open a
public GitHub issue**. Instead, report it privately via one of:

- **GitHub Security Advisories** (preferred): go to the
  [Security tab](https://github.com/Abolfazlrwm/rategate/security/advisories/new)
  of the repository and click "Report a vulnerability". This keeps the report
  private to the maintainers and lets us publish a coordinated advisory with
  credit when the fix ships.
- Email the maintainer directly if you cannot use Security Advisories.

Please include:

- A description of the issue and its impact (what an attacker could do).
- The affected version(s) and a minimal reproduction (config, request, log).
- Any suggested fix or mitigation, if you have one.

## Response Expectations

- **Acknowledgement**: within 3 business days of the report.
- **Status update**: at least every 7 days until resolution.
- **Coordinated disclosure**: we will not publicly disclose the issue until a
  fix is available, or 90 days have elapsed since the report, whichever comes
  first. We will credit you in the advisory unless you ask to remain anonymous.
- A report that turns out not to be a vulnerability will be closed with an
  explanation.

## Supported Versions

The current `0.5.x` release line (including `main`) receives security
fixes. `0.4.x` receives critical fixes only. `0.2.x` is affected by the fail-open bypass and middleware
enforcement issues fixed in `0.3.0` (see the changelog) — upgrade. The
`0.1.x` line and older versions are unsupported.
Pin to a specific patch version in production and watch
[releases](https://github.com/Abolfazlrwm/rategate/releases) and
[security advisories](https://github.com/Abolfazlrwm/rategate/security/advisories).

| Version | Supported | Notes |
| ------- | :-------: | ---- |
| `0.5.x` | ✅ | current release and development line |
| `0.4.x` | ⚠️ | critical fixes only; upgrade to `0.5.x` |
| `0.3.x` | ❌ | upgrade to `0.5.x` |
| `0.2.x` | ❌ | upgrade to `0.3.x` (security fixes) |
| `0.1.x` | ❌ | upgrade required |
| `< 0.1.0` | ❌ | upgrade required |

## Scope

In scope:

- The `rategate-server` binary and its gRPC/REST handlers.
- The `pkg/client` and `pkg/middleware` libraries.
- The store backends (`internal/store`).

Out of scope (report to the upstream project instead):

- Vulnerabilities in dependencies (Redis, the Go toolchain, gRPC, Prometheus
  client) — report to the upstream CVE process; we will bump the dependency on
  our side once a fix is available.
- Issues that require already-privileged access to the host or Redis instance
  RateGate runs against (e.g. an attacker who already has Redis ADMIN).

## Hardening Notes for Operators

- **Set both API credentials before exposing the service.** Configure
  `server.api_key` to a strong random value; an empty value disables
  authentication on REST `/v1/check` and gRPC `CheckRateLimit`. Set
  `server.admin_api_key` to a separate strong value for policy CRUD.
  If the admin key is empty it falls back to `api_key`, so the two roles
  are only separated when both are explicitly configured.
- **Use `server.require_named_policies: true` when check clients are not
  fully trusted.** Otherwise a client can send an inline policy and pick its
  own limit. Keep `server.max_key_length` / `server.max_request_bytes` at
  their defaults or lower to bound per-key memory and request sizes.
- **Set `server.trusted_proxies`** only to the proxies you operate, so the
  logged client IP cannot be spoofed with `X-Forwarded-For`.
- **Leave `store.fail_open` at `false`** (the default) unless you have
  explicitly accepted the availability-over-safety tradeoff. Fail-open admits
  traffic when the store is unreachable, which means an unbounded burst during
  a Redis outage.
- **Run Redis with AUTH** (`redis.password` / `cluster.password`) and on an
  isolated network; RateGate does not encrypt the Redis connection — use a
  TLS sidecar or Redis 6+ TLS if the network is untrusted.
- **Do not expose `/metrics` publicly**; place it behind your scraper's own
  auth or restrict it at the network layer. `/metrics` is intentionally
  unauthenticated at the application layer so a scraper can reach it.
