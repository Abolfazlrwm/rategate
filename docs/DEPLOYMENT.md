# Deployment

RateGate ships as a distroless multi-arch container image on GHCR, a
docker-compose stack for local development, Kubernetes manifests for
production, and pre-built binaries attached to each GitHub Release. This
document covers each option and the production hardening checklist. For the
full configuration reference, see [CONFIGURATION](CONFIGURATION.md); for request
flow, see [architecture](architecture.md).

## Quick start: Docker

The published image is `ghcr.io/abolfazlrwm/rategate`. It exposes the REST
listener on `8080` and the gRPC listener on `9090`. The fastest way to try it
is the in-memory backend, which needs no external store:

```bash
docker run --rm -p 8080:8080 -p 9090:9090 \
  -e RATEGATE_STORE_BACKEND=memory \
  ghcr.io/abolfazlrwm/rategate:latest
```

Health check, then send a check:

```bash
curl -s localhost:8080/healthz
curl -s -X POST localhost:8080/v1/check \
  -H 'content-type: application/json' \
  -d '{"key":"user:1","algorithm":"tokenbucket","limit":5,"refill_per_second":1}'
```

Pin a specific version in production (`:0.4.0`; `:v0.4.0` is published too) rather than `:latest` so
rollouts are reproducible. The image is built for `linux/amd64` and
`linux/arm64` by the [docker-publish](https://github.com/Abolfazlrwm/rategate/actions/workflows/docker-publish.yml)
workflow from [`deployments/docker/Dockerfile`](../deployments/docker/Dockerfile)
— a multi-stage distroless build that runs as non-root (`UID 65532`).

## Local development: docker-compose

The compose stack at [`deployments/docker/docker-compose.yml`](../deployments/docker/docker-compose.yml)
brings up RateGate with a Redis 7 backend and an optional Prometheus scraper:

```bash
docker compose -f deployments/docker/docker-compose.yml up --build
# add the observability profile to also start Prometheus on :9091
docker compose -f deployments/docker/docker-compose.yml --profile observability up --build
```

The stack configures RateGate to use Redis (`RATEGATE_STORE_BACKEND=redis`,
`RATEGATE_REDIS_ADDR=redis:6379`), enables Prometheus metrics, and wires a
healthcheck on Redis so RateGate only starts once Redis is ready. The
Prometheus scrape config lives at
[`deployments/docker/prometheus.yml`](../deployments/docker/prometheus.yml).
Uncomment `RATEGATE_SERVER_API_KEY` in the compose file to require auth.

## Kubernetes

### Helm (recommended)

The chart in [`deployments/helm/rategate`](../deployments/helm/rategate) is
installed and exercised on a kind cluster in CI on every change.

```bash
helm install rategate deployments/helm/rategate -n rategate --create-namespace \
  --set auth.apiKey="$(openssl rand -hex 24)" \
  --set auth.adminApiKey="$(openssl rand -hex 24)" \
  --set config.redis.addr=redis-master.redis:6379
```

Everything under `config:` in [`values.yaml`](../deployments/helm/rategate/values.yaml)
is written to `/etc/rategate/rategate.yaml`, so any key from
[CONFIGURATION](CONFIGURATION.md) can be set there. Defaults worth knowing:

- `require_named_policies: true` — clients must send `limit_name`. Turn it off
  only if every caller is trusted.
- **Policy edits do not restart pods.** The ConfigMap is mounted as a
  directory and the server polls it (`config_poll_interval: 15s`); the rollout
  checksum ignores `policies`. Expect a new policy to be live within about a
  minute (kubelet ConfigMap sync plus one poll). Any other config change rolls
  the Deployment.
- Shutdown drains: pods report not-ready, keep serving for `shutdown_delay`
  (5s) so endpoints are removed, then finish in-flight requests within
  `shutdown_timeout` (15s). `terminationGracePeriodSeconds` (30) must exceed
  their sum.
- To manage policies through the admin API instead of the ConfigMap, set
  `config.policy_store.backend=redis`: every pod then serves the same set,
  and the ConfigMap's `policies` only seed an empty store. CI creates a
  policy through the Service and checks that each pod serves it.
- Credentials come from a Secret the chart creates, or from
  `auth.existingSecret` (keys `api-key`, `admin-api-key`, `redis-password`).
- Optional: `autoscaling.enabled` (HPA on CPU) and `serviceMonitor.enabled`
  (Prometheus Operator).

### Plain manifests

[`deployments/kubernetes/`](../deployments/kubernetes/) has a minimal
`Deployment` + `Service` + `PodDisruptionBudget` for clusters without Helm:

```bash
kubectl create namespace rategate
kubectl -n rategate create secret generic rategate-secrets \
  --from-literal=api-key=$(openssl rand -hex 24)
kubectl apply -f deployments/kubernetes/
```

Either way, use `redis` or `redis-cluster` as the backend so replicas share
state; the memory backend is per pod.

## Binary from a Release

Each [GitHub Release](https://github.com/Abolfazlrwm/rategate/releases) attaches
pre-built `rategate-server` and `rategate-bench` binaries for
`linux/amd64`, `linux/arm64`, `darwin/amd64`, and `darwin/arm64`, plus an
archive per platform and a `checksums.txt`. GoReleaser injects the version,
commit, and build date at compile time (see
[`.goreleaser.yml`](../.goreleaser.yml)):

```bash
version=0.4.0
base=https://github.com/Abolfazlrwm/rategate/releases/download/v${version}
curl -sLO "${base}/rategate_${version}_linux_amd64.tar.gz"
curl -sLO "${base}/checksums.txt"
sha256sum --ignore-missing -c checksums.txt   # verify before extracting
tar xzf "rategate_${version}_linux_amd64.tar.gz"
./rategate-server --validate --config rategate.yaml
./rategate-server --config rategate.yaml
```

Each archive also has an SPDX SBOM (`*.sbom.json`) next to it.

## Build from source

The [`Makefile`](../Makefile) wraps the common commands. Building requires Go
1.26+:

```bash
make build          # builds cmd/rategate-server and cmd/rategate-bench into bin/
# or directly:
go build -o bin/rategate-server ./cmd/rategate-server
```

See [CONTRIBUTING](../CONTRIBUTING.md) for the full development setup
(`make check`, `make test-cover`, `make bench`, `make proto`).

## Playground / docs site

The interactive playground at <https://abolfazlrwm.github.io/rategate/> is a
single self-contained `docs/index.html` built from
[`playground/src/`](../playground/) by [`playground/build.py`](../playground/build.py).
On every push to `main`, the
[playground workflow](https://github.com/Abolfazlrwm/rategate/actions/workflows/playground.yml)
rebuilds `docs/index.html` and publishes it to GitHub Pages. The page has no
backend, no signup, and no external runtime requests — it runs a faithful port
of the server's token-bucket, sliding-window, and adaptive algorithms entirely
in the browser. The same page is also mirrored on Vercel's edge CDN at
<https://rategate-zeta.vercel.app/>; the GitHub Pages URL is canonical
(auto-redeploys on every push to `main`), while the Vercel mirror is a snapshot
of the current release.

## Production hardening checklist

- **Pin the image tag** to a release version (`:0.4.0`), not `:latest`.
- **Set `api_key` and a distinct `admin_api_key`** (env or secret). Leave empty
  only for a loopback dev instance. See [SECURITY](../SECURITY.md).
- **Use Redis or `redis-cluster`** as the store backend for any multi-replica
  deployment so rate-limit state is shared and consistent.
- **Set a Redis password** (`RATEGATE_REDIS_PASSWORD`) and restrict Redis to
  the RateGate network.
- **Terminate TLS** at your ingress or a sidecar; the server itself listens
  plain HTTP/gRPC.
- **Leave `fail_open: false`** (the default) unless you have explicitly decided
  availability outranks correctness for this traffic.
- **Enable Prometheus metrics** (`observability.metrics_enabled: true`) and
  alert on `rate(rategate_store_errors_total[5m]) > 0` (the backend is failing;
  checks are erroring or failing open), on spikes in `rategate_denied_total`,
  and on `rategate_config_reloads_total{result="error"}`.
- **Set resource requests/limits** and rely on the `/readyz` + `/healthz`
  probes for rollout control.
