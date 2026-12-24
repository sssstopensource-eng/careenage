// Package fidelity is the registry: one entry per thing the replica claims, with
// how far that claim can be trusted.
//
// The registry exists because "the replica behaves like production" is not a
// single fact. Some claims are measured directly against the bed, some only
// through a proxy, and some are known to diverge from AWS. Recording which is
// which is the difference between a pass that means something and a pass that
// only looks like one.
//
// Two layers keep it honest:
//
//   - The schema (fidelity/schema.json) is the contract. Every registry is
//     validated against it, so a missing positive case or an unknown tag is a
//     load error rather than a silent omission.
//   - The lint adds the rules a schema cannot express: only a direct oracle
//     earns "verified", a divergent entry must say how it diverges, and a
//     calibration must match the bed it was measured against.
package fidelity

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// Tag is how far a claim can be trusted.
type Tag string

const (
	// TagUndefined: nobody has decided what this claim is worth.
	TagUndefined Tag = "undefined"
	// TagUnverified: asserted, not yet measured.
	TagUnverified Tag = "unverified"
	// TagVerified: measured against the bed with a direct oracle.
	TagVerified Tag = "verified"
	// TagVerifiedByProxy: measured, but through something other than the
	// behaviour itself (a CLI evaluator, an audit log).
	TagVerifiedByProxy Tag = "verified-by-proxy"
	// TagDivergent: measured, and the replica's behaviour differs from AWS.
	TagDivergent Tag = "divergent"
	// TagRealOnly: can only be checked against a real environment.
	TagRealOnly Tag = "real-only"
	// TagLocalOnly: true of the replica and meaningless outside it.
	TagLocalOnly Tag = "local-only"
)

// Oracle is where a verdict comes from. Only OracleDirect earns TagVerified.
type Oracle string

const (
	// OracleDirect: the behaviour was observed happening.
	OracleDirect Oracle = "direct"
	// OracleDryRun: the API server evaluated the request without persisting it.
	OracleDryRun Oracle = "dry-run"
	// OracleSimulator: an offline evaluator (gator, the Kyverno CLI) produced
	// the verdict.
	OracleSimulator Oracle = "simulator"
	// OracleAuditLog: the verdict was read from a log rather than from the
	// request.
	OracleAuditLog Oracle = "audit-log"
)

// Case is one side of a check: what it does and how it is done.
type Case struct {
	What string `yaml:"what" json:"what"`
	How  string `yaml:"how" json:"how"`
}

// Calibration is what a claim was measured against. Any change to it
// invalidates the claim: a check verified against one emulator digest says
// nothing about another.
type Calibration struct {
	KubernetesMinor string            `yaml:"kubernetes_minor" json:"kubernetes_minor"`
	Emulator        string            `yaml:"emulator,omitempty" json:"emulator,omitempty"`
	Pins            map[string]string `yaml:"pins" json:"pins"`
	CRDs            map[string]string `yaml:"crds,omitempty" json:"crds,omitempty"`
}

