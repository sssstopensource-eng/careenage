#!/usr/bin/env bash
#
# Milestone 1 proof: a guarded bed, and a refusal when the tool is pointed at a
# different cluster.
#
# Positive: a bed comes up (kind + floci, IAM enforcement on) and `verify`
# passes (exit 0).
# Negative control: the same local identity, but the tool is pointed at a second
# kind cluster that does not carry the run ID. `verify` must refuse with exit 4,
# and a refusal must never be counted as proof.
#
# Requires: docker, kind, go. Expensive: creates two kind clusters.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export DRYDOCK_HOME="${DRYDOCK_HOME:-$(mktemp -d)/drydock-home}"
export PATH="$REPO:$PATH"
unset KUBECONFIG || true

BED=bed1
FOREIGN=foreign-bed
fail=0

cleanup() {
  kind delete cluster --name "$FOREIGN" >/dev/null 2>&1 || true
  ./drydock bed down --config configs/example-org.yaml --name "$BED" >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "== build =="
go build -o drydock ./cmd/drydock

echo "== positive: bed up =="
./drydock bed up --config configs/example-org.yaml --name "$BED" --workers 1

echo "== positive: verify (expect 0) =="
set +e
./drydock verify --config configs/example-org.yaml --name "$BED"
rc=$?
set -e
if [ "$rc" -ne 0 ]; then
  echo "FAIL: verify returned $rc, expected 0" >&2
  fail=1
fi

echo "== negative control: point the identity at a foreign cluster =="
foreign_kc="$(mktemp)"
# --kubeconfig keeps this off the shared ~/.kube/config.
kind create cluster --name "$FOREIGN" --kubeconfig "$foreign_kc" >/dev/null

# Replace the bed's kubeconfig with the foreign cluster's, keeping the bed's
# local identity. The run ID will not match.
cp "$foreign_kc" "$DRYDOCK_HOME/kubeconfigs/$BED.kubeconfig"

set +e
./drydock verify --config configs/example-org.yaml --name "$BED"
rc=$?
set -e
if [ "$rc" -ne 4 ]; then
  echo "FAIL: expected refusal (4) against the foreign cluster, got $rc" >&2
  fail=1
else
  echo "OK: refused with exit 4 as required"
fi

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 1 PROOF: RED"
  exit 1
fi
echo "MILESTONE 1 PROOF: GREEN"
