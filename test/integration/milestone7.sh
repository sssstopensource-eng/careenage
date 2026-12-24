#!/usr/bin/env bash
#
# Milestone 7 proof: the CI adapters and the docs.
#
# The GitHub Action and the GitLab CI component are thin wrappers over the same
# CLI: they declare the same inputs and both invoke one shared body
# (ci/adapter.sh), which is the only place the exit-code contract is enforced. So
# a careenage command means the same thing on either runner.
#
# Positive:
#   - both adapters conform: one shared body, the same inputs, no logic of their own
#   - the shared body runs a real command against a fixture bed and passes the
#     exit code through, writing each platform's own output shape
#   - Transient (3) is retried exactly once; every other code is final
#   - the getting-started path (build, bed up, verify, bed down) completes well
#     inside the fifteen minutes the guide promises
# Negative controls (each must fail or refuse):
#   - an adapter that grew a second step does not conform
#   - an adapter that bypasses the shared body does not conform
#
# Requires: docker, kind, kubectl, go. Creates one small cluster.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"
unset KUBECONFIG || true

ORG=configs/example-org.yaml
NAME=bed7
work="$(mktemp -d)"
fail=0

cleanup() {
  ./careenage bed down --config "$ORG" --name "$NAME" >/dev/null 2>&1 || true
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

# run_adapter <platform> <want-exit> <label> -- ENV=VAL... -- command words...
# It runs the shared body the way a platform would and checks the exit code AND
# the platform's own output file.
run_adapter() {
  local platform="$1" want="$2" label="$3"; shift 3; shift # drop the "--"
  local out=""
  case "$platform" in
    github) out="$work/github-output"; : > "$out" ;;
    gitlab) out="$work/gitlab-dotenv"; : > "$out" ;;
  esac
  local rc=0
  ( cd "$REPO" && env "$@" ) >"$work/adapter-log" 2>&1 || rc=$?
  if [ "$rc" -ne "$want" ]; then
    echo "  FAIL: $label (exit $rc, wanted $want)" >&2
    sed 's/^/    /' "$work/adapter-log" >&2
    fail=1
    return
  fi
  if ! grep -q "^exit_code=$want$" "$out"; then
    echo "  FAIL: $label (the $platform output file has no exit_code=$want)" >&2
    sed 's/^/    /' "$out" >&2
    fail=1
    return
  fi
  echo "  ok: $label (exit $rc, $platform output exit_code=$want)"
}

echo "== build =="
go build -o careenage ./cmd/careenage

echo "== positive: the two adapters conform to one shared body =="
expect_exit 0 "the adapters conform" -- ./careenage ci conform

echo "== negative control: an adapter that grew a second step does not conform =="
mkdir -p "$work/tampered/templates"
cp action.yml "$work/tampered/"
cp templates/careenage.yml "$work/tampered/templates/"
ruby -ryaml -e '
  p = ARGV[0]; d = YAML.load_file(p)
  d["runs"]["steps"] << {"id" => "extra", "shell" => "sh", "run" => "echo done"}
  File.write(p, YAML.dump(d))
' "$work/tampered/action.yml"
expect_exit 1 "a second step is a finding" -- ./careenage ci conform --dir "$work/tampered"

echo "== negative control: an adapter that bypasses the shared body does not conform =="
cp -R "$work/tampered" "$work/bypass"
cp action.yml "$work/bypass/"
ruby -ryaml -e '
  p = ARGV[0]; d = YAML.load_file(p)
  d["runs"]["steps"][0]["run"] = "./careenage ${{ inputs.command }}"
  File.write(p, YAML.dump(d))
' "$work/bypass/action.yml"
expect_exit 1 "a step that calls the CLI directly is a finding" -- ./careenage ci conform --dir "$work/bypass"

echo "== the shared body's exit-code contract, with a stub binary (deterministic) =="
stub="$work/stub.sh"
cat > "$stub" <<'SH'
#!/bin/sh
n=$(cat "$STUB_STATE" 2>/dev/null || echo 0)
n=$((n + 1))
echo "$n" > "$STUB_STATE"
case "$1" in
  transient-then-ok) [ "$n" -eq 1 ] && exit 3 || exit 0 ;;
  refused)           exit 4 ;;
  always-transient)  exit 3 ;;
  *)                 exit 0 ;;
