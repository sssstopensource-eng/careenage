// Package bedspec loads the declarative bed spec: the file that says what a bed
// looks like. Beds are data; the core is code. A new bed should mean a new spec
// file, not a new copy of the lifecycle.
//
// Org-specific values (registry host, account ID, region) are NOT here; they
// come from the org config. A bed spec describes topology only.
package bedspec

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/addons"
	"github.com/forrestthomas/careenage/internal/policy"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// Spec is a declarative bed.
type Spec struct {
	// Name is the bed name; it is also the cluster name.
	Name string `yaml:"name"`
	// Kubernetes selects the Kubernetes minor.
	Kubernetes Kubernetes `yaml:"kubernetes"`
	// Nodes declares the cluster's nodes.
	Nodes []Node `yaml:"nodes"`
	// Registries declares registry mirroring.
	Registries Registries `yaml:"registries"`
	// Emulator selects the emulator image.
	Emulator Emulator `yaml:"emulator"`
	// Addons are the add-ons to install after the cluster is up.
	Addons []Addon `yaml:"addons"`
	// Policy is the admission-policy layer to install. Absent means the bed has
	// no policy layer.
	Policy *Policy `yaml:"policy"`
}

// Policy declares the admission-policy layer a bed installs.
//
// A bed selects rules and engines; it never describes a rule. The rules live in
// the core, so two beds cannot enforce subtly different versions of the same
// rule, and an org value a rule needs comes from the org config rather than from
// the bed.
type Policy struct {
	// Rules are the rules to install, by name.
	Rules []string `yaml:"rules"`
	// Engines are the enforcement points to install: vap, gatekeeper, backstop.
	Engines []string `yaml:"engines"`
}

// Addon is one add-on to install.
type Addon struct {
	// Name is the add-on: ack-s3, ack-iam, ack-sqs or kro.
	Name string `yaml:"name"`
	// Credentials is the scoped emulator user the add-on runs as. Empty means
	// the emulator's deployer principal.
	Credentials string `yaml:"credentials"`
}

// Kubernetes selects the control-plane version.
type Kubernetes struct {
	Minor string `yaml:"minor"`
}

// Node declares one or more nodes of a given role.
type Node struct {
	// Role is control-plane, worker, or kwok.
	Role string `yaml:"role"`
	// Count expands this entry into N nodes.
	Count int `yaml:"count"`
	// Zones are assigned round-robin across the expanded nodes.
	Zones []string `yaml:"zones"`
	// Taints are applied to every expanded node.
	Taints []Taint `yaml:"taints"`
	// Schedulable removes the control-plane NoSchedule taint.
	Schedulable bool `yaml:"schedulable"`
}

// Taint is a node taint.
type Taint struct {
	Key    string `yaml:"key"`
	Value  string `yaml:"value"`
	Effect string `yaml:"effect"`
}

// Registries declares registry mirroring.
type Registries struct {
	// Mirror runs a local registry mirroring the org config's registry host, so
	// values files naming that host apply unchanged.
	Mirror bool `yaml:"mirror"`
}

// Emulator selects the emulator image and the IAM identities a bed needs.
// Credentials, account and region come from the org config.
type Emulator struct {
	Image string `yaml:"image"`
	IAM   IAM    `yaml:"iam"`
}

// IAM declares the scoped identities the emulator should create. Each is a user
// with one policy attached: the policy grants only what that controller needs,
// so the controller is denied outside its grant.
type IAM struct {
	Users []IAMUser `yaml:"users"`
}

// IAMUser is one scoped identity.
type IAMUser struct {
	// Name is the IAM user name.
	Name string `yaml:"name"`
	// Policy is attached to the user.
	Policy IAMPolicy `yaml:"policy"`
}

// IAMPolicy is a policy document.
type IAMPolicy struct {
	Name     string `yaml:"name"`
	Document string `yaml:"document"`
}

// Load reads and validates a bed spec from path.
func Load(path string) (*Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read bed spec %s: %w", path, err)
	}
	var s Spec
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // reject typos rather than silently ignoring them
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("parse bed spec %s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("bed spec %s: %w", path, err)
	}
	return &s, nil
}

