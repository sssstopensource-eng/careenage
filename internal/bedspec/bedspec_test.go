package bedspec

import (
	"path/filepath"
	"testing"

	"github.com/forrestthomas/careenage/internal/substrate"
)

func TestLoadExampleBed(t *testing.T) {
	s, err := Load(filepath.Join("..", "..", "configs", "example-bed.yaml"))
	if err != nil {
		t.Fatalf("load example bed: %v", err)
	}
	if s.Name != "platform" || s.Kubernetes.Minor != "1.37" {
		t.Fatalf("unexpected spec: %+v", s)
	}
	if !s.Registries.Mirror {
		t.Error("example bed should enable the registry mirror")
	}
	if len(s.Emulator.IAM.Users) != 1 || s.Emulator.IAM.Users[0].Name != "sqs-controller" {
		t.Fatalf("example bed IAM users = %+v", s.Emulator.IAM.Users)
	}
	if s.Emulator.IAM.Users[0].Policy.Name == "" || s.Emulator.IAM.Users[0].Policy.Document == "" {
		t.Error("scoped user must have a policy name and document")
	}
	if len(s.Addons) != 4 {
		t.Fatalf("example bed addons = %+v", s.Addons)
	}
	if s.Addons[1].Name != "ack-sqs" || s.Addons[1].Credentials != "sqs-controller" {
		t.Errorf("sqs addon should run as the scoped user: %+v", s.Addons[1])
	}
}

func TestExpand(t *testing.T) {
	s := &Spec{
		Name:       "b",
		Kubernetes: Kubernetes{Minor: "1.37"},
		Nodes: []Node{
			{Role: substrate.RoleControlPlane, Count: 1, Schedulable: true},
			{Role: substrate.RoleWorker, Count: 3, Zones: []string{"a", "b"}},
		},
		Registries: Registries{Mirror: true},
	}
	out := s.Expand("registry.acme.example")

	if out.Name != "b" || out.Minor != "1.37" {
		t.Fatalf("expand name/minor: %+v", out)
	}
	if len(out.Nodes) != 4 {
		t.Fatalf("node count = %d, want 4", len(out.Nodes))
	}
	if out.Nodes[0].Role != substrate.RoleControlPlane || !out.Nodes[0].Schedulable {
		t.Errorf("node 0 = %+v", out.Nodes[0])
	}
	// Zones assigned round-robin: a, b, a.
	if out.Nodes[1].Zone != "a" || out.Nodes[2].Zone != "b" || out.Nodes[3].Zone != "a" {
		t.Errorf("zones = %q %q %q", out.Nodes[1].Zone, out.Nodes[2].Zone, out.Nodes[3].Zone)
	}
	if out.RegistryMirror == nil || out.RegistryMirror.Host != "registry.acme.example" {
		t.Errorf("registry mirror = %+v", out.RegistryMirror)
	}
}

func TestExpandKWOK(t *testing.T) {
	s := &Spec{
		Name:       "mixed",
		Kubernetes: Kubernetes{Minor: "1.37"},
		Nodes: []Node{
			{Role: substrate.RoleControlPlane, Count: 1},
			{Role: substrate.RoleWorker, Count: 2, Zones: []string{"a", "b"}},
			{Role: substrate.RoleKWOK, Count: 3, Zones: []string{"c", "d"}},
		},
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("a mixed kind+kwok bed must validate: %v", err)
	}
	out := s.Expand("registry.acme.example")
	if len(out.Nodes) != 6 {
		t.Fatalf("node count = %d, want 6", len(out.Nodes))
	}
	kwok := out.NodesByRole(substrate.RoleKWOK)
	if len(kwok) != 3 {
		t.Fatalf("kwok nodes = %d, want 3", len(kwok))
	}
	// Zones are assigned round-robin across the expanded kwok nodes: c, d, c.
	if kwok[0].Zone != "c" || kwok[1].Zone != "d" || kwok[2].Zone != "c" {
		t.Errorf("kwok zones = %q %q %q, want c d c", kwok[0].Zone, kwok[1].Zone, kwok[2].Zone)
	}
	if got := out.NodesByRole(substrate.RoleWorker); len(got) != 2 {
		t.Errorf("worker nodes = %d, want 2", len(got))
	}
}

func TestValidateRefusesBadSpecs(t *testing.T) {
	base := func() *Spec {
		return &Spec{
			Name:       "b",
			Kubernetes: Kubernetes{Minor: "1.37"},
			Nodes:      []Node{{Role: substrate.RoleControlPlane, Count: 1}, {Role: substrate.RoleWorker, Count: 1}},
		}
	}
	cases := map[string]func(*Spec){
		"no name":               func(s *Spec) { s.Name = "" },
		"no minor":              func(s *Spec) { s.Kubernetes.Minor = "" },
		"two control-plane":     func(s *Spec) { s.Nodes[0].Count = 2 },
		"no workers":            func(s *Spec) { s.Nodes = s.Nodes[:1] },
		"unknown role":          func(s *Spec) { s.Nodes[1].Role = "banana" },
		"kwok only, no workers": func(s *Spec) { s.Nodes[1].Role = "kwok" },
		"bad taint effect": func(s *Spec) {
			s.Nodes[1].Taints = []Taint{{Key: "k", Effect: "Nope"}}
		},
		"unknown addon": func(s *Spec) { s.Addons = []Addon{{Name: "ack-ec2"}} },
		"addon with undeclared credentials": func(s *Spec) {
			s.Addons = []Addon{{Name: "ack-sqs", Credentials: "nobody"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := base()
			mutate(s)
			if err := s.Validate(); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
}
