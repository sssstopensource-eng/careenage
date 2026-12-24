package fidelity

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forrestthomas/careenage/internal/execx"
)

// ImageDigest must be content-addressed, so that a calibration which records it
// is satisfiable by a later build of the same source. It must NOT be the image
// ID: the ID is a digest of the image CONFIG, which carries the build timestamp,
// so two builds of byte-identical content have different IDs.
//
// The test builds the same trivial image twice with --no-cache (forcing a new
// config each time) and requires ImageDigest to agree while the image IDs differ
// - which is the negative control that would fail if ImageDigest went back to
// reading `.Id`.
func TestImageDigestIsContentAddressed(t *testing.T) {
	ctx := context.Background()
	if _, err := execx.Command(ctx, "docker", "version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("docker is not available")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY f /f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, []byte("identical content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pin the mtime: a Docker layer is a tar, and a tar records mtimes, so an
	// unpinned mtime would change the content digest too.
	fixed := time.Unix(0, 0).UTC()
	if err := os.Chtimes(f, fixed, fixed); err != nil {
		t.Fatal(err)
	}

	tagA, tagB := "careenage-imgdigest-a", "careenage-imgdigest-b"
	t.Cleanup(func() { _, _ = execx.Command(ctx, "docker", "rmi", "-f", tagA, tagB) })

	build := func(tag string) {
		if _, err := execx.Command(ctx, "docker", "build", "--no-cache", "-q", "-t", tag, dir); err != nil {
			t.Fatalf("build %s: %v", tag, err)
		}
	}
	imageID := func(tag string) string {
		out, err := execx.Command(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", tag)
		if err != nil {
			t.Fatalf("inspect %s: %v", tag, err)
		}
		return strings.TrimSpace(string(out))
	}

	build(tagA)
	time.Sleep(1100 * time.Millisecond) // ensure a different config timestamp
	build(tagB)

	digestA, err := ImageDigest(ctx, tagA)
	if err != nil {
		t.Fatalf("ImageDigest %s: %v", tagA, err)
	}
	digestB, err := ImageDigest(ctx, tagB)
	if err != nil {
		t.Fatalf("ImageDigest %s: %v", tagB, err)
	}
	if digestA != digestB {
		t.Fatalf("ImageDigest is not content-addressed: %s != %s", digestA, digestB)
	}
	if digestA == imageID(tagA) || digestA == imageID(tagB) {
		t.Fatalf("ImageDigest returned the image ID (%s); it must be a content digest, not the config digest", digestA)
	}
}
