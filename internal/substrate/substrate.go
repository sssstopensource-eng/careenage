// Package substrate is the single abstraction over "where a bed's cluster
// lives". Every guard is written against this interface, never against kind
// directly, so a different backend (for example a floci k3s-backed EKS
// substrate) could be added later without touching the guards.
//
// The interface deliberately leaks no kind-specific types.
package substrate

import "context"

// Spec is the neutral, substrate-independent description of a bed's cluster.
// It is data: the bed lifecycle reads it, the substrate translates it.
type Spec struct {
	// Name is the bed name; it is also the cluster name.
	Name string
	// Minor is the Kubernetes minor to build, e.g. "1.37". kind creates each
	// minor fresh; there is no in-place control-plane upgrade.
	Minor string
	// ControlPlaneSchedulable lets a worker workload land on the control
	// plane, matching environments that schedule there.
	ControlPlaneSchedulable bool
	// Workers is the number of worker nodes (excluding the control plane).
	Workers int
	// Zones are node zone labels to spread across, e.g. ["a", "b", "c"].
	Zones []string
	// NodeImage is the node image, pinned by digest.
	NodeImage string
	// RegistryMirror, when set, runs a local registry that mirrors Host so that
	// values files naming the production host apply unchanged.
	RegistryMirror *RegistryMirror
}

// RegistryMirror describes the local registry that stands in for the production
// registry host.
type RegistryMirror struct {
	// Host is the production registry host values files name verbatim.
	Host string
	// Upstream is where the local registry pulls from, e.g.
	// "registry-1.docker.io".
	Upstream string
}

// Identity is a substrate's self-description: everything the guard needs to
// decide whether a run may touch this cluster. The node list and the server
// minor live here rather than in separate calls because the guard always needs
// them together.
type Identity struct {
	Name      string
	ServerURL string
	Nodes     []string
	Minor     string
}

// Substrate creates, destroys and describes clusters. Implementations must
// never read or write the shared ~/.kube/config and must never switch the shared
// current context: kubeconfig is always returned as a private per-bed path.
type Substrate interface {
	// Create brings up the cluster described by spec and returns its identity.
	Create(ctx context.Context, spec Spec) (Identity, error)
	// Destroy removes the cluster. There is no "delete inside the cluster":
	// a clean start means destroy and recreate.
	Destroy(ctx context.Context, name string) error
	// KubeconfigPath returns the private kubeconfig path for the bed.
	KubeconfigPath(ctx context.Context, name string) (string, error)
	// Identity returns the live identity of an existing cluster.
	Identity(ctx context.Context, name string) (Identity, error)
	// Exists reports whether the cluster is present.
	Exists(ctx context.Context, name string) (bool, error)
}
