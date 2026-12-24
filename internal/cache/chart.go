// Package cache is careenage's side of the image cache: where a chart that has been
// mirrored in lives, and how to check that it is still the chart that was pinned.
//
// The cache itself is run by internal/substrate/kind. This package only speaks to
// it, so a command, a replay plugin and a test all resolve and verify a chart the
// same way instead of each spelling it out.
package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// OCI is the reference helm installs a mirrored chart from.
//
// endpoint is the cache's loopback endpoint, and path is the chart's path inside
// the cache - "careenage/charts/crossplane", exactly as `cache mirror-chart`
// prints it, chart name and all.
func OCI(endpoint, path string) string {
	return "oci://" + endpoint + "/" + strings.Trim(path, "/")
}

// LayerDigests reads a chart artifact's layer digests out of the cache.
//
// The artifact's own digest is deliberately not returned as anything to compare:
// helm stamps a timestamp into the artifact's config blob, so it differs on every
// push of a byte-identical chart. The LAYER is the chart tarball, byte for byte,
// which is what makes a chart's digest both stable and checkable.
func LayerDigests(ctx context.Context, endpoint, path, version string) ([]string, error) {
	url := fmt.Sprintf("http://%s/v2/%s/manifests/%s", endpoint, strings.Trim(path, "/"), version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cache manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cache manifest: HTTP %d for %s", resp.StatusCode, url)
	}
	var m struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("cache manifest: %w", err)
	}
	var out []string
	for _, l := range m.Layers {
		out = append(out, l.Digest)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cache manifest for %s has no layers", url)
	}
	return out, nil
}

// Verify requires that the cached chart carries the pinned digest, and says what it
// found when it does not.
//
// This is the assertion that makes mirroring a chart in worthwhile: a cache is a
// store, and a tag in a store can be replaced, so the digest is what makes the
// artifact the chart that was mirrored rather than one that now wears its name.
func Verify(ctx context.Context, endpoint, path, version, want string) error {
	layers, err := LayerDigests(ctx, endpoint, path, version)
	if err != nil {
		return err
	}
	for _, got := range layers {
		if got == want {
			return nil
		}
	}
	return fmt.Errorf("%s:%s does not carry the pinned chart digest %s (its layers are %s)",
		strings.Trim(path, "/"), version, want, strings.Join(layers, ", "))
}
