#!/usr/bin/env bash
# End-to-end test of the Helm chart on a kind cluster (run by CI).
#
# Builds the image from the working tree, installs the chart against an
# in-cluster Redis, exercises the REST API through the Service, then edits a
# policy with `helm upgrade` and verifies it is applied by config polling
# without restarting any pod.
set -euo pipefail

CLUSTER="${KIND_CLUSTER:-chart-testing}"
NS=rategate-e2e
RELEASE=rg
CHART=deployments/helm/rategate

docker build -q -t rategate:e2e -f deployments/docker/Dockerfile .
kind load docker-image rategate:e2e --name "$CLUSTER"

kubectl create namespace "$NS"
kubectl -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis-master}
spec:
  selector: {matchLabels: {app: redis}}
  template:
    metadata: {labels: {app: redis}}
    spec:
      containers:
        - name: redis
          image: redis:7-alpine
          ports: [{containerPort: 6379}]
          readinessProbe: {exec: {command: [redis-cli, ping]}, periodSeconds: 2}
---
apiVersion: v1
kind: Service
metadata: {name: redis-master}
spec:
  selector: {app: redis}
  ports: [{port: 6379}]
EOF
kubectl -n "$NS" rollout status deploy/redis-master --timeout=120s

helm install "$RELEASE" "$CHART" -n "$NS" --wait --timeout 3m \
  --set image.repository=rategate --set image.tag=e2e --set image.pullPolicy=Never \
  --set replicaCount=2 \
  --set auth.apiKey=e2e-key --set auth.adminApiKey=e2e-admin \
  --set config.server.config_poll_interval=2s

kubectl -n "$NS" port-forward "svc/$RELEASE-rategate" 18080:80 >/dev/null 2>&1 &
PF=$!
trap 'kill $PF 2>/dev/null || true' EXIT
for _ in $(seq 1 30); do curl -sf localhost:18080/readyz >/dev/null && break; sleep 1; done

check() { # policy -> HTTP status (000 when unreachable)
  curl -s -o /dev/null -w '%{http_code}' -X POST localhost:18080/v1/check \
    -H 'content-type: application/json' -H 'x-api-key: e2e-key' \
    -d "{\"key\":\"e2e-$RANDOM\",\"limit_name\":\"$1\"}"
}

expect() { # description, want, got
  if [ "$2" != "$3" ]; then echo "FAIL: $1: want $2, got $3" >&2; exit 1; fi
  echo "ok: $1"
}

expect "named policy is served" 200 "$(check default)"
expect "inline policies are rejected by default" 400 "$(curl -s -o /dev/null -w '%{http_code}' -X POST localhost:18080/v1/check \
  -H 'content-type: application/json' -H 'x-api-key: e2e-key' -d '{"key":"x","limit":1000000,"refill_per_second":1000}')"
expect "a missing API key is rejected" 401 "$(curl -s -o /dev/null -w '%{http_code}' -X POST localhost:18080/v1/check \
  -H 'content-type: application/json' -d '{"key":"x","limit_name":"default"}')"
expect "an unknown policy is rejected" 400 "$(check burst)"

PODS_BEFORE=$(kubectl -n "$NS" get pods -l app.kubernetes.io/instance=$RELEASE -o jsonpath='{.items[*].metadata.uid}')

# Add a policy. Only `policies` changes, so the Deployment must not roll; the
# kubelet syncs the ConfigMap volume (up to ~1 minute) and polling applies it.
helm upgrade "$RELEASE" "$CHART" -n "$NS" --reuse-values --wait \
  --set-json 'config.policies=[{"name":"default","algorithm":"tokenbucket","limit":100,"refill_per_second":10},{"name":"burst","algorithm":"slidingwindow","limit":5,"window":"10s"}]'

for i in $(seq 1 120); do
  [ "$(check burst)" = 200 ] && break
  [ "$i" = 120 ] && { echo "FAIL: new policy not applied within 120s" >&2; exit 1; }
  sleep 1
done
echo "ok: policy added by helm upgrade is live after ${i}s"

PODS_AFTER=$(kubectl -n "$NS" get pods -l app.kubernetes.io/instance=$RELEASE -o jsonpath='{.items[*].metadata.uid}')
expect "no pod was restarted for a policy change" "$PODS_BEFORE" "$PODS_AFTER"

# --- Shared policy store: admin API changes must reach every replica. -----
# Switching policy_store rolls the Deployment (it is not a policy edit).
helm upgrade "$RELEASE" "$CHART" -n "$NS" --reuse-values --wait --timeout 3m \
  --set config.policy_store.backend=redis
kubectl -n "$NS" rollout status "deploy/$RELEASE-rategate" --timeout=180s
kill $PF 2>/dev/null || true
kubectl -n "$NS" port-forward "svc/$RELEASE-rategate" 18080:80 >/dev/null 2>&1 &
PF=$!
for _ in $(seq 1 30); do curl -sf localhost:18080/readyz >/dev/null && break; sleep 1; done

status=$(curl -s -o /dev/null -w '%{http_code}' -X POST localhost:18080/v1/admin/policies \
  -H 'content-type: application/json' -H 'x-api-key: e2e-admin' \
  -d '{"name":"from-api","algorithm":"tokenbucket","limit":50,"refill_per_second":5}')
expect "policy created through the admin API" 201 "$status"

# Ask every pod directly, not the Service: each one must serve the policy.
# Pods of the previous ReplicaSet may still be terminating; skip them.
live_pods() {
  kubectl -n "$NS" get pods -l app.kubernetes.io/instance=$RELEASE \
    -o go-template='{{range .items}}{{if not .metadata.deletionTimestamp}}{{.metadata.name}} {{end}}{{end}}'
}
port=18100
for pod in $(live_pods); do
  port=$((port + 1))
  kubectl -n "$NS" port-forward "pod/$pod" "$port:8080" >/dev/null 2>&1 &
  ppf=$!
  for _ in $(seq 1 20); do curl -sf "localhost:$port/readyz" >/dev/null && break; sleep 0.5; done
  got=000
  for _ in $(seq 1 20); do
    got=$(curl -s -o /dev/null -w '%{http_code}' -X POST "localhost:$port/v1/check" \
      -H 'content-type: application/json' -H 'x-api-key: e2e-key' \
      -d '{"key":"per-pod","limit_name":"from-api"}' || true)
    [ "$got" = 200 ] && break
    sleep 0.5
  done
  kill $ppf 2>/dev/null || true
  expect "pod $pod serves the policy created on another pod" 200 "$got"
done

echo "helm e2e passed"