// Validate enforces the fields a bed cannot come up without, and refuses
// declarations this version cannot honour (so a declared feature is never a
// silent no-op).
func (s *Spec) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("missing required field %q", "name")
	}
	if s.Kubernetes.Minor == "" {
		return fmt.Errorf("missing required field %q", "kubernetes.minor")
	}
	controlPlanes, workers := 0, 0
	for i, n := range s.Nodes {
		if n.Count < 1 {
			return fmt.Errorf("nodes[%d] (%s): count must be at least 1", i, n.Role)
		}
		switch n.Role {
		case substrate.RoleControlPlane:
			controlPlanes += n.Count
			for _, t := range n.Taints {
				if err := validTaint(t); err != nil {
					return fmt.Errorf("nodes[%d]: %w", i, err)
				}
			}
		case substrate.RoleWorker:
			workers += n.Count
			for _, t := range n.Taints {
				if err := validTaint(t); err != nil {
					return fmt.Errorf("nodes[%d]: %w", i, err)
				}
			}
		case substrate.RoleKWOK:
			// A simulated node. It is materialised as a Node object, not a
			// container, so it costs no Docker memory: this is how a bed
			// declares a production-sized topology.
			for _, t := range n.Taints {
				if err := validTaint(t); err != nil {
					return fmt.Errorf("nodes[%d]: %w", i, err)
				}
			}
		default:
			return fmt.Errorf("nodes[%d]: unknown role %q", i, n.Role)
		}
	}
	if controlPlanes != 1 {
		return fmt.Errorf("exactly one control-plane node is required, got %d", controlPlanes)
	}
	if workers == 0 {
		return fmt.Errorf("at least one worker node is required")
	}
	for i, u := range s.Emulator.IAM.Users {
		if u.Name == "" {
			return fmt.Errorf("emulator.iam.users[%d]: missing name", i)
		}
		if u.Policy.Name == "" || u.Policy.Document == "" {
			return fmt.Errorf("emulator.iam.users[%d] (%s): policy needs a name and a document", i, u.Name)
		}
	}
	if err := s.validatePolicy(); err != nil {
		return err
	}
	declared := map[string]bool{}
	for _, u := range s.Emulator.IAM.Users {
		declared[u.Name] = true
	}
	for i, a := range s.Addons {
		if _, err := addons.For(a.Name); err != nil {
			return fmt.Errorf("addons[%d]: %w", i, err)
		}
		if a.Credentials != "" && !declared[a.Credentials] {
			return fmt.Errorf("addons[%d] (%s): credentials %q is not a declared IAM user", i, a.Name, a.Credentials)
		}
	}
	return nil
}

// validatePolicy refuses a policy layer this version cannot honour. A rule no
// declared engine carries, or an engine that does not exist, would install
// something that looks like enforcement and is not.
func (s *Spec) validatePolicy() error {
	if s.Policy == nil {
		return nil
	}
	if len(s.Policy.Rules) == 0 {
		return fmt.Errorf("policy declares no rules")
	}
	if len(s.Policy.Engines) == 0 {
		return fmt.Errorf("policy declares no engines")
	}
	engines := map[policy.Engine]bool{}
	for i, name := range s.Policy.Engines {
		if !policy.ValidEngine(name) {
			return fmt.Errorf("policy.engines[%d]: unknown engine %q", i, name)
		}
		engines[policy.Engine(name)] = true
	}
	for i, name := range s.Policy.Rules {
		rule, err := policy.RuleByName(name)
		if err != nil {
			return fmt.Errorf("policy.rules[%d]: %w", i, err)
		}
		carried := false
		for _, e := range rule.Engines {
			if engines[e] {
				carried = true
			}
		}
		if !carried {
			return fmt.Errorf("policy.rules[%d] (%s): none of the declared engines carries this rule, so it would be a silent no-op", i, name)
		}
	}
	return nil
}

var validEffects = map[string]bool{
	"NoSchedule": true, "PreferNoSchedule": true, "NoExecute": true,
}

func validTaint(t Taint) error {
	if t.Key == "" {
		return fmt.Errorf("taint has no key")
	}
	if !validEffects[t.Effect] {
		return fmt.Errorf("taint %q has invalid effect %q", t.Key, t.Effect)
	}
	return nil
}

// Expand turns the declarative spec into the neutral substrate form: counts are
// expanded, zones assigned round-robin, and the registry mirror's Host filled
// from the org config.
func (s *Spec) Expand(registryHost string) substrate.Spec {
	out := substrate.Spec{Name: s.Name, Minor: s.Kubernetes.Minor}
	for _, n := range s.Nodes {
		for i := 0; i < n.Count; i++ {
			sn := substrate.Node{Role: n.Role, Schedulable: n.Schedulable}
			if len(n.Zones) > 0 {
				sn.Zone = n.Zones[i%len(n.Zones)]
			}
			for _, t := range n.Taints {
				sn.Taints = append(sn.Taints, substrate.Taint{Key: t.Key, Value: t.Value, Effect: t.Effect})
			}
			out.Nodes = append(out.Nodes, sn)
		}
	}
	if s.Registries.Mirror {
		out.RegistryMirror = &substrate.RegistryMirror{Host: registryHost}
	}
	return out
}
