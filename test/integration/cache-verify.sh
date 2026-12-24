#!/usr/bin/env bash
# Does a NODE actually pull through the cache?
#
# The cache's own mechanics were verified against a real zot before it was wired
# in. What can only be tested here is the node side: containerd, pointed at the
# cache by the mirror patch, requesting the /v2/<host> path the cache stores under.
#
# Evidence, in order: the pod reaches Running (the image came from somewhere), and
# the cache's catalog lists the image's upstream path - the catalog is the proof,
# because a node that fell back to the upstream leaves nothing behind.
set -u
cd "$(dirname "$0")/../.." || exit 1

# Pin the state directory, as every proof does. Without this, each CLI invocation
# gets its own throwaway home and cannot see the bed the previous one created -
# and the cache, which must outlive the run, would start empty every time.
export CAREENAGE_HOME="${CAREENAGE_HOME:-$(mktemp -d)/careenage-home}"

NAME=cachetest
ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
# Writes go to the run's OWN namespace. The guard refuses any other - including
# "default" - because careenage never touches a namespace it does not own. The
# manifests below name it literally, since a quoted heredoc takes no variables.
NS=careenage-system
WORK="$(mktemp -d)"
CACHE_STORE="${CAREENAGE_CACHE:-$HOME/.careenage/cache}"
KC() { ./careenage kubectl --config "$ORG" --name "$NAME" -- "$@"; }

log() { echo; echo "== $* =="; }
pod_phase() { KC get pod "$1" -n "$NS" -o jsonpath='{.status.phase}' 2>/dev/null; }
wait_for_pod() {
  local name="$1" phase="" i
  for i in $(seq 1 40); do
    phase="$(pod_phase "$name")"
    case "$phase" in Running|Succeeded) echo "  $name: $phase (poll $i)"; return 0 ;; esac
    sleep 6
  done
  echo "  $name: never ran (last phase=${phase:-<none>})"
  return 1
}

log "build"
go build -o careenage ./cmd/careenage || exit 1

log "bed up (mirror: true, so containerd is pointed at the cache)"
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME" || exit 1

PORT=$(docker port careenage-cache 5000/tcp | head -1)
echo "cache loopback endpoint: $PORT"
echo "cache storage: $CACHE_STORE  (host-level, so it outlives this run)"
[ -n "$PORT" ] || { echo "FAIL: no cache published port"; exit 1; }

log "an upstream image, pulled by a NODE (docker.io, not a local load)"
cat > "$WORK/upstream-pull.yaml" <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: upstream-pull
  namespace: careenage-system
spec:
  restartPolicy: Never
  containers:
    - name: c
      image: docker.io/library/alpine:3.20
      command: ["sh", "-c", "sleep 120"]
YAML
KC apply -n "$NS" -f "$WORK/upstream-pull.yaml" || exit 1
wait_for_pod upstream-pull || KC describe pod upstream-pull -n "$NS" | tail -20

log "did the CACHE serve it? (a fallback to the upstream would leave nothing here)"
CATALOG="$(curl -s "http://$PORT/v2/_catalog")"
echo "$CATALOG"
if echo "$CATALOG" | grep -q 'docker.io/library/alpine'; then
  echo "  ok: the cache holds docker.io/library/alpine"
else
  echo "  FAIL: not in the cache, so the node went to the upstream instead"
fi
for repo in public.ecr.aws registry.k8s.io; do
  if echo "$CATALOG" | grep -q "$repo"; then
    echo "  ok: the cache also holds the bed's own $repo images"
  else
    echo "  note: no $repo image in the cache"
  fi
done

log "what the cache was asked for (its own log, containerd's ns= marker included)"
docker logs careenage-cache 2>&1 | grep -oE '"path":"/v2/[^"]*"' | sed 's/"path"://' | sort -u | head -8

log "the cache is a cache, not a gate: with it stopped, a pull still completes"
docker stop careenage-cache >/dev/null 2>&1
cat > "$WORK/no-cache.yaml" <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: no-cache
  namespace: careenage-system
spec:
  restartPolicy: Never
  containers:
    - name: c
      image: docker.io/library/busybox:1.36
      command: ["sh", "-c", "sleep 5"]
YAML
KC apply -n "$NS" -f "$WORK/no-cache.yaml" >/dev/null 2>&1
if wait_for_pod no-cache; then
  echo "  ok: the bed degrades to the upstream rather than blocking on the cache"
else
  echo "  note: with the cache down this pull did not complete"
fi
docker start careenage-cache >/dev/null 2>&1

log "what the cache holds after the run"
du -sh "$CACHE_STORE" 2>/dev/null || echo "(no storage directory)"

log "tear down"
./careenage bed down --config "$ORG" --name "$NAME" || true
rm -rf "$WORK"
echo "CACHE_VERIFY_DONE"
