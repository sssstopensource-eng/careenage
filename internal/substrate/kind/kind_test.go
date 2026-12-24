package kind

import (
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/substrate"
)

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

func TestBuildConfigRegistryMirror(t *testing.T) {
	spec := substrate.Spec{
		Name:           "bed1",
		Nodes:          []substrate.Node{{Role: substrate.RoleControlPlane, Schedulable: true}},
		RegistryMirror: &substrate.RegistryMirror{Host: "registry.acme.example"},
	}
	cfg := buildConfig(spec, "kindest/node:v1.37.0", "bed1-registry:5000")
	if len(cfg.ContainerdConfigPatches) != 1 {
		t.Fatalf("containerd patches = %d, want 1", len(cfg.ContainerdConfigPatches))
	}
	p := cfg.ContainerdConfigPatches[0]
	if !strings.Contains(p, `registry.mirrors."registry.acme.example"`) ||
		!strings.Contains(p, `endpoint = ["http://bed1-registry:5000"]`) {
		t.Errorf("mirror patch = %q", p)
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
