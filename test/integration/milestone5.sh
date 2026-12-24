#!/usr/bin/env bash
#
# Milestone 5 proof: the replay framework.
#
# A platform change is applied from ref A to ref B over the same state, with
# probes running through the apply, and the run reports whether anything broke or
# was recreated - compared by UID, generation and content hash, never
# resourceVersion.
#
# Positive:
#   - a Helm replay across a values-only change (a ConfigMap and a Deployment
#     change, nothing is recreated) is green
# Negative controls (each must fail):
#   - a change that renames the workload removes the old objects, so the replay is
#     red (exit 1): the platform did not survive the change
#   - an unsafe Terraform ref (a remote backend, a cloud provider with no endpoint
#     override) is REFUSED (exit 4) rather than run
#
# Requires: docker, kind, kubectl, helm, git, go. Slow: creates a cluster and
# installs a chart.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
export CAREENAGE_TOOLS="${CAREENAGE_TOOLS:-$HOME/.careenage/tools}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
NAME=bed5
work="$(mktemp -d)"
fail=0

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
  docker rm -f "${NAME}-registry" >/dev/null 2>&1 || true
}
trap cleanup EXIT

expect_exit() {
  local want="$1" label="$2"; shift 2; shift # drop the "--"
  local rc=0
  "$@" >"$work/out" 2>&1 || rc=$?
  if [ "$rc" -eq "$want" ]; then
    echo "  ok: $label (exit $rc)"
  else
    echo "  FAIL: $label (exit $rc, wanted $want)" >&2
    sed 's/^/    /' "$work/out" >&2
    fail=1
  fi
}

echo "== build =="
go build -o careenage ./cmd/careenage

echo "== fixture: a throwaway infra repo with a from-ref, a to-ref and a negative ref =="
INFRA="$work/infra"
mkdir -p "$INFRA"
cp -R test/replay/fixture/. "$INFRA/"
git -C "$INFRA" init -q -b trunk
git -C "$INFRA" config user.email ci@example.com
git -C "$INFRA" config user.name ci
commit() { git -C "$INFRA" add -A && git -C "$INFRA" commit -q -m "$1"; }

commit "from: greeting hello"
FROM="$(git -C "$INFRA" rev-parse HEAD)"

# to-ref: a change that does NOT recreate anything - the ConfigMap's data and the
# Deployment's env change, but every object keeps its name and UID.
cat > "$INFRA/values/current.yaml" <<'YAML'
name: app
replicaCount: 1
greeting: world
image: registry.k8s.io/pause:3.9
YAML
commit "to: greeting world"
TO="$(git -C "$INFRA" rev-parse HEAD)"

# negative ref: renaming the workload removes the old objects, so the platform
# did not survive the change.
cat > "$INFRA/values/current.yaml" <<'YAML'
name: app-v2
replicaCount: 1
greeting: world
image: registry.k8s.io/pause:3.9
YAML
commit "negative: rename the workload"
NEG="$(git -C "$INFRA" rev-parse HEAD)"

# An unsafe Terraform ref, in its own throwaway repo.
TFREPO="$work/tf"
mkdir -p "$TFREPO"
cp -R test/replay/tf-unsafe/. "$TFREPO/"
git -C "$TFREPO" init -q -b trunk
git -C "$TFREPO" config user.email ci@example.com
git -C "$TFREPO" config user.name ci
git -C "$TFREPO" add -A
git -C "$TFREPO" commit -q -m "unsafe terraform"
TFREF="$(git -C "$TFREPO" rev-parse HEAD)"

echo "== bed up =="
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME"

echo "== positive: a Helm replay across a values-only change =="
expect_exit 0 "replay is green across a values-only change" -- \
  ./careenage replay run --config "$ORG" --name "$NAME" --infra "$INFRA" \
  --from "$FROM" --to "$TO" --replay helm --interval 2s --settle 8s --timeout 4m

echo "== negative control: a rename removes the old objects, so the replay is red =="
expect_exit 1 "replay is red when the change recreates/removes objects" -- \
  ./careenage replay run --config "$ORG" --name "$NAME" --infra "$INFRA" \
  --from "$FROM" --to "$NEG" --replay helm --interval 2s --settle 8s --timeout 4m

echo "== negative control: an unsafe Terraform ref is refused =="
expect_exit 4 "an unsafe terraform ref (remote backend + cloud provider) is refused" -- \
  ./careenage replay run --config "$ORG" --name "$NAME" --infra "$TFREPO" \
  --from "$TFREF" --to "$TFREF" --replay terraform

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 5 PROOF: RED"
  exit 1
fi
echo "MILESTONE 5 PROOF: GREEN"
