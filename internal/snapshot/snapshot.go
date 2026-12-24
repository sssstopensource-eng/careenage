// Package snapshot captures a versioned, schema-validated manifest of a REAL
// environment - its Kubernetes minor, its CRDs, its controllers (fingerprinted
// by CRD schema) and its node topology - and checks a bed against that manifest
// for drift.
//
// Two rules shape it:
//
//   - The capture is the ONLY code allowed to touch a real kubeconfig context.
//     It reads through a read-only execx.Guard: reads only, and never Secrets,
//     pod specs or logs. Access is gated by the org config's readOnlyContexts
//     allowlist, and an empty allowlist refuses everything.
//   - The drift check compares only against a committed manifest, never against
//     a live environment, so it can run with no real access at all. Accepted
//     differences live in an allowlist whose every entry carries a reason.
//
// The manifest is deliberately the same shape the fidelity registry already
// uses for a bed's CRDs (fidelity.CRDInfo / fidelity.CRDSchemaHash), so a
// fingerprint taken from a real environment and one taken from a bed are
// directly comparable.
package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/fidelity"
)

// Version is the manifest format version. A manifest whose version this code
// does not know is refused rather than best-effort parsed: a format change that
// silently drops a field would make the drift check pass on less than it read.
const Version = 1

// Manifest is a versioned description of a real environment.
type Manifest struct {
	Version         int                `yaml:"version" json:"version"`
	Context         string             `yaml:"context" json:"context"`
	KubernetesMinor string             `yaml:"kubernetes_minor" json:"kubernetes_minor"`
	CRDs            []fidelity.CRDInfo `yaml:"crds" json:"crds"`
	Controllers     []Controller       `yaml:"controllers" json:"controllers"`
	Topology        Topology           `yaml:"topology" json:"topology"`
	Policies        []Policy           `yaml:"policies,omitempty" json:"policies,omitempty"`
}

// Controller pins a controller by the hash of the CRD schema it serves, for
// controllers that publish no version. The fingerprint is a
// fidelity.CRDSchemaHash, so it is comparable to a bed's CRD calibration.
type Controller struct {
	// Name is the controller's API group.
	Name string `yaml:"name" json:"name"`
	// CRD is the CRD whose schema was fingerprinted.
	CRD string `yaml:"crd" json:"crd"`
	// Fingerprint is the CRD schema hash.
	Fingerprint string `yaml:"fingerprint" json:"fingerprint"`
	// Release is the upstream release this fingerprint was matched to, when
	// one is known. Empty means "not matched", which is honest: a fingerprint
	// with no matching release is still a stable identity.
	Release string `yaml:"release,omitempty" json:"release,omitempty"`
}

// Topology is the node shape recorded from the environment.
type Topology struct {
	Nodes int      `yaml:"nodes" json:"nodes"`
	Zones []string `yaml:"zones" json:"zones"`
}

// Policy is one admission policy the environment serves.
type Policy struct {
	Kind string `yaml:"kind" json:"kind"`
	Name string `yaml:"name" json:"name"`
}

// Source reads the facts a snapshot is made of. LiveSource is the only
// implementation that talks to a cluster.
type Source interface {
	// Context is the kubeconfig context being read.
	Context() string
	KubernetesMinor(ctx context.Context) (string, error)
	CRDs(ctx context.Context) ([]fidelity.CRDInfo, error)
	Topology(ctx context.Context) (Topology, error)
	Policies(ctx context.Context) ([]Policy, error)
}

// LiveSource reads a snapshot through a guarded, read-only kubectl path.
type LiveSource struct {
	// Guard MUST be a read-only guard (execx.Guard.ReadOnly): it is the only
	// thing standing between a capture and a real cluster.
	Guard *execx.Guard
	// ContextName is the kubeconfig context being read.
	ContextName string
}

// Context implements Source.
func (s LiveSource) Context() string { return s.ContextName }

// KubernetesMinor implements Source. The minor is read from the API server's
// own version report, never from a config value.
func (s LiveSource) KubernetesMinor(ctx context.Context) (string, error) {
	raw, err := s.Guard.Kubectl(ctx, "version", "-o", "json")
	if err != nil {
		return "", fmt.Errorf("read server version: %w", err)
	}
	var v struct {
		ServerVersion struct {
			Major string `json:"major"`
			Minor string `json:"minor"`
		} `json:"serverVersion"`
	}
	if err := jsonUnmarshal(raw, &v); err != nil {
		return "", fmt.Errorf("parse server version: %w", err)
	}
	major := strings.TrimLeft(v.ServerVersion.Major, "v")
	minor := strings.TrimRight(v.ServerVersion.Minor, "+")
	if major == "" || minor == "" {
		return "", fmt.Errorf("server version report has no minor")
	}
	return major + "." + minor, nil
}

// CRDs implements Source.
func (s LiveSource) CRDs(ctx context.Context) ([]fidelity.CRDInfo, error) {
	raw, err := s.Guard.Kubectl(ctx, "get", "crds", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("read crds: %w", err)
	}
	return fidelity.CRDInfosFromList(raw)
}

