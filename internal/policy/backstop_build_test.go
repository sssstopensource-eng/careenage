package policy

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/forrestthomas/careenage/internal/execx"
)

// The backstop image ID is the policy branch's calibration pin, so it must be a
// function of the source and nothing else. Two things would break that, and this
// pins both through the real code path:
//
//   - a Docker layer is a tar and a tar records each entry's mtime, so a freshly
//     built binary gives the layer - and therefore the image - a new digest even
//     when the bytes are identical;
//   - Go stamps vcs.revision / vcs.modified into a binary by default, so the same
//     source built at a different commit yields different bytes.
//
// Either one makes a policy bed unable to satisfy a calibration recorded from an
// identical earlier build, which is exactly the drift `registry lint` reports.
func TestBackstopImageIsDeterministic(t *testing.T) {
	ctx := context.Background()
	if _, err := execx.Command(ctx, "docker", "version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("docker is not available")
	}
	src, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	tagA := "careenage-backstop-det-a"
	tagB := "careenage-backstop-det-b"
	t.Cleanup(func() {
		_, _ = execx.Command(ctx, "docker", "rmi", "-f", tagA, tagB)
	})

	idA, err := BuildBackstopImage(ctx, src, tagA)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	idB, err := BuildBackstopImage(ctx, src, tagB)
	if err != nil {
		t.Fatalf("second build: %v", err)
	}
	if idA != idB {
		t.Fatalf("backstop image is not deterministic across builds: %s != %s (the layer mtime is not pinned)", idA, idB)
	}

	// The built binary must carry no VCS stamp, or the image ID would still
	// change with every commit even though two builds in a row agree.
	binary := builtBinary(t, ctx, tagA)
	if bytes.Contains(binary, []byte("vcs.revision")) || bytes.Contains(binary, []byte("vcs.modified")) {
		t.Fatal("the backstop binary is stamped with VCS info; the image ID will change with every commit")
	}
}

// builtBinary extracts the webhook binary from a built image through a throwaway
// container, so the test inspects what the image actually holds.
func builtBinary(t *testing.T, ctx context.Context, tag string) []byte {
	t.Helper()
	out, err := execx.Command(ctx, "docker", "create", tag)
	if err != nil {
		t.Fatalf("docker create %s: %v", tag, err)
	}
	container := string(bytes.TrimSpace(out))
	t.Cleanup(func() { _, _ = execx.Command(ctx, "docker", "rm", "-f", container) })

	dest := filepath.Join(t.TempDir(), "careenage-webhook")
	if _, err := execx.Command(ctx, "docker", "cp", container+":/careenage-webhook", dest); err != nil {
		t.Fatalf("docker cp from %s: %v", container, err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read extracted binary: %v", err)
	}
	return raw
}
