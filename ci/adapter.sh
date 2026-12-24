#!/bin/sh
#
# ci/adapter.sh - the ONE body every CI adapter runs.
#
# The GitHub Action (action.yml) and the GitLab CI component (templates/careenage.yml)
# are thin wrappers: they declare the same inputs and invoke this script, and
# this script invokes the careenage CLI. A command therefore means the same thing
# on every runner, and the exit-code contract is honoured in exactly one place
# rather than re-implemented per platform.
#
# It is deliberately thin. It does not decide what to run and it does not
# interpret the result: it runs the CLI with the arguments it was given and
# passes the exit code through. The ONE piece of policy it owns is the rule the
# contract itself states - Transient (3) is the only code CI is allowed to retry,
# so it is retried exactly once and every other code is final:
#
#   0 pass  1 fail  2 baseline / RUN INVALID  3 transient  4 refused
#
# Arguments: the careenage command words, e.g. `adapter.sh bed up`, `adapter.sh verify`.
# The common flags come from the environment so the platform manifests stay
# declarative (they map inputs to env and pass the command through):
#
#   CAREENAGE_CONFIG     --config   (the org config)
#   CAREENAGE_NAME       --name     (the bed name)
#   CAREENAGE_STATE_DIR  --state-dir
#   CAREENAGE_BED        --bed      (bed up / bed down)
#   CAREENAGE_ARGS       extra CLI flags, appended verbatim
#
#   CAREENAGE_BIN        the careenage binary to run. When unset the CLI is built
#                        from source in $CAREENAGE_REPO, so an adapter can never
#                        run a stale ./careenage left in the tree
#   CAREENAGE_REPO       the tree to build from (default: this script's repo)
#   CAREENAGE_USE_LOCAL_BIN=1  use $CAREENAGE_REPO/careenage verbatim when it
#                        exists (fast local loops; not for CI)
#   CAREENAGE_NO_RETRY=1 never retry (used by the conformance test)
#   GITHUB_OUTPUT        GitHub Actions output file (written when set)
#   CI_ADAPTER_DOTENV    GitLab dotenv report file (written when set)
#
set -u

# Locate the repo from this script, so it works wherever the platform put it.
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo=${CAREENAGE_REPO:-$(dirname -- "$here")}

# The common flags come from the environment. They must sit BEFORE a literal `--`
# when the command has one: `kubectl` separates the CLI's own flags from the
# caller's kubectl arguments with `--`, so a flag appended after it would be
# handed to kubectl (and refused). Otherwise they are appended, which is where
# the CLI's own flag parsing expects them.
#
# The flags are written one per line so a value containing a space (a state
# directory, a path) survives; nothing is re-split.
tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT
flags_file="$tmpdir/flags"
{
  [ -n "${CAREENAGE_CONFIG:-}" ] && printf '%s\n' --config "${CAREENAGE_CONFIG}"
  [ -n "${CAREENAGE_NAME:-}" ] && printf '%s\n' --name "${CAREENAGE_NAME}"
  [ -n "${CAREENAGE_STATE_DIR:-}" ] && printf '%s\n' --state-dir "${CAREENAGE_STATE_DIR}"
  [ -n "${CAREENAGE_BED:-}" ] && printf '%s\n' --bed "${CAREENAGE_BED}"
} > "$flags_file"

# Rebuild the argument list, splicing the flags in before the first `--`.
args_file="$tmpdir/args"
for a in "$@"; do printf '%s\n' "$a" >> "$args_file"; done
set --
inserted=0
while IFS= read -r a; do
  if [ "$a" = "--" ] && [ "$inserted" -eq 0 ]; then
    while IFS= read -r f; do set -- "$@" "$f"; done < "$flags_file"
    inserted=1
  fi
  set -- "$@" "$a"
done < "$args_file"
rm -f "$args_file"
if [ "$inserted" -eq 0 ]; then
  while IFS= read -r f; do set -- "$@" "$f"; done < "$flags_file"
fi
# Extra flags are caller-supplied; expanding them unquoted is intentional (they
# are a flag list, not a single argument).
if [ -n "${CAREENAGE_ARGS:-}" ]; then set -- "$@" ${CAREENAGE_ARGS}; fi

# Resolve the binary. An explicit CAREENAGE_BIN always wins. Otherwise the CLI is
# built from the tree: a fresh checkout never carries a binary, but a developer's
# tree usually carries a STALE one, and a stale binary records the wrong evidence
# (the milestone-3 pitfall: an old ./careenage wrote calibration hashes that did
# not match the source). So build from source whenever there is source, and only
# fall back to a prebuilt ./careenage when there is no go.mod to build. A
# developer who wants the fast loop back opts in explicitly.
bin=${CAREENAGE_BIN:-}
if [ -z "$bin" ] && [ "${CAREENAGE_USE_LOCAL_BIN:-0}" = "1" ] && [ -x "$repo/careenage" ]; then
  bin="$repo/careenage"
fi
if [ -z "$bin" ]; then
  if [ -f "$repo/go.mod" ]; then
    bin="$(mktemp -d)/careenage"
    echo "careenage: building the CLI from $repo" >&2
    if ! ( cd "$repo" && go build -o "$bin" ./cmd/careenage ) >&2; then
      echo "careenage: could not build the CLI" >&2
      exit 4
    fi
  elif [ -x "$repo/careenage" ]; then
    bin="$repo/careenage"
  else
    echo "careenage: no binary found; set CAREENAGE_BIN" >&2
    exit 4
  fi
fi

"$bin" "$@"
code=$?

# Transient is the ONE code CI may retry, and it is retried once. Every other
# code is a verdict or a refusal and is passed straight through.
if [ "$code" -eq 3 ] && [ "${CAREENAGE_NO_RETRY:-0}" != "1" ]; then
  echo "careenage: exit 3 (transient); retrying once" >&2
  "$bin" "$@"
  code=$?
fi

# Emit the code in the platform's own shape. Writing both is harmless: a runner
# sets the one that applies to it.
emit() {
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    printf 'exit_code=%s\n' "$code" >> "$GITHUB_OUTPUT"
  fi
  if [ -n "${CI_ADAPTER_DOTENV:-}" ]; then
    printf 'exit_code=%s\n' "$code" >> "$CI_ADAPTER_DOTENV"
  fi
}
emit

exit "$code"
