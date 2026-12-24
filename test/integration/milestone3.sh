#!/usr/bin/env bash
#
# Milestone 3 proof: admission policies with positive and negative cases, a
# fail-closed backstop webhook for when the main policy webhook fails open, and
# the fidelity registry with its lint and calibration hashes.
#
# Positive:
#   - the offline differential: one rule set, three translations (the Go
#     reference, the compiled rego under gator, the compiled Kyverno policy
#     under the Kyverno CLI), all driven through one value grid
#   - a bed comes up with the policy layer: Gatekeeper, a
#     ValidatingAdmissionPolicy, and the fail-closed backstop webhook
#   - every grid case, driven through the API server, matches the reference
#   - the declarative Chainsaw suite passes
#   - the backstop refuses a forbidden workload when the main policy webhook is
#     down, and admits a compliant one
#   - the registry's schema, lint and calibration hashes agree with the bed
# Negative controls (each must turn the check RED):
#   - the backstop with no backend refuses even a COMPLIANT workload, so
#     `policy verify` must fail while that is true
#   - with the main webhook down and the backstop failing open, a forbidden
#     workload is ADMITTED: the fail-open is observed, not assumed
#   - the registry lint fails when a recorded calibration value no longer matches
#     the bed it was calibrated against
#
# Requires: docker, kind, kubectl, helm, go. Slow: creates a cluster and installs
# the policy engine.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
# The pinned testers are cached outside the run's state directory, so a repeat run
# does not download them again and CI can cache one directory.
export CAREENAGE_TOOLS="${CAREENAGE_TOOLS:-$HOME/.careenage/tools}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
BED=configs/policy-bed.yaml
NAME=bed3
NS=careenage-system
WNS=careenage-workloads
GRID="$(mktemp -d)/grid"
fail=0

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT

ok()  { echo "  ok: $1"; }
bad() { echo "  FAIL: $1" >&2; fail=1; }

kc() { ./careenage kubectl --config "$ORG" --name "$NAME" -- "$@"; }

# probe FILE: apply with a server-side dry-run, which runs the whole admission
# chain without persisting anything. OUT holds the API server's own account.
OUT=""
probe() {
  if OUT=$(kc apply --dry-run=server -n "$WNS" -f "$1" 2>&1); then return 0; else return 1; fi
}

expect_admitted() { # FILE LABEL
  if probe "$1"; then ok "$2: admitted"; else bad "$2: expected admitted, got: $(one_line "$OUT")"; fi
}

expect_denied_by() { # FILE LABEL ENGINE
  if probe "$1"; then
    bad "$2: expected a denial naming $3, but it was admitted"
  elif grep -q -- "$3" <<<"$OUT"; then
    ok "$2: denied by $3"
  else
    bad "$2: denied, but not by $3: $(one_line "$OUT")"
  fi
}

# wait_for_admission FILE LABEL SECONDS: poll until the API server admits the
# object. A fail-open state is a fact about the live system, so it is observed
# rather than assumed: the wait is bounded and its absence is a failure.
wait_for_admission() { # FILE LABEL SECONDS
  local i
  for i in $(seq 1 "$3"); do
    if probe "$1"; then ok "$2: admitted after ${i}s"; return 0; fi
    sleep 1
  done
  bad "$2: never admitted within $3s, so the state was not reached: $(one_line "$OUT")"
  return 1
}

wait_for_denial_by() { # FILE ENGINE LABEL SECONDS
  local i
  for i in $(seq 1 "$4"); do
    if probe "$1"; then sleep 1; continue; fi
    if grep -q -- "$3" <<<"$OUT"; then ok "$2: denied by $3 after ${i}s"; return 0; fi
    sleep 1
  done
  bad "$2: never denied by $3 within $4s: $(one_line "$OUT")"
  return 1
}

scale_deploy() { # DEPLOYMENT REPLICAS
  kc scale "deployment/$1" -n "$NS" --replicas="$2" >/dev/null
}

wait_deploy_ready() { # DEPLOYMENT SECONDS
  local i n
  for i in $(seq 1 "$2"); do
    n=$(kc get "deployment/$1" -n "$NS" -o jsonpath='{.status.readyReplicas}' 2>/dev/null || true)
    [ "$n" = "1" ] && return 0
    sleep 2
  done
  return 1
}

set_backstop_failure_policy() { # Fail|Ignore
  kc patch validatingwebhookconfiguration careenage-backstop -n "$NS" --type=json \
    -p "[{\"op\":\"replace\",\"path\":\"/webhooks/0/failurePolicy\",\"value\":\"$1\"}]" >/dev/null
}

one_line() { tr '\n' ' ' <<<"$1" | cut -c1-300; }

# --- 1. the offline differential -------------------------------------------

echo "== build =="
go build -o careenage ./cmd/careenage

echo "== install the pinned testers (each verified against its SHA-256 pin) =="
./careenage tools install

echo "== offline: one rule set, three translations, one value grid =="
if ./careenage policy test --config "$ORG"; then
  ok "the reference, the rego and the Kyverno policy all agree with the grid"
else
  bad "an offline translation disagreed with the grid"
fi

# --- 2. the bed -------------------------------------------------------------

echo "== bed up with the policy layer (vap + gatekeeper + backstop) =="
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME"

echo "== read back what the cluster actually installed =="
gk_policy=$(kc get validatingwebhookconfiguration gatekeeper-validating-webhook-configuration \
  -o jsonpath='{.webhooks[?(@.name=="validation.gatekeeper.sh")].failurePolicy}')
if [ "$gk_policy" = "Ignore" ]; then
  ok "the main policy webhook fails open (failurePolicy=Ignore), read from the cluster"
else
  bad "gatekeeper's validation webhook failurePolicy is '$gk_policy', expected Ignore"
