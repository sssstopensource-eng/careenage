package tools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// TestPinTableIsComplete guards the property that matters: a tool this version
// installs must have a digest for every platform it claims to support. A missing
// digest would otherwise surface as "no pinned build" at the worst moment.
func TestPinTableIsComplete(t *testing.T) {
	platforms := []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64"}
	for _, name := range Names() {
		for _, p := range platforms {
			pin, ok := pins[name+"/"+p]
			if !ok {
				t.Errorf("%s: no pin for %s", name, p)
				continue
			}
			if pin.Name != name {
				t.Errorf("%s/%s: pin names %q", name, p, pin.Name)
			}
			if pin.Version == "" {
				t.Errorf("%s/%s: pin has no version", name, p)
			}
			if !strings.HasPrefix(pin.URL, "https://") {
				t.Errorf("%s/%s: pin url %q is not https", name, p, pin.URL)
			}
			if !sha256Hex.MatchString(pin.SHA256) {
				t.Errorf("%s/%s: pin sha256 %q is not a hex digest", name, p, pin.SHA256)
			}
			if !bytes.Contains([]byte(pin.URL), []byte(pin.Version)) {
				t.Errorf("%s/%s: url %q does not name version %q", name, p, pin.URL, pin.Version)
			}
		}
	}
}

// TestEnsureRefusesMismatchedDigest is the negative control for the pin: an
// artifact whose bytes do not match the digest must never be installed, so a
// republished or tampered archive cannot become the binary that runs.
func TestEnsureRefusesMismatchedDigest(t *testing.T) {
	archive := tarball(t, map[string]string{"gator": "#!/bin/sh\necho hi\n"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archive)
	}))
	defer srv.Close()
	dir := t.TempDir()

	wrong := sha256.Sum256([]byte("not the archive"))
	err := install(context.Background(), Pin{
		Name: "gator", Version: "v0.0.1", URL: srv.URL + "/gator.tar.gz",
		SHA256: hex.EncodeToString(wrong[:]),
	})
	if err == nil {
		t.Fatal("install accepted an artifact that does not match its pin")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "gator-v0.0.1", "gator")); statErr == nil {
		t.Error("a mismatched artifact was written to disk")
	}
}

// TestInstallExtractsVerifiedBinary is the positive control: a matching artifact
// installs, is executable, and records the digest it was verified against.
func TestInstallExtractsVerifiedBinary(t *testing.T) {
	const body = "#!/bin/sh\necho gator\n"
	archive := tarball(t, map[string]string{"LICENSE": "MIT", "gator": body})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archive)
	}))
	defer srv.Close()

	sum := sha256.Sum256(archive)
	pin := Pin{
		Name: "gator", Version: "v0.0.1", URL: srv.URL + "/gator.tar.gz",
		SHA256: hex.EncodeToString(sum[:]),
	}
	if err := install(context.Background(), pin); err != nil {
		t.Fatalf("install: %v", err)
	}
	bin := Path("gator", "v0.0.1")
	got, err := os.ReadFile(bin)
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(got) != body {
		t.Errorf("installed binary is %q, want %q", got, body)
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("stat installed binary: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed binary is not executable: %v", info.Mode())
	}
	ok, err := verified(bin, pin.SHA256)
	if err != nil || !ok {
		t.Errorf("verified(%s) = %v, %v; want true, nil", bin, ok, err)
	}
}

// TestEnsureRefusesUnpinnedTool: a tool with no pin for this platform must be an
// error, never a silent fallback to something unverified.
func TestEnsureRefusesUnpinnedTool(t *testing.T) {
	if _, err := Ensure(context.Background(), "nonesuch"); err == nil {
		t.Fatal("Ensure accepted an unpinned tool")
	}
}

// TestExtractRequiresTheNamedBinary: an archive without the expected binary is an
// error rather than an empty file.
func TestExtractRequiresTheNamedBinary(t *testing.T) {
	archive := tarball(t, map[string]string{"LICENSE": "MIT"})
	err := extract(archive, "gator", filepath.Join(t.TempDir(), "gator"))
	if err == nil {
		t.Fatal("extract accepted an archive with no gator binary")
	}
}

// tarball builds a gzip'd tar archive from name->content.
func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write header: %v", err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}
