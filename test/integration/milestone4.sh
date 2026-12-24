#!/usr/bin/env bash
#
# Milestone 4 proof: CRD snapshots read read-only from a real context (a second
# kind cluster stands in), a drift check that gates the suite, an enforced
# allowlist, and controller fingerprinting.
#
# Positive:
#   - a manifest is captured from a stand-in context through the allowlist (exit 0)
#   - the manifest is schema-valid and every controller's fingerprint equals its
#     CRD's schema hash
#   - the bed matches the manifest: drift is green (exit 0)
#   - an allowlisted difference turns a red drift green (exit 0)
# Negative controls (each must fail):
#   - capturing a context NOT on readOnlyContexts is REFUSED (exit 4)
#   - a changed CRD schema in the manifest is drift (exit 1)
#   - a CRD listed in the manifest but absent from the bed is drift (exit 1)
#   - an allowlist entry with no reason is refused at load (exit 1)
#
# Requires: docker, kind, kubectl, jq, ruby, go. Expensive: two kind clusters.
# (jq handles the JSON CRD copy; ruby handles the manifest, which is YAML.)
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
NAME=bed4
STANDIN=m4-standin

work="$(mktemp -d)"
KC_STANDIN="$work/standin.kubeconfig"
ORG_STANDIN="$work/org-standin.yaml"
MANIFEST="$work/manifest.yaml"
BED_KUBECONFIG="$CAREENAGE_HOME/kubeconfigs/$NAME.kubeconfig"
fail=0

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
  kind delete cluster --name "$STANDIN" >/dev/null 2>&1 || true
  docker rm -f "${NAME}-registry" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# expect_exit WANT LABEL -- cmd...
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

echo "== bed up (kind + floci + ACK + kro) =="
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME"

echo "== stand-in cluster: the 'real environment' the snapshot is read from =="
# The stand-in must serve the same Kubernetes minor as the bed: the manifest
# records the minor and drift compares it. So pin its node image from the LIVE
# bed. The bed's nodes come from the kind LIBRARY's default image
# (internal/substrate uses kind's own defaults.Image), while a bare `kind create`
# picks the default of whichever kind BINARY is on PATH - two installations of the
# same tool. On a CI runner they were a minor apart, so the captured manifest said
# 1.35 against a 1.37 bed and this proof went red for a reason that had nothing to
# do with drift.
BED_K8S="$(./careenage kubectl --config "$ORG" --name "$NAME" -- get node -o jsonpath='{.items[0].status.nodeInfo.kubeletVersion}')"
if [ -z "$BED_K8S" ]; then
  echo "  FAIL: could not read the bed's Kubernetes version, so the stand-in cannot be pinned to it" >&2
  fail=1
fi
kind create cluster --name "$STANDIN" --kubeconfig "$KC_STANDIN" \
  --image "kindest/node:${BED_K8S}" >/dev/null 2>&1

# An org config whose ONLY read-only context is the stand-in. Everything else is
# the shipped example, so the allowlist is what admits the capture and nothing else.
sed "s/^  - acme-staging-admin$/  - kind-$STANDIN/" "$ORG" > "$ORG_STANDIN"
if ! grep -q "kind-$STANDIN" "$ORG_STANDIN"; then
  echo "  FAIL: could not write the stand-in org config" >&2; fail=1
fi

echo "== negative control: a context NOT on the allowlist is refused =="
expect_exit 4 "capture refuses a non-allowlisted context" -- \
  ./careenage snapshot capture --config "$ORG_STANDIN" --context kind-not-allowed \
  --kubeconfig "$KC_STANDIN" --out "$work/discard.yaml"

echo "== mirror the bed's CRD surface into the stand-in =="
# The stand-in stands in for a real environment that serves the SAME CRDs. Copy
# every CRD the bed serves, with server-side fields stripped, so the stand-in's
# schema surface matches the bed's.
kubectl --kubeconfig "$BED_KUBECONFIG" get crd -o json \
  | jq '{apiVersion:"v1", kind:"List", items:[.items[] | del(.metadata.resourceVersion, .metadata.uid, .metadata.creationTimestamp, .metadata.generation, .metadata.managedFields, .status)]}' \
  | kubectl --kubeconfig "$KC_STANDIN" apply -f - >/dev/null
standin_crds="$(kubectl --kubeconfig "$KC_STANDIN" get crd -o name | wc -l | tr -d ' ')"
echo "  stand-in serves $standin_crds CRDs"