// Check is one claim.
type Check struct {
	ID       string `yaml:"id" json:"id"`
	Claim    string `yaml:"claim" json:"claim"`
	Tag      Tag    `yaml:"tag" json:"tag"`
	Oracle   Oracle `yaml:"oracle" json:"oracle"`
	Positive Case   `yaml:"positive" json:"positive"`
	Negative Case   `yaml:"negative" json:"negative"`
	Evidence string `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	// Divergence says how the replica differs from AWS. Required for a
	// divergent entry: a divergence nobody can read is not recorded.
	Divergence        string      `yaml:"divergence,omitempty" json:"divergence,omitempty"`
	CalibratedAgainst Calibration `yaml:"calibrated_against" json:"calibrated_against"`
}

// Registry is the whole file.
type Registry struct {
	Version int     `yaml:"version" json:"version"`
	Checks  []Check `yaml:"checks" json:"checks"`
	// CanonicalBed names the ONE bed this registry is calibrated to. It is what
	// makes `calibrate --write` refuse to overwrite the numbers from a bed that
	// cannot produce them (the KWOK bed has no policy layer, so it cannot supply
	// every pin); without it, which bed is canonical lives only in prose.
	CanonicalBed string `yaml:"canonical_bed,omitempty" json:"canonical_bed,omitempty"`
	// ObservedPins names pins that are RECORDED but not CALIBRATED, because their
	// value is a function of the machine that produced it rather than of anything
	// the bed serves.
	//
	// The backstop image is built locally, so its digest depends on the builder
	// (Docker version, layer digests) and can never agree across machines. Linting
	// it reported drift on every machine but the one that recorded it, and on every
	// source change too, since a rebuilt image is a new digest - drift that said
	// nothing about the bed. The assertion that does matter, that the build is
	// deterministic and content-addressed, is a unit test
	// (TestBackstopImageIsDeterministic) and runs wherever the code runs.
	ObservedPins []string `yaml:"observed_pins,omitempty" json:"observed_pins,omitempty"`
}

// IsObservedPin reports whether a pin is recorded but not calibrated.
func (r *Registry) IsObservedPin(name string) bool {
	for _, p := range r.ObservedPins {
		if p == name {
			return true
		}
	}
	return false
}

// CheckByID returns one entry.
func (r *Registry) CheckByID(id string) (Check, error) {
	for _, c := range r.Checks {
		if c.ID == id {
			return c, nil
		}
	}
	return Check{}, fmt.Errorf("no check %q in the registry", id)
}

// Load reads a registry and validates it against the schema, then decodes it
// into the Go types.
//
// Both steps are done on purpose. The schema is the contract every adopter and
// tool sees; the decode with known fields turns a typo into an error the schema
// would also catch but with a much worse message.
func Load(registryPath, schemaPath string) (*Registry, error) {
	raw, err := os.ReadFile(registryPath)
	if err != nil {
		return nil, fmt.Errorf("read registry %s: %w", registryPath, err)
	}
	schemaRaw, err := os.ReadFile(schemaPath)
	if err != nil {
		return nil, fmt.Errorf("read registry schema %s: %w", schemaPath, err)
	}
	if err := ValidateAgainstSchema(raw, schemaRaw); err != nil {
		return nil, fmt.Errorf("registry %s: %w", registryPath, err)
	}
	var reg Registry
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&reg); err != nil {
		return nil, fmt.Errorf("parse registry %s: %w", registryPath, err)
	}
	return &reg, nil
}

// ValidateAgainstSchema validates the YAML document against the JSON Schema.
//
// It is exported because the fidelity registry and the environment snapshot both
// keep a schema-validated YAML artifact, and "a manifest with a schema and a lint
// that fails CI" should be one mechanism, not two.
func ValidateAgainstSchema(doc, schemaRaw []byte) error {
	compiler := jsonschema.NewCompiler()
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaRaw))
	if err != nil {
		return fmt.Errorf("parse schema: %w", err)
	}
	if err := compiler.AddResource("schema.json", schemaDoc); err != nil {
		return fmt.Errorf("load schema: %w", err)
	}
	schema, err := compiler.Compile("schema.json")
	if err != nil {
		return fmt.Errorf("compile schema: %w", err)
	}
	// The schema is JSON, so the YAML document is converted rather than parsed
	// twice with two different type systems.
	var asAny any
	if err := yaml.Unmarshal(doc, &asAny); err != nil {
		return fmt.Errorf("parse registry: %w", err)
	}
	asJSON := toJSONCompatible(asAny)
	if err := schema.Validate(asJSON); err != nil {
		return fmt.Errorf("does not satisfy the schema: %w", err)
	}
	return nil
}

// toJSONCompatible rewrites a yaml.v3 tree into the shapes the JSON Schema
// validator expects: string-keyed maps and no non-string keys.
func toJSONCompatible(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = toJSONCompatible(v)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[fmt.Sprintf("%v", k)] = toJSONCompatible(v)
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, v := range t {
			out = append(out, toJSONCompatible(v))
		}
		return out
	default:
		return v
	}
}

// LintResult is one lint finding.
type LintResult struct {
	ID      string
	Problem string
}

// Lint applies the rules a schema cannot express.
//
// It is deliberately not a style check: every rule here exists because violating
// it would let a claim read as stronger than it is.
//
// root is the directory the registry's evidence paths are relative to - the repo
// root, for the registry careenage ships. It is needed because a claim cannot rot
// the way an unrun proof does, but it CAN cite a proof that was renamed or
// deleted and go on reading as verified, which is the same failure in a slower
// form.
func Lint(reg *Registry, root string) []LintResult {
	var out []LintResult
	seen := map[string]bool{}
	for _, c := range reg.Checks {
		add := func(problem string) { out = append(out, LintResult{ID: c.ID, Problem: problem}) }
		if seen[c.ID] {
			add("duplicate id")
		}
		seen[c.ID] = true

		// Only a direct oracle earns "verified": anything else measured
		// something adjacent to the claim, and saying so is the point of the
		// tag.
		if c.Tag == TagVerified && c.Oracle != OracleDirect {
			add(fmt.Sprintf("tagged verified with a %s oracle; only a direct oracle earns verified", c.Oracle))
		}
		if c.Tag == TagVerified && c.Evidence == "" {
			add("tagged verified with no evidence recorded")
		}
		// A divergence nobody can read is not recorded.
		if c.Tag == TagDivergent && strings.TrimSpace(c.Divergence) == "" {
			add("tagged divergent without saying how it diverges")
		}
		if c.Tag != TagDivergent && strings.TrimSpace(c.Divergence) != "" {
			add("records a divergence but is not tagged divergent")
		}
		// A claim that cannot be checked locally must not carry local evidence.
		if c.Tag == TagRealOnly && c.Evidence != "" {
			add("tagged real-only but records local evidence")
		}
		if c.Tag == TagUndefined && c.Evidence != "" {
			add("tagged undefined but records evidence: decide what the evidence is worth")
		}
		// Both sides must be a real case: a check with an empty side has never
		// been shown to be able to fail.
		if strings.TrimSpace(c.Positive.What) == "" || strings.TrimSpace(c.Positive.How) == "" {
			add("the positive case is incomplete")
		}
		if strings.TrimSpace(c.Negative.What) == "" || strings.TrimSpace(c.Negative.How) == "" {
			add("the negative case is incomplete")
		}
		// A verified claim must be pinned to something: an unpinned verification
		// cannot be invalidated, so it can only get staler.
		if c.Tag == TagVerified && len(c.CalibratedAgainst.Pins) == 0 {
			add("tagged verified with no pins in its calibration")
		}
		// The evidence must still be there. A claim citing a proof that no
		// longer exists is evidence of nothing.
		for _, entry := range evidencePaths(c.Evidence) {
			if _, err := os.Stat(filepath.Join(root, entry)); err != nil {
				add(fmt.Sprintf("evidence %q does not exist", entry))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Problem < out[j].Problem
	})
	return out
}

// evidencePaths returns the entries of an evidence field that name a file.
//
// The field is a list separated by commas or semicolons, and an entry may be a
// COMMAND rather than a path ("careenage policy test"): a command is what was
// run, a path is what a reader can open. Only the paths are returned, so only
// the paths are checked - a command cannot go stale the way a renamed file does,
// and treating prose as a path would make the rule unusable.
func evidencePaths(evidence string) []string {
	var out []string
	split := func(r rune) bool { return r == ',' || r == ';' }
	for _, part := range strings.FieldsFunc(evidence, split) {
		part = strings.TrimSpace(part)
		if part == "" || strings.ContainsAny(part, " 	") {
			continue
		}
		out = append(out, part)
	}
	return out
}