fi
bs_policy=$(kc get validatingwebhookconfiguration careenage-backstop -o jsonpath='{.webhooks[0].failurePolicy}')
if [ "$bs_policy" = "Fail" ]; then
  ok "the backstop fails closed (failurePolicy=Fail), read from the cluster"
else
  bad "the backstop failurePolicy is '$bs_policy', expected Fail"
fi
warnings=$(kc get validatingadmissionpolicy careenage-workload-hardening -o jsonpath='{.status.typeChecking.expressionWarnings}')
if [ -z "$warnings" ]; then
  ok "the ValidatingAdmissionPolicy compiled with no expression warnings"
else
  bad "the ValidatingAdmissionPolicy reports expression warnings: $warnings"
fi
for obj in constrainttemplate/careenageimageprovenance constrainttemplate/careenageworkloadhardening \
           careenageimageprovenance/careenage-image-provenance careenageworkloadhardening/careenage-workload-hardening \
           validatingadmissionpolicybinding/careenage-workload-hardening; do
  if kc get "$obj" >/dev/null 2>&1; then ok "installed: $obj"; else bad "missing: $obj"; fi
done

# --- 3. the fidelity registry ----------------------------------------------

echo "== the fidelity registry: schema, lint and calibration hashes =="
if ./careenage registry lint --name "$NAME"; then
  ok "the registry satisfies its schema and every recorded hash matches the bed"
else
  bad "the registry lint failed against a healthy bed"
fi
# Negative control: a calibration value that no longer matches the bed must fail
# the lint, or a stale claim would keep reading as verified.
TAMPERED="$(mktemp -d)/registry.yaml"
sed 's/kubernetes_minor: "1.37"/kubernetes_minor: "9.99"/' fidelity/registry.yaml > "$TAMPERED"
if ./careenage registry lint --name "$NAME" --registry "$TAMPERED" >/dev/null 2>&1; then
  bad "the registry lint passed with a tampered calibration value"
else
  ok "the registry lint went red on a tampered calibration value (negative control)"
fi

# --- 4. the grid through the API server -------------------------------------

echo "== the value grid, driven through the API server =="
./careenage policy grid --dir "$GRID" >/dev/null
if ./careenage policy verify --config "$ORG" --name "$NAME"; then
  ok "every grid case matched the reference and the Chainsaw suite passed"
else
  bad "policy verify failed against a healthy bed"
fi

# --- 5. fail closed: no backend, failurePolicy Fail -------------------------

echo "== fail closed: the backstop's backend is gone, failurePolicy is Fail =="
scale_deploy careenage-backstop 0
# A registered fail-closed webhook with no backend refuses every matching write,
# including a compliant one. That is the property, and it is also the negative
# control for `policy verify`: with the layer broken, the check must go red.
if wait_for_denial_by "$GRID/clean-pod.yaml" "a compliant pod with no backstop backend" 'failed calling webhook "backstop.' 90; then
  :
else
  bad "a compliant pod was not refused by the unreachable fail-closed webhook"
fi
if ./careenage policy verify --config "$ORG" --name "$NAME" >/dev/null 2>&1; then
  bad "policy verify passed while the fail-closed backstop had no backend: the check cannot fail"
else
  ok "policy verify went red while the layer was broken (negative control)"
fi

# --- 6. fail open: the main webhook down, the backstop failing open ---------

echo "== fail open: the main policy webhook is down, the backstop fails open =="
set_backstop_failure_policy Ignore
scale_deploy gatekeeper-controller-manager 0
wait_for_admission "$GRID/image-from-public-registry.yaml" \
  "a forbidden workload is ADMITTED when nothing enforces the rule (the fail-open)" 120
expect_admitted "$GRID/clean-pod.yaml" "a compliant pod while both webhooks fail open"
expect_denied_by "$GRID/privileged-container.yaml" \
  "the in-process ValidatingAdmissionPolicy still denies (it cannot fail open)" "ValidatingAdmissionPolicy"

# --- 7. the backstop closes the hole ---------------------------------------

echo "== the backstop closes the hole the main webhook's fail-open opened =="
set_backstop_failure_policy Fail
scale_deploy careenage-backstop 1
if wait_deploy_ready careenage-backstop 120; then
  ok "the backstop is serving again"
else
  bad "the backstop did not become ready"
fi
wait_for_denial_by "$GRID/image-from-public-registry.yaml" \
  "the backstop denies the forbidden workload with gatekeeper still down" 'webhook "backstop.' 120
expect_admitted "$GRID/clean-pod.yaml" "a compliant pod with the backstop back and gatekeeper down"

# --- 8. the main webhook enforces while it is up ---------------------------

echo "== the main policy webhook enforces while it is up =="
scale_deploy gatekeeper-controller-manager 1
if wait_deploy_ready gatekeeper-controller-manager 120; then
  ok "gatekeeper is serving again"
else
  bad "gatekeeper did not become ready"
fi
set_backstop_failure_policy Ignore
scale_deploy careenage-backstop 0
wait_for_denial_by "$GRID/image-from-public-registry.yaml" \
  "gatekeeper denies the forbidden workload while the backstop is out of the way" "validation.gatekeeper.sh" 120

# --- 9. restore and re-verify ----------------------------------------------

echo "== restore the layer and verify again =="
set_backstop_failure_policy Fail
scale_deploy careenage-backstop 1
if wait_deploy_ready careenage-backstop 120; then
  ok "the backstop is serving again"
else
  bad "the backstop did not become ready"
fi
if ./careenage policy verify --config "$ORG" --name "$NAME"; then
  ok "every grid case matched again after the scenario"
else
  bad "policy verify failed after restoring the layer"
fi

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 3 PROOF: RED"
  exit 1
fi
echo "MILESTONE 3 PROOF: GREEN"