echo "== positive: capture a manifest from the stand-in context =="
expect_exit 0 "capture through the allowlist" -- \
  ./careenage snapshot capture --config "$ORG_STANDIN" --context "kind-$STANDIN" \
  --kubeconfig "$KC_STANDIN" --out "$MANIFEST"
manifest_crds="$(ruby -ryaml -e 'puts (YAML.load_file(ARGV[0])["crds"] || []).length' "$MANIFEST" 2>/dev/null || echo 0)"
if [ "$manifest_crds" -gt 0 ]; then
  echo "  ok: manifest written with $manifest_crds CRD entries"
else
  echo "  FAIL: manifest has no CRD entries" >&2; fail=1
fi

echo "== controller fingerprinting: every fingerprint equals its CRD's schema hash =="
if ruby -ryaml -e '
m = YAML.load_file(ARGV[0])
raise "no controllers recorded" if (m["controllers"] || []).empty?
h = (m["crds"] || []).to_h { |c| [c["name"], c["hash"]] }
m["controllers"].each { |c| raise "mismatch for #{c["crd"]}" unless h[c["crd"]] == c["fingerprint"] }
' "$MANIFEST"; then
  echo "  ok: controller fingerprints match their CRD hashes"
else
  echo "  FAIL: a controller fingerprint does not match its CRD hash" >&2; fail=1
fi

echo "== positive: the bed matches the manifest (drift green) =="
expect_exit 0 "drift: bed matches the manifest" -- \
  ./careenage snapshot drift --config "$ORG" --name "$NAME" \
  --manifest "$MANIFEST" --allowlist "$REPO/snapshot/drift-allowlist.yaml"

echo "== negative control: a changed CRD schema is drift (exit 1) =="
TAMPERED="$work/manifest-tampered.yaml"
ruby -ryaml -e '
m = YAML.load_file(ARGV[0])
h = m["crds"][0]["hash"]
m["crds"][0]["hash"] = h[0..-2] + (h[-1] == "0" ? "1" : "0")
File.write(ARGV[1], YAML.dump(m))
' "$MANIFEST" "$TAMPERED"
expect_exit 1 "drift detects a changed CRD schema" -- \
  ./careenage snapshot drift --config "$ORG" --name "$NAME" \
  --manifest "$TAMPERED" --allowlist "$REPO/snapshot/drift-allowlist.yaml"

echo "== negative control: a CRD listed but absent from the bed is drift (exit 1) =="
EXTRA="$work/manifest-extra.yaml"
ruby -ryaml -e '
m = YAML.load_file(ARGV[0])
m["crds"] << {"name" => "ghost.example.com", "versions" => ["v1"], "hash" => "sha256:" + ("a" * 64)}
File.write(ARGV[1], YAML.dump(m))
' "$MANIFEST" "$EXTRA"
expect_exit 1 "drift detects a CRD the bed does not serve" -- \
  ./careenage snapshot drift --config "$ORG" --name "$NAME" \
  --manifest "$EXTRA" --allowlist "$REPO/snapshot/drift-allowlist.yaml"

echo "== positive: an allowlisted difference turns the red drift green =="
ALLOW="$work/allow.yaml"
FIRST_CRD="$(ruby -ryaml -e 'puts YAML.load_file(ARGV[0])["crds"][0]["name"]' "$MANIFEST")"
cat > "$ALLOW" <<YAML
version: 1
allow:
  - crd: $FIRST_CRD
    reason: "known one-release lag between the bed's chart and the environment"
YAML
expect_exit 0 "drift green once the difference is allowlisted" -- \
  ./careenage snapshot drift --config "$ORG" --name "$NAME" \
  --manifest "$TAMPERED" --allowlist "$ALLOW"

echo "== negative control: an allowlist entry with no reason is refused =="
NOREASON="$work/allow-noreason.yaml"
printf 'version: 1\nallow:\n  - crd: %s\n' "$FIRST_CRD" > "$NOREASON"
expect_exit 1 "allowlist entry with no reason is refused" -- \
  ./careenage snapshot drift --config "$ORG" --name "$NAME" \
  --manifest "$MANIFEST" --allowlist "$NOREASON"

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 4 PROOF: RED"
  exit 1
fi
echo "MILESTONE 4 PROOF: GREEN"
