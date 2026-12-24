package replay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// TestChartArgFromTheCache pins what a cached chart must get right: the reference
// points at the cache and carries the chart's own path, and it cannot be used
// without a digest or without an endpoint to resolve against.
func TestChartArgFromTheCache(t *testing.T) {
	env := Env{CacheEndpoint: "127.0.0.1:53523"}
	cached := helmChart{Cache: "careenage/charts/crossplane", Version: "2.5.0", Digest: "sha256:abc"}

	got, err := chartArg(env, "/nonexistent", cached)
	if err != nil {
		t.Fatalf("chartArg: %v", err)
	}
	if want := "oci://127.0.0.1:53523/careenage/charts/crossplane"; got != want {
		t.Errorf("chart arg = %q, want %q", got, want)
	}

	// A cache is a store, and a tag in a store can be replaced: without a digest
	// there is no pin, so this is refused rather than installed.
	noDigest := cached
	noDigest.Digest = ""
	_, err = chartArg(env, "/nonexistent", noDigest)
	var ec *exitcode.Error
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Errorf("a cached chart without a digest must be refused, got %v", err)
	}

	// With no endpoint there is nothing to resolve against, and the refusal must
	// say that rather than inventing an address.
	_, err = chartArg(Env{}, "/nonexistent", cached)
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Errorf("a cached chart with no endpoint must be refused, got %v", err)
	} else if !strings.Contains(err.Error(), "no cache endpoint") {
		t.Errorf("the refusal should name the missing endpoint, got %v", err)
	}
}

// TestChartArgStillPrefersTheOtherShapes: adding the cache must not change how the
// existing references resolve, since every shipped replay uses one of them.
func TestChartArgStillPrefersTheOtherShapes(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "chart"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := chartArg(Env{}, dir, helmChart{Path: "chart"})
	if err != nil {
		t.Fatalf("path chart: %v", err)
	}
	if got != filepath.Join(dir, "chart") {
		t.Errorf("path chart = %q", got)
	}

	got, err = chartArg(Env{}, dir, helmChart{Repo: "https://charts.example", Name: "things"})
	if err != nil {
		t.Fatalf("repo chart: %v", err)
	}
	if got != "things" {
		t.Errorf("repo chart = %q, want the bare name", got)
	}
}
