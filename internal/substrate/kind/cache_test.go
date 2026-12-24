package kind

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestCacheConfigIsHostPrefixed pins the layout the node mirrors, the host pulls
// and the OCI charts all depend on: each upstream is stored under a path that
// names it, so one upstream can never answer for another's repository.
func TestCacheConfigIsHostPrefixed(t *testing.T) {
	body, err := cacheConfig()
	if err != nil {
		t.Fatalf("cache config: %v", err)
	}
	var cfg struct {
		HTTP struct {
			Compat []string `json:"compat"`
		} `json:"http"`
		Extensions struct {
			Sync struct {
				Enable     bool `json:"enable"`
				Registries []struct {
					URLs     []string `json:"urls"`
					OnDemand bool     `json:"onDemand"`
					Content  []struct {
						Prefix      string `json:"prefix"`
						Destination string `json:"destination"`
						StripPrefix bool   `json:"stripPrefix"`
					} `json:"content"`
				} `json:"registries"`
			} `json:"sync"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatalf("cache config is not valid JSON: %v", err)
	}

	// Without this, zot rejects Docker schema-2 manifests - which is every image
	// Docker Hub serves - and reports only "manifest invalid", naming neither the
	// format nor the fix. A cache that cannot serve Docker Hub is not a cache.
	if len(cfg.HTTP.Compat) != 1 || cfg.HTTP.Compat[0] != "docker2s2" {
		t.Errorf("http.compat = %v, want [docker2s2]", cfg.HTTP.Compat)
	}
	if !cfg.Extensions.Sync.Enable {
		t.Error("sync is not enabled, so no pull would ever fill the cache")
	}

	got, want := cfg.Extensions.Sync.Registries, cacheUpstreams()
	if len(got) != len(want) {
		t.Fatalf("registries = %d, want %d", len(got), len(want))
	}
	for i, u := range want {
		r := got[i]
		if len(r.Content) != 1 {
			t.Fatalf("%s: content rules = %d, want 1", u.Host, len(r.Content))
		}
		c := r.Content[0]
		if c.Destination != "/"+u.Host {
			t.Errorf("%s: destination = %q, want %q", u.Host, c.Destination, "/"+u.Host)
		}
		if c.StripPrefix {
			t.Errorf("%s: stripPrefix is on, which would drop the host from the stored path", u.Host)
		}
		if !r.OnDemand {
			t.Errorf("%s: onDemand is off, so a pull would not fill the cache", u.Host)
		}
		if len(r.URLs) != 1 || r.URLs[0] != u.URL {
			t.Errorf("%s: urls = %v, want [%s]", u.Host, r.URLs, u.URL)
		}
	}
}

// TestCacheImageIsPinnedByDigest: the cache stands in the path of every byte a bed
// pulls, so which build serves it must not be a tag that can move.
func TestCacheImageIsPinnedByDigest(t *testing.T) {
	_, digest, ok := strings.Cut(cacheImage, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") {
		t.Errorf("cache image %q is not pinned by digest", cacheImage)
	}
	if !strings.Contains(cacheImage, ":v2.") {
		t.Errorf("cache image %q should name a released version as well as a digest", cacheImage)
	}
}

// TestCacheDirOutlivesTheRun pins the bug the first bed-level run found: the cache
// directory must not move when CAREENAGE_HOME does.
//
// The proofs set CAREENAGE_HOME to a fresh temp directory per run, so a cache
// derived from it starts empty every time - and still reports that it started,
// which is the worst kind of wrong: a cache that caches nothing looks exactly
// like a cache that has nothing to cache.
func TestCacheDirOutlivesTheRun(t *testing.T) {
	t.Setenv("CAREENAGE_CACHE", "")
	t.Setenv("CAREENAGE_HOME", t.TempDir()+"/careenage-home")
	first := cacheDirFor()
	t.Setenv("CAREENAGE_HOME", t.TempDir()+"/careenage-home")
	second := cacheDirFor()
	if first != second {
		t.Errorf("cache dir moved with CAREENAGE_HOME: %q then %q", first, second)
	}
	if strings.Contains(first, "careenage-home") {
		t.Errorf("cache dir %q sits inside the bed state", first)
	}

	t.Setenv("CAREENAGE_CACHE", "/somewhere/else")
	if got := cacheDirFor(); got != "/somewhere/else" {
		t.Errorf("CAREENAGE_CACHE ignored: got %q", got)
	}
}

// TestCacheEndpointsAreDistinct: nodes reach the cache by container name over the
// docker network, so the node endpoint must not be the loopback one - a node
// resolving 127.0.0.1 reaches itself.
func TestCacheEndpointsAreDistinct(t *testing.T) {
	node := cacheNodeEndpoint()
	if !strings.HasPrefix(node, cacheContainer+":") {
		t.Errorf("node endpoint = %q, want it to name the cache container", node)
	}
	if strings.Contains(node, "127.0.0.1") || strings.Contains(node, "localhost") {
		t.Errorf("node endpoint = %q, which would send nodes to themselves", node)
	}
}
