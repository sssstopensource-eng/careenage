#!/usr/bin/env bash
#
# Milestone 6 proof: KWOK topology.
#
# A mixed kind + KWOK bed reproduces a DECLARED node topology - real nodes for
# the zones they must really serve, simulated (KWOK) nodes for the rest - and a
# rollout that depends on that topology passes only WITH it and fails without it.
#
# Positive:
#   - the bed brings up the declared topology: the declared node count, each
#     simulated node Ready and in its declared zone, and the run identity
#     carrying exactly that node set (so the guard agrees with reality)
#   - a rollout spread one pod per zone completes, and at least one pod lands on
#     a simulated node
# Negative control (the milestone):
#   - the SAME rollout on a bed without the simulated nodes cannot place its
#     last replica (DoNotSchedule across zones), so the check is red (exit 1)
#
# Requires: docker, kind, kubectl, helm, go, jq, ruby. Slow: brings up two beds.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
export CAREENAGE_TOOLS="${CAREENAGE_TOOLS:-$HOME/.careenage/tools}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
NAME_KWOK=bed6
NAME_FLAT=bed6flat
work="$(mktemp -d)"
fail=0

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME_KWOK" >/dev/null 2>&1 || true
  ./careenage bed down --config "$ORG" --name "$NAME_FLAT" >/dev/null 2>&1 || true
}
trap cleanup EXIT

expect_exit() {
  local want="$1" label="$2"; shift 2; shift # drop the "-->"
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

echo "== fixture: a throwaway infra repo whose to-ref scales the rollout past two zones =="
INFRA="$work/infra"
mkdir -p "$INFRA"
cp -R test/replay/topology/. "$INFRA/"
git -C "$INFRA" init -q -b trunk
git -C "$INFRA" config user.email ci@example.com
git -C "$INFRA" config user.name ci
commit() { git -C "$INFRA" add -A && git -C "$INFRA" commit -q -m "$1"; }
set_replicas_to() {
  ruby -ryaml -e '
    p = ARGV[0]; d = YAML.load_file(p); d["replicasTo"] = ARGV[1].to_i; File.write(p, YAML.dump(d))
  ' "$INFRA/replay/topology.yaml" "$1"
}

# from-ref: the deployed revision, two replicas (fits any bed).
set_replicas_to 2
commit "from: two replicas"
FROM="$(git -C "$INFRA" rev-parse HEAD)"

# to-ref: scale to three, one per zone - which needs a third zone.
set_replicas_to 3
commit "to: three replicas, one per zone"
TO="$(git -C "$INFRA" rev-parse HEAD)"

# A flat bed: the SAME topology, minus the simulated node. It has two zones.
FLAT="$work/flat-bed.yaml"
cat > "$FLAT" <<'YAML'
name: kwok-flat
kubernetes:
  minor: "1.37"
nodes:
  - role: control-plane
    count: 1
  - role: worker
    count: 2
    zones: [a, b]
registries:
  mirror: false
emulator:
  image: floci/floci:latest
  iam:
    users: []
addons: []
YAML

echo "== positive: the KWOK bed brings up the declared topology =="
./careenage bed up --config "$ORG" --bed configs/kwok-bed.yaml --name "$NAME_KWOK"

# Read the topology back from the LIVE cluster, not from the spec.
nodes_json="$(./careenage kubectl --config "$ORG" --name "$NAME_KWOK" -- get nodes -o json)"
count="$(echo "$nodes_json" | jq '.items | length')"
simulated="$(echo "$nodes_json" | jq '[.items[] | select(.metadata.labels["careenage.io/node-type"]=="kwok")] | length')"
sim_ready="$(echo "$nodes_json" | jq -r '[.items[] | select(.metadata.labels["careenage.io/node-type"]=="kwok") | .status.conditions[] | select(.type=="Ready") | .status] | unique | join(",")')"
sim_zone="$(echo "$nodes_json" | jq -r '[.items[] | select(.metadata.labels["careenage.io/node-type"]=="kwok") | .metadata.labels["topology.kubernetes.io/zone"]] | join(",")')"
zones="$(echo "$nodes_json" | jq -r '[.items[] | .metadata.labels["topology.kubernetes.io/zone"] | select(. != null)] | sort | join(",")')"

check_eq() { # actual expected label
  if [ "$1" = "$2" ]; then echo "  ok: $3 ($1)"; else echo "  FAIL: $3 (got $1, want $2)" >&2; fail=1; fi
}
check_eq "$count" "4" "the bed reproduces the declared 4-node topology"
check_eq "$simulated" "1" "one node is simulated (KWOK)"
check_eq "$sim_ready" "True" "the simulated node is Ready"
check_eq "$sim_zone" "c" "the simulated node is in its declared zone"
check_eq "$zones" "a,b,c" "the declared zones are present"

echo "== positive: the run identity carries the simulated node too =="
expect_exit 0 "the guard verifies against the full node set" -- \
  ./careenage verify --config "$ORG" --name "$NAME_KWOK"

echo "== positive: the enlarged registry still satisfies its schema and lint =="
expect_exit 0 "the registry validates (schema and lint)" -- \
  ./careenage registry lint

echo "== positive: a rollout that depends on the topology completes =="
expect_exit 0 "topology rollout spread one pod per zone, reaching a simulated node" -- \
  ./careenage replay run --config "$ORG" --name "$NAME_KWOK" --infra "$INFRA" \
  --from "$FROM" --to "$TO" --replay topology --interval 2s --settle 8s --timeout 4m

echo "== tear down the KWOK bed =="
./careenage bed down --config "$ORG" --name "$NAME_KWOK"

echo "== negative control: the same rollout without the topology is red =="
./careenage bed up --config "$ORG" --bed "$FLAT" --name "$NAME_FLAT"
expect_exit 1 "the rollout cannot complete without the declared topology" -- \
  ./careenage replay run --config "$ORG" --name "$NAME_FLAT" --infra "$INFRA" \
  --from "$FROM" --to "$TO" --replay topology --interval 2s --settle 8s --timeout 4m

echo "== tear down the flat bed =="
./careenage bed down --config "$ORG" --name "$NAME_FLAT"

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 6 PROOF: RED"
  exit 1
fi
echo "MILESTONE 6 PROOF: GREEN"
