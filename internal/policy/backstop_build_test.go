package policy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/forrestthomas/careenage/internal/execx"
)

// The backstop image ID is the policy branch's calibration pin, so it must be a
// function of the source and nothing else. A Docker layer is a tar and a tar
// records each entry's mtime, so a freshly built binary gives the layer - and
// therefore the image - a new digest even when the bytes are identical. This
// builds the image twice and requires the same ID; without the pinned mtimes it
// fails, which is what makes a policy bed unable to satisfy a calibration
// recorded from an identical earlier build.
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
}
