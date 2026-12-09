#!/usr/bin/env bash
# Hermetic run of the Go integration suite (`-tags=integration`): brings up its
# own etcd clusters from docker-compose.yml under a unique compose project on
# free loopback ports, runs every Integration test against them, and tears
# everything down — also on failure or Ctrl+C.
#
#   make test-integration            # this script, when no endpoint is given
#   test/e2e/integration.sh -run 'Budget|Corner'   # extra `go test` flags
#   EW_KEEP=1 test/e2e/integration.sh              # leave the clusters up
#
# Two passes:
#   1. default limits — etcd-v3 (also its /metrics for the RPC budgets),
#      etcd-v2 for the v2 cases, and etcd-auth set up with a user scoped to
#      the /app/ prefix and one that may read only the key /cfg/k;
#   2. etcd-limits (16 ops / 64 KiB per request): the same model suite must
#      still pass with the batches shrunk. The RPC budgets are skipped there:
#      they are sized for the default limits.
#
# Needs: docker compose v2, go, python3.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
cd "$HERE"

for tool in docker go python3; do
  command -v "$tool" >/dev/null || { echo "integration: $tool is required" >&2; exit 2; }
done
docker compose version >/dev/null 2>&1 || { echo "integration: docker compose v2 is required" >&2; exit 2; }

export COMPOSE_PROJECT_NAME="ew-it-$$"
export COMPOSE_PROFILES=integration
SERVICES=(etcd-v3 etcd-v2 etcd-auth etcd-limits)

read -r EW_V3_PORT EW_V2_PORT EW_AUTH_PORT EW_LIMITS_PORT < <(python3 - <<'EOF'
import socket
socks = [socket.socket() for _ in range(4)]
for s in socks:
    s.bind(("127.0.0.1", 0))
print(*[s.getsockname()[1] for s in socks])
for s in socks:
    s.close()
EOF
)
export EW_V3_PORT EW_V2_PORT EW_AUTH_PORT EW_LIMITS_PORT

cleanup() {
  local rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "integration: failed (exit $rc) — cluster state and recent etcd logs follow"
    docker compose ps -a 2>&1 || true
    docker compose logs --no-color --tail=60 "${SERVICES[@]}" 2>&1 \
      | grep -E '"level":"(warn|error|fatal|panic)"|OOM|Killed' | tail -40 || true
  fi
  if [ -z "${EW_KEEP:-}" ]; then
    docker compose down -v --remove-orphans >/dev/null 2>&1 || true
  else
    echo "integration: EW_KEEP set — project $COMPOSE_PROJECT_NAME left up"
  fi
  exit $rc
}
trap cleanup EXIT INT TERM

echo "integration: project $COMPOSE_PROJECT_NAME  v3:$EW_V3_PORT v2:$EW_V2_PORT auth:$EW_AUTH_PORT limits:$EW_LIMITS_PORT"
docker compose up -d --wait --quiet-pull "${SERVICES[@]}" >/dev/null

# Scoped users on the auth cluster. The keys the one-key user reads are
# written before auth is enabled, while no credentials are needed.
actl() { docker compose exec -T etcd-auth etcdctl "$@" >/dev/null; }
actl put /cfg/k secret
actl put /cfg/k/child c
actl user add root --new-user-password=rootpw
actl role add app
actl role grant-permission app readwrite /app/ --prefix=true
actl user add appuser --new-user-password=apppw
actl user grant-role appuser app
actl role add onekey
actl role grant-permission onekey read /cfg/k
actl user add one --new-user-password=onepw
actl user grant-role one onekey
actl auth enable

cd "$ROOT"
echo "integration: pass 1 — default limits"
ETCD_WALKER_TEST_ENDPOINT="127.0.0.1:$EW_V3_PORT" \
ETCD_WALKER_TEST_V2_ENDPOINT="127.0.0.1:$EW_V2_PORT" \
ETCD_WALKER_TEST_SCOPED_ENDPOINT="127.0.0.1:$EW_AUTH_PORT" \
ETCD_WALKER_TEST_SCOPED_USER=appuser ETCD_WALKER_TEST_SCOPED_PASSWORD=apppw \
ETCD_WALKER_TEST_ONEKEY_USER=one ETCD_WALKER_TEST_ONEKEY_PASSWORD=onepw \
  go test ./... -tags=integration -run Integration -count=1 -timeout 20m "$@"

echo "integration: pass 2 — etcd-limits (16 ops / 64 KiB per request)"
ETCD_WALKER_TEST_ENDPOINT="127.0.0.1:$EW_LIMITS_PORT" \
  go test ./pkg/model -tags=integration -run Integration -skip RPCBudget -count=1 -timeout 20m "$@"
