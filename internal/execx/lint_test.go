package execx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoRawExecOutsideThisPackage fails the build if any package outside
// internal/execx starts a process directly. Every external command must go
// through this package, so the guards (scrubbed env, single kubectl/helm path)
// cannot be bypassed by a stray exec.Command elsewhere.
func TestNoRawExecOutsideThisPackage(t *testing.T) {
	root := filepath.Join("..", "..")
	offenders := []string{}

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		// The guarded path itself is allowed to call exec.
		if strings.HasPrefix(filepath.ToSlash(path), "internal/execx/") ||
			strings.Contains(filepath.ToSlash(path), "/internal/execx/") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), "exec.Command(") {
			offenders = append(offenders, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("raw exec.Command outside internal/execx: %v", offenders)
	}
}
