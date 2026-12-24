package kind

import (
	"context"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// TestEnsureDockerNetworkIsIdempotent pins both branches of the fix for the
// first CI failure the proofs matrix found: a bed with a registry mirror must
// come up on a host that has NEVER run kind (a fresh runner, where the kind
// network does not exist yet) as well as on one that has (every dev machine).
//
// It uses a network name of its own, so it never touches the real `kind` network
// that a running cluster may be attached to.
func TestEnsureDockerNetworkIsIdempotent(t *testing.T) {
	ctx := context.Background()
	if _, err := execx.Command(ctx, "docker", "version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("docker is not available")
	}
	name := "careenage-test-network"
	t.Cleanup(func() { _, _ = execx.Command(ctx, "docker", "network", "rm", name) })
	// Start from a known state: it must not be there.
	_, _ = execx.Command(ctx, "docker", "network", "rm", name)

	// The create branch: nothing to attach to yet.
	if err := ensureDockerNetwork(ctx, name); err != nil {
		t.Fatalf("ensure on a missing network: %v", err)
	}
	// The already-exists branch. Without it the second call would fail on the
	// network the first call just made.
	if err := ensureDockerNetwork(ctx, name); err != nil {
		t.Fatalf("ensure on an existing network: %v", err)
	}
	if _, err := execx.Command(ctx, "docker", "network", "inspect", name); err != nil {
		t.Fatalf("the network is not there after ensure: %v", err)
	}
}

func TestBuildConfigNodesZonesTaints(t *testing.T) {
	spec := substrate.Spec{
		Name:  "bed1",
		Minor: "1.37",
		Nodes: []substrate.Node{
			{Role: substrate.RoleControlPlane, Schedulable: true},
			{Role: substrate.RoleWorker, Zone: "a"},
			{Role: substrate.RoleWorker, Zone: "b",
				Taints: []substrate.Taint{{Key: "dedicated", Value: "platform", Effect: "NoSchedule"}}},
		},
	}
	cfg := buildConfig(spec, "kindest/node:v1.37.0", "")

	if len(cfg.Nodes) != 3 {
		t.Fatalf("node count = %d, want 3", len(cfg.Nodes))
	}
	// Control plane is schedulable -> taints: [] patch present.
	if got := cfg.Nodes[0].KubeadmConfigPatches; len(got) != 1 || !strings.Contains(got[0], "taints: []") {
		t.Errorf("control-plane patch = %v, want a taints: [] patch", got)
	}
	if cfg.Nodes[1].Labels["topology.kubernetes.io/zone"] != "a" {
		t.Errorf("worker 0 zone = %q", cfg.Nodes[1].Labels["topology.kubernetes.io/zone"])
	}
	// Tainted worker uses a JoinConfiguration patch.
	patch := cfg.Nodes[2].KubeadmConfigPatches
	if len(patch) != 1 || !strings.Contains(patch[0], "kind: JoinConfiguration") ||
		!strings.Contains(patch[0], "key: dedicated") {
		t.Errorf("tainted worker patch = %v", patch)
	}
}

// TestBuildConfigRegistryMirror pins what the nodes are told to use: the cache,
// for the org's own host and for every upstream the cache holds.
//
// The two endpoint SHAPES differ on purpose and the difference is load-bearing.
// containerd appends /v2 only to an endpoint whose path is empty, and the cache
// stores each upstream under a host-named prefix, so an upstream mirror must
// carry /v2/<host> or the node asks the cache for a path it does not serve.
func TestBuildConfigRegistryMirror(t *testing.T) {
	spec := substrate.Spec{
		Name:           "bed1",
		Nodes:          []substrate.Node{{Role: substrate.RoleControlPlane, Schedulable: true}},
		RegistryMirror: &substrate.RegistryMirror{Host: "registry.acme.example"},
	}
	cfg := buildConfig(spec, "kindest/node:v1.37.0", "careenage-cache:5000")

	joined := strings.Join(cfg.ContainerdConfigPatches, "\n")
	if want := `registry.mirrors."registry.acme.example"`; !strings.Contains(joined, want) {
		t.Errorf("no mirror for the org host; patches = %q", joined)
	}
	if want := `endpoint = ["http://careenage-cache:5000"]`; !strings.Contains(joined, want) {
		t.Errorf("the org host must use the cache root, want %q in %q", want, joined)
	}
	for _, u := range cacheUpstreams() {
		want := `endpoint = ["http://careenage-cache:5000/v2/` + u.Host + `"]`
		if !strings.Contains(joined, want) {
			t.Errorf("no host-prefixed mirror for %s, want %q", u.Host, want)
		}
		if !strings.Contains(joined, `registry.mirrors."`+u.Host+`"`) {
			t.Errorf("no mirror section for %s", u.Host)
		}
	}
}

// TestBuildConfigWithoutMirrorTouchesNothing: a bed that does not ask for the
// mirror must not have its containerd rewritten, so a bed can still be brought up
// on a host where the cache is not wanted.
func TestBuildConfigWithoutMirrorTouchesNothing(t *testing.T) {
	spec := substrate.Spec{
		Name:  "bed1",
		Nodes: []substrate.Node{{Role: substrate.RoleControlPlane, Schedulable: true}},
	}
	cfg := buildConfig(spec, "kindest/node:v1.37.0", "")
	if n := len(cfg.ContainerdConfigPatches); n != 0 {
		t.Errorf("containerd patches = %d, want 0 without a mirror", n)
	}
}

func TestBuildConfigSkipsKWOKNodes(t *testing.T) {
	spec := substrate.Spec{
		Name:  "mixed",
		Minor: "1.37",
		Nodes: []substrate.Node{
			{Role: substrate.RoleControlPlane},
			{Role: substrate.RoleWorker, Zone: "a"},
			{Role: substrate.RoleKWOK, Zone: "c"},
			{Role: substrate.RoleKWOK, Zone: "d"},
		},
	}
	cfg := buildConfig(spec, "kindest/node:v1.37.0", "")
	// KWOK nodes are Node objects, not containers: they must NOT appear in the
	// kind cluster config, or kind would try to make a container for each.
	if len(cfg.Nodes) != 2 {
		t.Fatalf("kind nodes = %d, want 2 (the control plane and the worker)", len(cfg.Nodes))
	}
}

func TestMinorOfImage(t *testing.T) {
	cases := map[string]string{
		"kindest/node:v1.37.0@sha256:abc": "1.37",
		"kindest/node:v1.31.4":            "1.31",
		"garbage":                         "",
	}
	for in, want := range cases {
		if got := minorOfImage(in); got != want {
			t.Errorf("minorOfImage(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestVersionSkewHint pins the sentence appended to a failed `kind load`.
//
// The failure it explains ("unknown containerd config version: 4 (supported
// versions: 2 and 3)") names neither kind nor a version, so without this the
// cause - two kind installations of different versions - has to be rediscovered
// from scratch. It is only a HINT: it never refuses, because a newer binary than
// the library is fine.
func TestVersionSkewHint(t *testing.T) {
	if hint := versionSkewHint("v0.33.0", "v0.33.0"); hint != "" {
		t.Errorf("matching versions are not a skew, got %q", hint)
	}
	if hint := versionSkewHint("", "v0.33.0"); hint != "" {
		t.Errorf("an unreadable binary version must not be reported as a skew, got %q", hint)
	}
	if hint := versionSkewHint("v0.31.0", ""); hint != "" {
		t.Errorf("with no module version there is nothing to compare, got %q", hint)
	}
	hint := versionSkewHint("v0.31.0", "v0.33.0")
	for _, want := range []string{"v0.31.0", "v0.33.0"} {
		if !strings.Contains(hint, want) {
			t.Errorf("the hint must name %s, got %q", want, hint)
		}
	}
}

// TestModuleKindVersionComesFromTheBuild: the version careenage compares the PATH
// binary against must be read from the build, not written down, or it can drift
// from go.mod - which is the very class of bug the hint exists to expose.
func TestModuleKindVersionComesFromTheBuild(t *testing.T) {
	got := moduleKindVersion()
	if got == "" {
		t.Fatal("moduleKindVersion() found no sigs.k8s.io/kind in the build info")
	}
	if !strings.HasPrefix(got, "v") {
		t.Errorf("moduleKindVersion() = %q, want a version like v0.33.0", got)
	}
}
