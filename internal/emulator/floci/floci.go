// Package floci implements emulator.Seam on top of floci, the MIT-licensed
// local AWS emulator.
//
// Two things matter here and are easy to get wrong:
//
//   - IAM enforcement is off by default. It is turned on with the single
//     environment variable FLOCI_SERVICES_IAM_ENFORCEMENT_ENABLED; any other
//     spelling is silently ignored and the permissive default stays in place.
//     So Start does not trust the flag it sent: it reads the startup banner
//     back and fails if enforcement is not confirmed.
//   - The emulator must be reachable from inside the cluster. It is attached to
//     the kind docker network and addressed by container name.
package floci

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/forrestthomas/careenage/internal/emulator"
	"github.com/forrestthomas/careenage/internal/execx"
)

const (
	// Image is the emulator image. Pin by digest before relying on fidelity:
	// the fidelity registry records this string.
	Image = "floci/floci:latest"
	// ContainerPort is the port floci listens on inside the container.
	ContainerPort = 4566
	// enforcementBanner is what floci prints when policy enforcement is active.
	// If this is absent, enforcement is off regardless of the flag we sent.
	// floci aligns the banner into columns, so matching normalises whitespace.
	enforcementBanner = "IAM: policy enforcement enabled"
	// kindNetwork is the docker network kind attaches nodes to.
	kindNetwork = "kind"
)

// Emulator is a floci instance for one bed.
type Emulator struct {
	bedName   string
	container string
	hostPort  int
	accountID string
	region    string
	image     string
}

// New describes a floci instance for a bed. hostPort is the loopback port the
// host uses; the in-cluster endpoint always uses the container name. image is
// the pinned emulator image; empty means the default.
func New(bedName string, hostPort int, accountID, region, image string) *Emulator {
	if image == "" {
		image = Image
	}
	return &Emulator{
		bedName:   bedName,
		container: bedName + "-floci",
		hostPort:  hostPort,
		accountID: accountID,
		region:    region,
		image:     image,
	}
}

// Endpoint is the in-cluster base URL.
func (e *Emulator) Endpoint() string {
	return fmt.Sprintf("http://%s:%d", e.container, ContainerPort)
}

// HostEndpoint is the host base URL.
func (e *Emulator) HostEndpoint() string {
	return fmt.Sprintf("http://127.0.0.1:%d", e.hostPort)
}

// Credentials returns the seeded deployer principal's dummy pair.
func (e *Emulator) Credentials() emulator.Credentials {
	return emulator.Credentials{AccessKeyID: "floci", SecretAccessKey: "floci"}
}

// ImageDigest returns the pinned emulator image reference.
func (e *Emulator) ImageDigest() string { return e.image }

// Start runs the emulator with IAM enforcement on, waits for the startup banner,
// and verifies enforcement is actually active.
func (e *Emulator) Start(ctx context.Context) error {
	args := []string{
		"run", "-d", "--rm",
		"--name", e.container,
		"--network", kindNetwork,
		"-p", fmt.Sprintf("127.0.0.1:%d:%d", e.hostPort, ContainerPort),
		"-e", "FLOCI_SERVICES_IAM_ENFORCEMENT_ENABLED=true",
		"-e", "FLOCI_SERVICES_IAM_SEED_DEPLOYER_PRINCIPAL=true",
		"-e", "FLOCI_DEFAULT_ACCOUNT_ID=" + e.accountID,
		"-e", "FLOCI_DEFAULT_REGION=" + e.region,
		e.image,
	}
	if _, err := execx.Command(ctx, "docker", args...); err != nil {
		return fmt.Errorf("start floci: %w", err)
	}
	return e.waitForEnforcement(ctx, 60*time.Second)
}

// Stop removes the emulator container.
func (e *Emulator) Stop(ctx context.Context) error {
	if _, err := execx.Command(ctx, "docker", "rm", "-f", e.container); err != nil {
		return fmt.Errorf("stop floci: %w", err)
	}
	return nil
}

// EnforcementEnabled reads the container logs and reports whether the startup
// banner confirms policy enforcement.
func (e *Emulator) EnforcementEnabled(ctx context.Context) (bool, error) {
	out, err := execx.Command(ctx, "docker", "logs", e.container)
	if err != nil {
		return false, fmt.Errorf("read floci logs: %w", err)
	}
	return enforcementFromLogs(string(out)), nil
}

// enforcementFromLogs reports whether floci's log confirms policy enforcement.
// floci pads the banner into aligned columns ("IAM:       policy enforcement
// enabled"), so whitespace is normalised before matching; a mis-spelled or
// absent banner yields false, never a false pass.
func enforcementFromLogs(logs string) bool {
	normalised := strings.Join(strings.Fields(logs), " ")
	return strings.Contains(normalised, enforcementBanner)
}

// waitForEnforcement polls until the banner appears or the deadline passes.
// Every wait is bounded; nothing blocks forever.
func (e *Emulator) waitForEnforcement(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := e.EnforcementEnabled(ctx)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("floci did not confirm %q within %s; IAM enforcement is NOT active", enforcementBanner, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// HostPortString is a helper for callers building URLs.
func (e *Emulator) HostPortString() string { return strconv.Itoa(e.hostPort) }
