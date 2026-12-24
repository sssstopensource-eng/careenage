#!/usr/bin/env bash
# Does a NODE actually pull through the cache?
#
# The cache's own mechanics were verified against a real zot before it was wired
# in. What could only be tested here is the node side: containerd, pointed at the
# cache by the mirror patch, with the /v2/<host> path that the cache stores under.
#
# Evidence, in order: the pod reaches Running (the image came from somewhere), the
# cache's catalog lists the image's upstream path (it came from the CACHE and not
# from a fallback to the upstream), and the cache's log shows the fetch.
set -u
cd "$(dirname "$0")/../.." || exit 1

NAME=cachetest
ORG=configs/example-org.yaml
BED=configs/example-bed.yaml
KC() { ./careenage kubectl --config "$ORG" --name "$NAME" -- "$@"; }

log() { echo; echo "== $* =="; }

log "build"
go build -o careenage ./cmd/careenage || exit 1

log "bed up (mirror: true, so containerd is pointed at the cache)"
./careenage bed up --config "$ORG" --bed "$BED" --name "$NAME" || exit 1

PORT=$(docker port careenage-cache 5000/tcp | head -1)
echo "cache loopback endpoint: $PORT"
if [ -z "$PORT" ]; then echo "FAIL: no cache published port"; exit 1; fi

log "the mirror the nodes were given"
KC get nodes -o name >/dev/null 2>&1 || echo "(kubectl through the guard failed)"

log "an upstream image, pulled by a NODE (docker.io, not a local load)"
KC run upstream-pull -n default --image=docker.io/library/alpine:3.20 --restart=Never \
  --command -- sh -c 'sleep 120' || exit 1

phase=""
for i in $(seq 1 40); do
  phase=$(KC get pod upstream-pull -n default -o jsonpath='{.status.phase}' 2>/dev/null)
  echo "  poll $i: phase=${phase:-<none>}"
  case "$phase" in Running|Succeeded) break ;; esac
  sleep 6
done
case "$phase" in
  Running|Succeeded) echo "  ok: the node pulled it" ;;
  *) echo "  FAIL: pod never ran (phase=$phase)"; KC describe pod upstream-pull -n default | tail -20 ;;
esac

log "did the CACHE serve it? (the catalog is the proof: a fallback to upstream leaves nothing here)"
curl -s "http://$PORT/v2/_catalog"; echo
if curl -s "http://$PORT/v2/_catalog" | grep -q 'docker.io/library/alpine'; then
  echo "  ok: the cache holds docker.io/library/alpine"
else
  echo "  FAIL: the cache does not hold it, so the node fell back to the upstream"
fi

log "what the cache fetched (its own log)"
docker logs careenage-cache 2>&1 | grep -iE "alpine|manifest|blob" | tail -6

log "and the cache is a CACHE, not a gate: a stopped cache degrades to upstream"
docker stop careenage-cache >/dev/null 2>&1
KC run no-cache -n default --image=docker.io/library/busybox:1.36 --restart=Never \
  --command -- sh -c 'sleep 5' || echo "  (run refused)"
phase2=""
for i in $(seq 1 20); do
  phase2=$(KC get pod no-cache -n default -o jsonpath='{.status.phase}' 2>/dev/null)
  case "$phase2" in Running|Succeeded) break ;; esac
  sleep 6
done
case "$phase2" in
  Running|Succeeded) echo "  ok: a cold/absent cache still lets the bed pull (phase=$phase2)" ;;
  *) echo "  note: with the cache down the pull did not complete (phase=${phase2:-<none>})" ;;
esac
docker start careenage-cache >/dev/null 2>&1

log "tear down"
./careenage bed down --config "$ORG" --name "$NAME" || true
echo "CACHE_VERIFY_DONE"
