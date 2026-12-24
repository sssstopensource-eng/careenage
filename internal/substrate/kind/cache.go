package kind

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/forrestthomas/careenage/internal/execx"
)

// The image cache
//
// Beds pull images and charts from registries careenage does not control, and that
// dependence is an availability risk with a receipt: a chart fetch from a public
// registry has already come back 429 in CI, where it read as a proof failure
// rather than a third party being busy.
//
// The cache is ONE zot instance per HOST - not per bed, because a cache that dies
// with the bed caches nothing - serving two roles from one port:
//
//   - a pull-through cache for the upstream registries the beds use, fetched on
//     demand and kept, so a second bed, a rerun, or a CI job with a warm cache
//     never touches the third party;
//   - a plain writable registry for careenage's own images.
//
// Three properties are load-bearing, and all three were verified against a real
// instance before this was written. The config tests keep them honest:
//
//  1. Paths are HOST-PREFIXED: /<upstream host>/<repo>. Two upstreams can then
//     hold the same repository path without one answering for the other, which a
//     root-path layout cannot promise, and the same prefix serves node pulls
//     (through the containerd mirror), host pulls and OCI charts.
//  2. Images keep their upstream digest, so a digest pinned anywhere is the same
//     digest whether it came from the cache or from the registry.
//  3. http.compat = ["docker2s2"] is REQUIRED. Without it zot rejects Docker
//     schema-2 manifests - which is every image Docker Hub serves - and the
//     failure reads "manifest invalid", naming neither the format nor the fix.
const cacheContainer = "careenage-cache"

// cacheImage is the cache's own image, pinned by digest: a tag would let whatever
// it points at today decide what the beds pull tomorrow.
const cacheImage = "ghcr.io/project-zot/zot-linux-amd64:v2.1.24@sha256:9988964dc3f76fed99ad9097d096724d2ebce996643de27fc3915c83491b5a91"

// cacheUpstream is one registry the cache fetches from on demand.
type cacheUpstream struct {
	// Host is the registry host a manifest names, e.g. "docker.io".
	Host string
	// URL is the endpoint the cache fetches from, which is not always the host:
	// Docker Hub's registry answers on index.docker.io.
	URL string
}

// cacheUpstreams lists what the beds are known to pull, one entry per registry
// host. It is deliberately short: every entry is a third party careenage has
// decided it depends on, and writing the list down makes that dependency
// reviewable instead of implicit in whatever a manifest happens to name.
func cacheUpstreams() []cacheUpstream {
	return []cacheUpstream{
		{Host: "docker.io", URL: "https://index.docker.io"},
		{Host: "ghcr.io", URL: "https://ghcr.io"},
		{Host: "public.ecr.aws", URL: "https://public.ecr.aws"},
		{Host: "quay.io", URL: "https://quay.io"},
		{Host: "registry.k8s.io", URL: "https://registry.k8s.io"},
		{Host: "xpkg.upbound.io", URL: "https://xpkg.upbound.io"},
	}
}

// cacheNodeEndpoint is how the NODES reach the cache: by container name, over the
// docker network kind puts them on.
func cacheNodeEndpoint() string { return cacheContainer + ":5000" }

// cacheConfig renders the cache's configuration.
//
// It is derived and rewritten on every start, because zot reads it once: a stale
// file would go on deciding what the beds may pull without anyone noticing.
func cacheConfig() ([]byte, error) {
	type content struct {
		Prefix      string `json:"prefix"`
		Destination string `json:"destination"`
		StripPrefix bool   `json:"stripPrefix"`
	}
	type registry struct {
		URLs      []string  `json:"urls"`
		OnDemand  bool      `json:"onDemand"`
		TLSVerify bool      `json:"tlsVerify"`
		Content   []content `json:"content"`
	}
	registries := make([]registry, 0, len(cacheUpstreams()))
	for _, u := range cacheUpstreams() {
		registries = append(registries, registry{
			URLs:      []string{u.URL},
			OnDemand:  true,
			TLSVerify: true,
			Content: []content{{
				Prefix: "**",
				// The host-named destination is what makes one path layout
				// serve every upstream, and what keeps two upstreams with the
				// same repository path from answering for each other.
				Destination: "/" + u.Host,
				StripPrefix: false,
			}},
		})
	}
	cfg := map[string]any{
		"distSpecVersion": "1.1.0",
		"storage": map[string]any{
			"rootDirectory": "/var/lib/registry",
			"gc":            true,
			"dedupe":        true,
		},
		"http": map[string]any{
			"address": "0.0.0.0",
			"port":    "5000",
			// Docker schema-2 in, OCI out. Every image Docker Hub serves is
			// schema 2, and without this the cache rejects them.
			"compat": []string{"docker2s2"},
		},
		"log": map[string]any{"level": "info"},
		"extensions": map[string]any{
			"sync": map[string]any{"enable": true, "registries": registries},
		},
	}
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("cache config: %w", err)
	}
	return append(body, '\n'), nil
}