esac
SH
chmod +x "$stub"

# Transient, then success: retried once, so the run passes and the stub ran twice.
rc=0
STUB_STATE="$work/s1" CAREENAGE_BIN="$stub" sh ci/adapter.sh transient-then-ok >/dev/null 2>&1 || rc=$?
if [ "$rc" -eq 0 ] && [ "$(cat "$work/s1")" = "2" ]; then
  echo "  ok: a transient failure is retried once and can pass (exit 0, 2 calls)"
else
  echo "  FAIL: transient retry (exit $rc, $(cat "$work/s1") calls, wanted exit 0 and 2)" >&2
  fail=1
fi

# Refused: NEVER retried, so the stub ran once and the code is passed through.
rc=0
STUB_STATE="$work/s2" CAREENAGE_BIN="$stub" sh ci/adapter.sh refused >/dev/null 2>&1 || rc=$?
if [ "$rc" -eq 4 ] && [ "$(cat "$work/s2")" = "1" ]; then
  echo "  ok: a refusal is passed through and never retried (exit 4, 1 call)"
else
  echo "  FAIL: refusal must not be retried (exit $rc, $(cat "$work/s2") calls)" >&2
  fail=1
fi

# Transient twice: retried once, then given up on - the code is still 3, so CI
# can decide, and it is never a pass.
rc=0
STUB_STATE="$work/s3" CAREENAGE_BIN="$stub" sh ci/adapter.sh always-transient >/dev/null 2>&1 || rc=$?
if [ "$rc" -eq 3 ] && [ "$(cat "$work/s3")" = "2" ]; then
  echo "  ok: a persistent transient is given up on as exit 3 (2 calls)"
else
  echo "  FAIL: persistent transient (exit $rc, $(cat "$work/s3") calls)" >&2
  fail=1
fi

echo "== getting started: build, bed up, verify, bed down =="
bed="$work/ci-bed.yaml"
cat > "$bed" <<'YAML'
name: ci
kubernetes:
  minor: "1.37"
nodes:
  - role: control-plane
    count: 1
    schedulable: true
  - role: worker
    count: 1
emulator:
  image: floci/floci:latest
  iam:
    users: []
addons: []
YAML

started=$(date +%s)
./careenage bed up --config "$ORG" --bed "$bed" --name "$NAME"

echo "== the shared body runs a real command against the fixture bed =="
# GitHub's shape: the code lands in $GITHUB_OUTPUT.
run_adapter github 0 "verify through the adapter (GitHub shape)" -- \
  CAREENAGE_CONFIG="$ORG" CAREENAGE_NAME="$NAME" GITHUB_OUTPUT="$work/github-output" \
  sh ci/adapter.sh verify

# GitLab's shape: the code lands in the dotenv report.
run_adapter gitlab 0 "a guarded read through the adapter (GitLab shape)" -- \
  CAREENAGE_CONFIG="$ORG" CAREENAGE_NAME="$NAME" CI_ADAPTER_DOTENV="$work/gitlab-dotenv" \
  sh ci/adapter.sh kubectl -- get nodes

# A refusal is a refusal through the adapter too, and it is never retried.
run_adapter github 4 "a caller-supplied target is refused, not retried" -- \
  CAREENAGE_CONFIG="$ORG" CAREENAGE_NAME="$NAME" GITHUB_OUTPUT="$work/github-output" \
  sh ci/adapter.sh kubectl --context not-my-cluster -- get nodes
if grep -q "retrying once" "$work/adapter-log"; then
  echo "  FAIL: a refusal was retried" >&2
  fail=1
fi

echo "== tear down =="
./careenage bed down --config "$ORG" --name "$NAME"
elapsed=$(( $(date +%s) - started ))
if [ "$elapsed" -lt 900 ]; then
  echo "  ok: the getting-started path took ${elapsed}s (under the 15-minute promise)"
else
  echo "  FAIL: the getting-started path took ${elapsed}s, over 15 minutes" >&2
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  echo "MILESTONE 7 PROOF: RED"
  exit 1
fi
echo "MILESTONE 7 PROOF: GREEN"
