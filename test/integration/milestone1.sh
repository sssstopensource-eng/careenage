#!/usr/bin/env bash
#
# Milestone 1 proof: a declarative bed comes up, the guards hold, and the tool
# refuses when pointed at a different cluster.
#
# Positive:
#   - a declarative bed comes up (kind + floci, IAM enforcement on)
#   - `verify` passes (exit 0)
#   - a read through the guarded kubectl path works (exit 0)
#   - a write into the run-owned namespace is allowed (exit 0)
# Negative controls (each must be REFUSED, exit 4):
#   - a write into a foreign namespace (ownership)
#   - a delete (verb allowlist)
#   - a caller-supplied --context (target refusal)
#   - the tool pointed at a different cluster (run identity)
#
# Requires: docker, kind, kubectl, go. Expensive: creates two kind clusters.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
NAME=bed1
FOREIGN=foreign-bed
fail=0

cleanup() {
  kind delete cluster --name "$FOREIGN" >/dev/null 2>&1 || true
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
  docker rm -f "${NAME}-registry" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# expect_exit WANT LABEL -- cmd...
expect_exit() {
  local want="$1" label="$2"; shift 2; shift # drop the "--"
  local rc=0
  "$@" >/tmp/careenage-out 2>&1 || rc=$?
  if [ "$rc" -eq "$want" ]; then
    echo "  ok: $label (exit $rc)"
  else
    echo "  FAIL: $label (exit $rc, wanted $want)" >&2
    sed 's/^/    /' /tmp/careenage-out >&2
    fail=1
  fi
}

echo "== build =="
go build -o careenage ./cmd/careenage

echo "== positive: declarative bed up =="
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME"

echo "== positive: guards allow what they should =="
expect_exit 0 "verify run identity" -- ./careenage verify --config "$ORG" --name "$NAME"
expect_exit 0 "read (get nodes)" -- ./careenage kubectl --config "$ORG" --name "$NAME" -- get nodes

CM="$(mktemp)"
cat >"$CM" <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: guard-probe
data:
  hello: world
YAML
expect_exit 0 "write into run-owned namespace" -- \
  ./careenage kubectl --config "$ORG" --name "$NAME" -- apply -n careenage-system -f "$CM"

echo "== negative controls: guards must refuse (exit 4) =="
expect_exit 4 "write into foreign namespace" -- \
  ./careenage kubectl --config "$ORG" --name "$NAME" -- apply -n kube-system -f "$CM"
expect_exit 4 "delete (verb allowlist)" -- \
  ./careenage kubectl --config "$ORG" --name "$NAME" -- delete configmap guard-probe -n careenage-system
expect_exit 4 "caller-supplied --context" -- \
  ./careenage kubectl --config "$ORG" --name "$NAME" -- get nodes --context kind-somewhere-else

echo "== negative control: point the identity at a foreign cluster =="
foreign_kc="$(mktemp)"
# --kubeconfig keeps this off the shared ~/.kube/config.
kind create cluster --name "$FOREIGN" --kubeconfig "$foreign_kc" >/dev/null
# Replace the bed's kubeconfig with the foreign cluster's, keeping the bed's
# local identity. The run ID will not match.
cp "$foreign_kc" "$CAREENAGE_HOME/kubeconfigs/$NAME.kubeconfig"
expect_exit 4 "verify against foreign cluster" -- ./careenage verify --config "$ORG" --name "$NAME"

# The same repointed kubeconfig must also be refused by the guarded path itself,
# not only by the explicit `verify` step, and for READS as well as writes: the
# guard re-asserts the run identity before every command it issues, so a read of
# a cluster that is not this run's is a refusal, not a silent read.
expect_exit 4 "read through a repointed kubeconfig" -- \
  ./careenage kubectl --config "$ORG" --name "$NAME" -- get nodes

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 1 PROOF: RED"
  exit 1
fi
echo "MILESTONE 1 PROOF: GREEN"