// Topology implements Source.
func (s LiveSource) Topology(ctx context.Context) (Topology, error) {
	raw, err := s.Guard.Kubectl(ctx, "get", "nodes", "-o", "json")
	if err != nil {
		return Topology{}, fmt.Errorf("read nodes: %w", err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := jsonUnmarshal(raw, &list); err != nil {
		return Topology{}, fmt.Errorf("parse nodes: %w", err)
	}
	zones := map[string]bool{}
	var zs []string
	for _, n := range list.Items {
		z := n.Metadata.Labels["topology.kubernetes.io/zone"]
		if z != "" && !zones[z] {
			zones[z] = true
			zs = append(zs, z)
		}
	}
	sort.Strings(zs)
	return Topology{Nodes: len(list.Items), Zones: zs}, nil
}

// Policies implements Source. It records ValidatingAdmissionPolicies and
// ValidatingWebhookConfigurations. A cluster that does not serve a type is
// recorded with none of that type; any OTHER read error is fatal, because a
// failed read is not an empty result.
func (s LiveSource) Policies(ctx context.Context) ([]Policy, error) {
	var out []Policy
	reads := []struct {
		resource string
		kind     string
	}{
		{"validatingadmissionpolicies", "ValidatingAdmissionPolicy"},
		{"validatingwebhookconfigurations", "ValidatingWebhookConfiguration"},
	}
	for _, r := range reads {
		raw, err := s.Guard.Kubectl(ctx, "get", r.resource, "-o", "json")
		if err != nil {
			if isMissingResource(err) {
				continue
			}
			return nil, fmt.Errorf("read %s: %w", r.resource, err)
		}
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := jsonUnmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("parse %s: %w", r.resource, err)
		}
		for _, it := range list.Items {
			if it.Metadata.Name != "" {
				out = append(out, Policy{Kind: r.kind, Name: it.Metadata.Name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// isMissingResource reports whether an error means the API server does not serve
// the requested resource TYPE (as opposed to a read that failed). Only the
// former may be treated as "none of this kind".
func isMissingResource(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "doesn't have a resource type") ||
		strings.Contains(msg, "the server could not find the requested resource")
}

// Capture reads a manifest from a source.
//
// It carries the same "saw nothing" rule the rest of careenage does: a capture
// that read no CRDs and no nodes is not a small manifest, it is a capture that
// did not happen, and it is refused rather than written.
func Capture(ctx context.Context, src Source) (*Manifest, error) {
	minor, err := src.KubernetesMinor(ctx)
	if err != nil {
		return nil, err
	}
	crds, err := src.CRDs(ctx)
	if err != nil {
		return nil, err
	}
	topo, err := src.Topology(ctx)
	if err != nil {
		return nil, err
	}
	policies, err := src.Policies(ctx)
	if err != nil {
		return nil, err
	}
	if len(crds) == 0 {
		return nil, fmt.Errorf("capture read no CRDs: refusing to write a manifest that saw nothing")
	}
	if topo.Nodes == 0 {
		return nil, fmt.Errorf("capture read no nodes: refusing to write a manifest that saw nothing")
	}
	return &Manifest{
		Version:         Version,
		Context:         src.Context(),
		KubernetesMinor: minor,
		CRDs:            crds,
		Controllers:     Controllers(crds),
		Topology:        topo,
		Policies:        policies,
	}, nil
}

// Controllers fingerprints each CRD's controller by its schema hash. The
// controller's name is the API group the CRD belongs to; its identity is the
// hash, so a schema change is a controller change even when no version is
// published anywhere.
func Controllers(crds []fidelity.CRDInfo) []Controller {
	out := make([]Controller, 0, len(crds))
	for _, c := range crds {
		out = append(out, Controller{
			Name:        groupOf(c.Name),
			CRD:         c.Name,
			Fingerprint: c.Hash,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CRD < out[j].CRD })
	return out
}

// groupOf returns the API group of a CRD name ("<plural>.<group>").
func groupOf(crdName string) string {
	if i := strings.Index(crdName, "."); i >= 0 {
		return crdName[i+1:]
	}
	return crdName
}

// Load reads a manifest from path and validates it against the schema. A
// manifest whose version this code does not know is refused: parsing it
// best-effort would let the drift check pass on less than it read.
func Load(path, schemaPath string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	schemaRaw, err := os.ReadFile(schemaPath)
	if err != nil {
		return nil, fmt.Errorf("read manifest schema %s: %w", schemaPath, err)
	}
	if err := fidelity.ValidateAgainstSchema(raw, schemaRaw); err != nil {
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if m.Version != Version {
		return nil, fmt.Errorf("manifest %s is version %d, this build reads version %d", path, m.Version, Version)
	}
	return &m, nil
}

// Marshal renders a manifest as YAML.
func Marshal(m *Manifest) ([]byte, error) {
	raw, err := yaml.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("render manifest: %w", err)
	}
	return raw, nil
}

// jsonUnmarshal is json.Unmarshal under a shorter name, kept out of the way of
// the many call sites above.
func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }
