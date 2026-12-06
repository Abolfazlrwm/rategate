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

Pin a specific version in production (`:v0.3.0`) rather than `:latest` so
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

Production manifests live in [`deployments/kubernetes/`](../deployments/kubernetes/).
[`deployment.yaml`](../deployments/kubernetes/deployment.yaml) defines a 3-replica
`Deployment` with a `PodDisruptionBudget` (`minAvailable: 2`), a rolling update
strategy (`maxUnavailable: 0`, `maxSurge: 1`), and a hardened pod
`securityContext`:

- `runAsNonRoot: true`, `runAsUser/runAsGroup/fsGroup: 65532` (distroless non-root)
- `seccompProfile: RuntimeDefault`
- container: `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`,
  `capabilities.drop: [ALL]`
- an `emptyDir` mounted at `/tmp` (the only writable path the process needs)

Probes target the REST listener: `readinessProbe` → `/readyz`,
`livenessProbe` → `/healthz`. Resources are pinned to `100m/64Mi` requests and
`1000m/256Mi` limits — tune to your traffic. The API key is injected from a
Kubernetes secret (`rategate-secrets/api-key`, optional):

```bash
kubectl create namespace rategate
kubectl -n rategate create secret generic rategate-secrets \
  --from-literal=api-key=$(openssl rand -hex 24)
kubectl apply -f deployments/kubernetes/
```

[`service.yaml`](../deployments/kubernetes/service.yaml) exposes the `rest` and
`grpc` ports. Use Redis or `redis-cluster` as the store backend so all replicas
share rate-limit state — the in-memory backend is per-pod and will not agree
across replicas. See [CONFIGURATION](CONFIGURATION.md#store) for backend
selection.

## Binary from a Release

Each [GitHub Release](https://github.com/Abolfazlrwm/rategate/releases) attaches
pre-built `rategate-server` and `rategate-bench` binaries for
`linux/amd64`, `linux/arm64`, `darwin/amd64`, and `darwin/arm64`, plus an
archive per platform and a `checksums.txt`. GoReleaser injects the version,
commit, and build date at compile time (see
[`.goreleaser.yml`](../.goreleaser.yml)):

```bash
version=v0.3.0
curl -sL https://github.com/Abolfazlrwm/rategate/releases/download/${version}/rategate-server_${version}_linux_amd64.tar.gz | tar xz
./rategate-server --config rategate.yaml
rategate-server --version   # prints version, commit, date
```

Verify the download against `checksums.txt` before trusting it:

```bash
curl -sL https://github.com/Abolfazlrwm/rategate/releases/download/${version}/checksums.txt | sha256sum -c -
```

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

- **Pin the image tag** to a release version (`:v0.3.0`), not `:latest`.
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
  alert on `rategate_check_denied_total` spikes and `rategate_store_errors_total`.
- **Set resource requests/limits** and rely on the `/readyz` + `/healthz`
  probes for rollout control.
