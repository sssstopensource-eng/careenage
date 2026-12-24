#!/usr/bin/env bash
# Does a replay install a chart FROM THE CACHE, and refuse one whose digest moved?
#
# The unit tests cover the resolution (cache: -> oci://<cache>/<path>) and the
# assertion. What only a real run can show is the whole seam: the guarded helm path
# installing out of the cache, and the digest assertion stopping an install before
# it happens when the cache no longer holds the chart that was pinned.
set -u
cd "$(dirname "$0")/../.." || exit 1

# Pin the state directory, as every proof does; the cache itself lives outside it.
export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"

NAME=cachechart
ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
CHART=crossplane
VERSION=2.5.0
WORK="$(mktemp -d)"
INFRA="$WORK/infra"
WRONG=sha256:0000000000000000000000000000000000000000000000000000000000000000

log() { echo; echo "== $* =="; }

log "build"
go build -o careenage ./cmd/careenage || exit 1

log "bed up (mirror: true)"
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME" || exit 1

log "mirror the chart in once, and take the digest it prints as the pin"
./careenage cache mirror-chart --from https://charts.crossplane.io/stable \
  --chart "$CHART" --version "$VERSION" | tee "$WORK/mirror.txt"
DIGEST="$(grep -oE 'sha256:[a-f0-9]{64}' "$WORK/mirror.txt" | head -1)"
if [ -z "$DIGEST" ]; then echo "FAIL: mirror-chart printed no digest"; exit 1; fi
echo "pin: $DIGEST"

write_helm_config() {
  local digest="$1"
  cat > "$INFRA/replay/helm.yaml" <<YAML
release: $CHART
chart:
  cache: careenage/charts/$CHART
  version: "$VERSION"
  digest: $digest
values:
  - values/current.yaml
YAML
}

log "a fixture infra repo whose refs declare that cached chart"
mkdir -p "$INFRA/replay" "$INFRA/values"
printf 'a: one\n' > "$INFRA/values/current.yaml"
write_helm_config "$DIGEST"
git -C "$INFRA" init -q -b trunk
git -C "$INFRA" config user.email ci@example.com
git -C "$INFRA" config user.name ci
git -C "$INFRA" add -A && git -C "$INFRA" commit -q -m "from: the pinned chart"
FROM="$(git -C "$INFRA" rev-parse HEAD)"

printf 'a: two\n' > "$INFRA/values/current.yaml"
git -C "$INFRA" commit -qam "to: a value change"
TO="$(git -C "$INFRA" rev-parse HEAD)"

log "positive: the replay installs it from the cache, in a bed whose network has no route to the repository"
./careenage replay run --config "$ORG" --name "$NAME" --infra "$INFRA" \
  --from "$FROM" --to "$TO" --replay helm --interval 2s --settle 8s --timeout 5m
POSITIVE=$?
echo "exit=$POSITIVE (want 0)"
[ "$POSITIVE" -eq 0 ] && echo "  ok: a cached chart replays green" || echo "  FAIL: the cached chart did not replay"

log "negative: the same chart, pinned to a digest the cache does not hold"
write_helm_config "$WRONG"
git -C "$INFRA" commit -qam "negative: a digest that moved"
WRONGREF="$(git -C "$INFRA" rev-parse HEAD)"
OUT="$WORK/negative.out"
./careenage replay run --config "$ORG" --name "$NAME" --infra "$INFRA" \
  --from "$TO" --to "$WRONGREF" --replay helm --interval 2s --settle 8s --timeout 5m \
  > "$OUT" 2>&1
NEGATIVE=$?
echo "exit=$NEGATIVE (want non-zero)"
if [ "$NEGATIVE" -ne 0 ]; then
  echo "  ok: the install was refused"
  grep -iE "pinned chart digest|does not carry|layers are" "$OUT" | head -3
else
  echo "  FAIL: a chart whose digest moved was installed anyway"
fi

log "the release is still the one the POSITIVE run installed (the negative touched nothing)"
./careenage kubectl --config "$ORG" --name "$NAME" -- get deploy -n careenage-system -o name 2>&1 | head -5

log "tear down"
./careenage bed down --config "$ORG" --name "$NAME" || true
rm -rf "$WORK"
echo "CACHE_CHART_REPLAY_DONE"