// CacheDir is where the cache keeps its configuration and storage.
func CacheDir() string { return cacheDirFor() }

// EnsureCache brings the cache up - if it is not already running the current
// config - and returns its node endpoint and its loopback endpoint on the host.
//
// It exists for callers that have no bed. The cache belongs to the HOST, so the
// `cache` command can reach it without inventing a cluster to hang it on, and
// without a bed's state directory existing at all.
func EnsureCache(ctx context.Context) (node, host string, err error) {
	s := &Substrate{cacheDir: cacheDirFor()}
	return s.startCache(ctx)
}

// startCache brings the cache up if it is not already running the current config,
// and returns its node endpoint plus its loopback endpoint on the host.
//
// It is idempotent and race-tolerant: two beds coming up at once both call this,
// and the loser of the race finds the winner's container, which is all this
// promises.
func (s *Substrate) startCache(ctx context.Context) (string, string, error) {
	cfg, err := cacheConfig()
	if err != nil {
		return "", "", err
	}
	if err := ensureDockerNetwork(ctx, kindNetwork); err != nil {
		return "", "", err
	}
	storageDir := filepath.Join(s.cacheDir, "storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		return "", "", fmt.Errorf("cache storage dir: %w", err)
	}
	cfgPath := filepath.Join(s.cacheDir, "zot.json")
	changed, err := fileDiffers(cfgPath, cfg)
	if err != nil {
		return "", "", err
	}
	running, err := cacheRunning(ctx)
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
		return "", "", fmt.Errorf("write cache config: %w", err)
	}
	if !running || changed {
		// Best effort: a stopped container with our name is a husk, and
		// `docker run` would refuse the name it holds.
		_, _ = execx.Command(ctx, "docker", "rm", "-f", cacheContainer)
		_, runErr := execx.Command(ctx, "docker", "run", "-d",
			"--name", cacheContainer,
			"--network", kindNetwork,
			// Loopback only: the cache holds whatever the beds pulled, and
			// nothing else on the network has any business reading it. The
			// port is ephemeral because a fixed one would collide with a
			// developer's own registry.
			"-p", "127.0.0.1::5000",
			"-v", storageDir+":/var/lib/registry",
			"-v", cfgPath+":/etc/zot/config.json",
			cacheImage, "serve", "/etc/zot/config.json",
		)
		if runErr != nil {
			ok, inspectErr := cacheRunning(ctx)
			if inspectErr != nil || !ok {
				return "", "", fmt.Errorf("start cache: %w", runErr)
			}
		}
	}
	host, err := cacheHostEndpoint(ctx)
	if err != nil {
		return "", "", err
	}
	fmt.Fprintf(os.Stderr, "note: image cache %s (nodes: %s, host: %s)\n", cacheContainer, cacheNodeEndpoint(), host)
	return cacheNodeEndpoint(), host, nil
}

// cacheRunning reports whether the cache container exists and is running. A
// missing container is not an error: it is the state this function exists to
// detect.
func cacheRunning(ctx context.Context) (bool, error) {
	out, err := execx.Command(ctx, "docker", "inspect", "-f", "{{.State.Running}}", cacheContainer)
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// cacheHostEndpoint reads the loopback port docker assigned the cache.
func cacheHostEndpoint(ctx context.Context) (string, error) {
	out, err := execx.Command(ctx, "docker", "port", cacheContainer, "5000/tcp")
	if err != nil {
		return "", fmt.Errorf("cache host port: %w", err)
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	if line == "" {
		return "", fmt.Errorf("cache has no published port")
	}
	return line, nil
}

// fileDiffers reports whether path already holds exactly want, counting a missing
// file as different.
func fileDiffers(path string, want []byte) (bool, error) {
	cur, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return !bytes.Equal(cur, want), nil
}
