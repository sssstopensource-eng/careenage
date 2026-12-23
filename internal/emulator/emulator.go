// Package emulator is the thin seam between careenage and the AWS emulator.
//
// Checks never talk to the emulator directly: they go through this interface,
// which owns the endpoint, the dummy credentials, the IAM users and policies,
// and the image digest. Only floci is implemented in v1; MiniStack or Moto could
// be added behind the same interface.
package emulator

import "context"

// Credentials are the emulator's dummy pair. They are not secrets.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
}

// IAMPolicy is a policy a bed asks the emulator to create.
type IAMPolicy struct {
	Name     string
	Document string
}

// IAMUser is a scoped identity the emulator creates for a controller.
type IAMUser struct {
	Name       string
	PolicyName string
}

// Seam is the one interface through which checks reach the AWS emulator.
type Seam interface {
	// Endpoint is the base URL reachable from inside the cluster, e.g.
	// http://bed1-floci:4566.
	Endpoint() string
	// HostEndpoint is the base URL reachable from the host, for tools run
	// outside the cluster.
	HostEndpoint() string
	// Credentials are the dummy pair.
	Credentials() Credentials
	// ImageDigest is the pinned emulator image reference, recorded by the
	// fidelity registry.
	ImageDigest() string
	// Start brings the emulator up with IAM enforcement on.
	Start(ctx context.Context) error
	// Stop tears it down.
	Stop(ctx context.Context) error
	// EnforcementEnabled reports whether the emulator's own startup banner
	// confirms IAM policy enforcement is active. This reads the system under
	// test rather than trusting the config we sent.
	EnforcementEnabled(ctx context.Context) (bool, error)
	// EnsureUser idempotently creates an IAM user with the given policy
	// attached, and returns its access key. The policy grants only what the
	// user needs, so a controller running as this user is denied outside its
	// grant.
	EnsureUser(ctx context.Context, user IAMUser, policy IAMPolicy) (Credentials, error)
}
