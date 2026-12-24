package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/fidelity"
)

// DriftKind classifies a difference between a manifest and a live environment.
type DriftKind string

const (
	// DriftCRDMissing: the manifest lists a CRD the live environment does not
	// serve.
	DriftCRDMissing DriftKind = "crd-missing"
	// DriftCRDAdded: the live environment serves a CRD the manifest does not
	// list.
	DriftCRDAdded DriftKind = "crd-added"
	// DriftCRDChanged: same CRD, different schema hash.
	DriftCRDChanged DriftKind = "crd-changed"
	// DriftMinor: the Kubernetes minor differs.
	DriftMinor DriftKind = "kubernetes-minor"
)

// Drift is one difference. Allowed is set only when an allowlist entry with a
// reason covers it; an allowlisted drift is reported but does not fail the run.
type Drift struct {
	Kind    DriftKind
	Name    string
	Want    string
	Got     string
	Allowed bool
	Reason  string
}

// String renders a drift for a log line.
func (d Drift) String() string {
	line := fmt.Sprintf("%s %s: manifest %q, live %q", d.Kind, d.Name, d.Want, d.Got)
	if d.Allowed {
		line += fmt.Sprintf(" [allowlisted: %s]", d.Reason)
	}
	return line
}

// AllowEntry accepts one named difference, with a reason. A reason is required:
// an allowlist entry nobody can justify is how a real drift gets hidden.
type AllowEntry struct {
	CRD    string `yaml:"crd"`
	Reason string `yaml:"reason"`
}

// Allowlist is the set of accepted differences.
type Allowlist struct {
	Version int          `yaml:"version"`
	Allow   []AllowEntry `yaml:"allow"`
}

// Empty is an allowlist that accepts nothing.
func Empty() *Allowlist { return &Allowlist{Version: Version} }

// LoadAllowlist reads and validates an allowlist file. Every entry must name a
// difference and give a reason.
func LoadAllowlist(path string) (*Allowlist, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read allowlist %s: %w", path, err)
	}
	var a Allowlist
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("parse allowlist %s: %w", path, err)
	}
	for i, e := range a.Allow {
		if strings.TrimSpace(e.CRD) == "" {
			return nil, fmt.Errorf("allowlist %s: entry %d names no CRD", path, i)
		}
		if strings.TrimSpace(e.Reason) == "" {
			return nil, fmt.Errorf("allowlist %s: entry for %q has no reason", path, e.CRD)
		}
	}
	return &a, nil
}

// Reason returns the reason a name is allowlisted, if it is.
func (a *Allowlist) Reason(name string) (string, bool) {
	if a == nil {
		return "", false
	}
	for _, e := range a.Allow {
		if e.CRD == name {
			return e.Reason, true
		}
	}
	return "", false
}

// Check compares a live source against a manifest and returns every difference.
//
// The comparison is CRD-centric by design: the manifest records a bed's node
// topology and the Kubernetes minor for the record, but a bed deliberately
// reproduces topology only where behaviour depends on it, so node counts are
// NOT a drift. What must match is the CRD surface - the schemas an admission
// policy or a controller actually validates against - and the serving minor.
//
// A run where neither side lists a CRD saw nothing, and returns RUN INVALID
// (exit 2) rather than an empty, green comparison.
func Check(ctx context.Context, manifest *Manifest, src Source, allow *Allowlist) ([]Drift, error) {
	live, err := src.CRDs(ctx)
	if err != nil {
		return nil, err
	}
	liveMinor, err := src.KubernetesMinor(ctx)
	if err != nil {
		return nil, err
	}
	if len(manifest.CRDs) == 0 && len(live) == 0 {
		return nil, exitcode.Invalidf("drift: neither the manifest nor the live environment lists a CRD")
	}

	var out []Drift
	want := map[string]fidelity.CRDInfo{}
	for _, c := range manifest.CRDs {
		want[c.Name] = c
	}
	have := map[string]fidelity.CRDInfo{}
	for _, c := range live {
		have[c.Name] = c
	}

	for _, name := range sortedNames(want) {
		w, h := want[name], have[name]
		if _, ok := have[name]; !ok {
			out = append(out, allow.mark(Drift{Kind: DriftCRDMissing, Name: name, Want: w.Hash, Got: ""}))
			continue
		}
		if w.Hash != h.Hash {
			out = append(out, allow.mark(Drift{Kind: DriftCRDChanged, Name: name, Want: w.Hash, Got: h.Hash}))
		}
	}
	for _, name := range sortedNames(have) {
		if _, ok := want[name]; !ok {
			out = append(out, allow.mark(Drift{Kind: DriftCRDAdded, Name: name, Want: "", Got: have[name].Hash}))
		}
	}
	if manifest.KubernetesMinor != "" && liveMinor != manifest.KubernetesMinor {
		out = append(out, allow.mark(Drift{Kind: DriftMinor, Name: "kubernetes", Want: manifest.KubernetesMinor, Got: liveMinor}))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// mark records an allowlist reason on a drift, if one applies.
func (a *Allowlist) mark(d Drift) Drift {
	if reason, ok := a.Reason(d.Name); ok {
		d.Allowed = true
		d.Reason = reason
	}
	return d
}

// Unallowed returns the drifts not covered by the allowlist. A run fails when
// this is non-empty.
func Unallowed(drifts []Drift) []Drift {
	var out []Drift
	for _, d := range drifts {
		if !d.Allowed {
			out = append(out, d)
		}
	}
	return out
}

func sortedNames(m map[string]fidelity.CRDInfo) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
