// Package tools downloads and verifies the external binaries careenage pins:
// the offline policy testers (gator, the Kyverno CLI) and the declarative
// assertion runner (Chainsaw).
//
// Every binary is pinned by version AND by the SHA-256 of the exact artifact for
// the host platform, because a version is not an artifact: the same tag can be
// republished. A download that does not match its pin is refused rather than
// executed, and a download that fails is a Transient exit code, which is the
// only failure CI is allowed to retry.
package tools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// Pin is one pinned artifact: a URL and the SHA-256 that URL must produce.
type Pin struct {
	// Name is the binary the archive contains, e.g. "gator".
	Name string
	// Version is the upstream release tag, e.g. "v3.24.0".
	Version string
	// URL is the exact artifact for this platform.
	URL string
	// SHA256 is the hex digest of that artifact.
	SHA256 string
}

// pins is every tool this version pins, keyed by "name/platform".
//
// Adding a platform means adding the digest of the artifact for that platform;
// never guess one.
var pins = map[string]Pin{
	"gator/darwin_amd64": {
		Name: "gator", Version: "v3.24.0",
		URL:    "https://github.com/open-policy-agent/gatekeeper/releases/download/v3.24.0/gator-v3.24.0-darwin-amd64.tar.gz",
		SHA256: "9834d44e3a14b5bc6c73233880eeae4440de90b2708e7cd0ef4fdf862ee9cd7e",
	},
	"gator/darwin_arm64": {
		Name: "gator", Version: "v3.24.0",
		URL:    "https://github.com/open-policy-agent/gatekeeper/releases/download/v3.24.0/gator-v3.24.0-darwin-arm64.tar.gz",
		SHA256: "eae101c37c73a9dedaed226c64b268a95616709db2110165197dd14087f99371",
	},
	"gator/linux_amd64": {
		Name: "gator", Version: "v3.24.0",
		URL:    "https://github.com/open-policy-agent/gatekeeper/releases/download/v3.24.0/gator-v3.24.0-linux-amd64.tar.gz",
		SHA256: "64d7400649d2d48bcd31943ac9d050cdefd83eb128dadbe76e9595e9eada18f9",
	},
	"gator/linux_arm64": {
		Name: "gator", Version: "v3.24.0",
		URL:    "https://github.com/open-policy-agent/gatekeeper/releases/download/v3.24.0/gator-v3.24.0-linux-arm64.tar.gz",
		SHA256: "028127791093cc8d9b1bb70fd36f9fc4a410805a5dcd16f92c265dedbcc4b22a",
	},

	"kyverno/darwin_amd64": {
		Name: "kyverno", Version: "v1.20.0",
		URL:    "https://github.com/kyverno/kyverno/releases/download/v1.20.0/kyverno-cli_v1.20.0_darwin_x86_64.tar.gz",
		SHA256: "2e31ed3df7fda3252a74c897eb6b7b581e634e0759796b43ce0d2472d7376275",
	},
	"kyverno/darwin_arm64": {
		Name: "kyverno", Version: "v1.20.0",
		URL:    "https://github.com/kyverno/kyverno/releases/download/v1.20.0/kyverno-cli_v1.20.0_darwin_arm64.tar.gz",
		SHA256: "9f7e537bdf39ff4f1819d978aec791a4dafa1cfd382f75f53baf422702452149",
	},
	"kyverno/linux_amd64": {
		Name: "kyverno", Version: "v1.20.0",
		URL:    "https://github.com/kyverno/kyverno/releases/download/v1.20.0/kyverno-cli_v1.20.0_linux_x86_64.tar.gz",
		SHA256: "06b8f3ca7b5626473be8fb4d343ad54ab84e317142766f72420e7d44b80942e2",
	},
	"kyverno/linux_arm64": {
		Name: "kyverno", Version: "v1.20.0",
		URL:    "https://github.com/kyverno/kyverno/releases/download/v1.20.0/kyverno-cli_v1.20.0_linux_arm64.tar.gz",
		SHA256: "7d002205369f8ebb8a5570efb6a1bfc4fa02e67ca74d6d8cf2f27783e0e54759",
	},

	"chainsaw/darwin_amd64": {
		Name: "chainsaw", Version: "v0.2.15",
		URL:    "https://github.com/kyverno/chainsaw/releases/download/v0.2.15/chainsaw_darwin_amd64.tar.gz",
		SHA256: "ddb56002ff8c6265f55ec40c82eb0ef0dddec5127dd12d4fc5e7953453481f4b",
	},
	"chainsaw/darwin_arm64": {
		Name: "chainsaw", Version: "v0.2.15",
		URL:    "https://github.com/kyverno/chainsaw/releases/download/v0.2.15/chainsaw_darwin_arm64.tar.gz",
		SHA256: "502bef17dd822217e82590e9ccf01c1e26a56b3fa34a835789b9af73e82a169a",
	},
	"chainsaw/linux_amd64": {
		Name: "chainsaw", Version: "v0.2.15",
		URL:    "https://github.com/kyverno/chainsaw/releases/download/v0.2.15/chainsaw_linux_amd64.tar.gz",
		SHA256: "295d226c89f126c0a97775d364be149f47a810c8a3f9829ee410583d0c1abe3c",
	},
	"chainsaw/linux_arm64": {
		Name: "chainsaw", Version: "v0.2.15",
		URL:    "https://github.com/kyverno/chainsaw/releases/download/v0.2.15/chainsaw_linux_arm64.tar.gz",
		SHA256: "fecf5f3ea74d11da2cd5d95a4c016d5d2543cbc4844ce21adf5e727e7ffd9e44",
	},
}

// Names are the tools this version pins, in the order they are installed.
func Names() []string { return []string{"gator", "kyverno", "chainsaw"} }

// Platform is the pin key for a GOOS/GOARCH pair, e.g. "darwin_amd64".
func Platform(goos, goarch string) string { return goos + "_" + goarch }

// PinFor returns the pin for a tool on the host platform. A platform this
// version has no digest for is an error, never a fallback: running an
// unverified binary is the thing the pin exists to prevent.
func PinFor(name string) (Pin, error) {
	key := Platform(runtime.GOOS, runtime.GOARCH)
	p, ok := pins[name+"/"+key]
	if !ok {
		return Pin{}, fmt.Errorf("no pinned %s build for %s", name, key)
	}
	return p, nil
}

// Dir is where pinned tools are installed. It is deliberately NOT the run state
// directory: tools are shared across beds and cached between runs.
//
//	CAREENAGE_TOOLS, else <CAREENAGE_HOME|~/.careenage>/tools
func Dir() string {
	if v := os.Getenv("CAREENAGE_TOOLS"); v != "" {
		return v
	}
	if v := os.Getenv("CAREENAGE_HOME"); v != "" {
		return filepath.Join(v, "tools")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".careenage", "tools")
	}
	return filepath.Join(home, ".careenage", "tools")
}

// Path is where a tool's binary lives once installed.
func Path(name, version string) string {
	return filepath.Join(Dir(), name+"-"+version, name)
}

// Ensure returns the path to the named tool's binary, installing it first if it
// is not already present and verified.
func Ensure(ctx context.Context, name string) (string, error) {
	pin, err := PinFor(name)
	if err != nil {
		return "", err
	}
	bin := Path(pin.Name, pin.Version)
	if ok, err := verified(bin, pin.SHA256); err != nil {
		return "", err
	} else if ok {
		return bin, nil
	}
	if err := install(ctx, pin); err != nil {
		return "", err
	}
	if ok, err := verified(bin, pin.SHA256); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("installed %s does not match its pin", name)
	}
	return bin, nil
}

// Status reports whether a tool is installed and still matches its pin. A binary
// that is present but unverified counts as missing, because an unverified binary
// is not something this tool will run.
func Status(name string) (bool, error) {
	pin, err := PinFor(name)
	if err != nil {
		return false, err
	}
	return verified(Path(pin.Name, pin.Version), pin.SHA256)
}

// verified reports whether bin exists and its sidecar pin file records sha.
func verified(bin, sha string) (bool, error) {
	if _, err := os.Stat(bin); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("stat %s: %w", bin, err)
	}
	raw, err := os.ReadFile(bin + ".sha256")
	if err != nil {
		// A binary with no sidecar cannot be shown to match its pin, so it is
		// treated as absent and reinstalled.
		return false, nil
	}
	return strings.TrimSpace(string(raw)) == sha, nil
}

// install downloads pin, verifies the digest, and extracts the binary next to a
// sidecar file recording the digest it was verified against.
func install(ctx context.Context, pin Pin) error {
	dest := filepath.Dir(Path(pin.Name, pin.Version))
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("create tools dir: %w", err)
	}
	body, err := fetch(ctx, pin.URL)
	if err != nil {
		// A download failure is transient: it says nothing about the code under
		// test, and CI may retry it. Nothing is installed, so nothing can be
		// mistaken for a verified tool.
		return exitcode.Transientf("download %s: %v", pin.URL, err)
	}
	sum := sha256.Sum256(body)
	if got := hex.EncodeToString(sum[:]); got != pin.SHA256 {
		return fmt.Errorf("refusing %s: downloaded artifact has sha256 %s, pin says %s", pin.Name, got, pin.SHA256)
	}
	bin := Path(pin.Name, pin.Version)
	if err := extract(body, pin.Name, bin); err != nil {
		return err
	}
	if err := os.WriteFile(bin+".sha256", []byte(pin.SHA256+"\n"), 0o644); err != nil {
		return fmt.Errorf("write pin record: %w", err)
	}
	return nil
}

// fetch reads a URL into memory. Every download is bounded by a timeout.
func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// extract writes the named binary out of a gzip'd tar archive.
func extract(archive []byte, name, dest string) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("read %s archive: %w", name, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("archive for %s contains no %q binary", name, name)
		}
		if err != nil {
			return fmt.Errorf("read %s archive: %w", name, err)
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != name {
			continue
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return fmt.Errorf("create %s: %w", dest, err)
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return fmt.Errorf("write %s: %w", dest, err)
		}
		return out.Close()
	}
}
