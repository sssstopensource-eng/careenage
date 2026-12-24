package fidelity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/execx"
)

// Source reports the facts a calibration is made of.
//
// Every method reads the system under test: the live API server for a CRD's
// served schema, the container runtime for an image digest. Nothing here is
// taken from the config the tool sent, because the whole point of a calibration
// is that it describes what was actually run.
type Source interface {
	// Minor is the Kubernetes minor the bed's API server reports.
	Minor(ctx context.Context) (string, error)
	// EmulatorDigest is the emulator image's digest.
	EmulatorDigest(ctx context.Context) (string, error)
	// Pins are the versions this bed runs: the policy engine's chart, the pinned
	// testers, the backstop's own image.
	Pins(ctx context.Context) (map[string]string, error)
	// CRDHash is the hash of a served CRD's schema.
	CRDHash(ctx context.Context, name string) (string, error)
}

// LiveSource reads a calibration from a live bed.
type LiveSource struct {
	// Guard is the one guarded kubectl path, used to read CRDs.
	Guard *execx.Guard
	// MinorVersion is the live server minor, read from the API server rather
	// than from the bed spec: the spec is a prediction, the server is the
	// system under test.
	MinorVersion string
	// EmulatorImage is the emulator's image reference, resolved to a digest
	// through the container runtime.
	EmulatorImage string
	// PinSet are the versions the bed runs.
	PinSet map[string]string
}

// Minor implements Source.
func (s LiveSource) Minor(context.Context) (string, error) { return s.MinorVersion, nil }

// EmulatorDigest implements Source.
func (s LiveSource) EmulatorDigest(ctx context.Context) (string, error) {
	return ImageDigest(ctx, s.EmulatorImage)
}

// Pins implements Source.
func (s LiveSource) Pins(context.Context) (map[string]string, error) {
	if len(s.PinSet) == 0 {
		return nil, fmt.Errorf("no pins to calibrate against")
	}
	return s.PinSet, nil
}

// CRDHash implements Source: it hashes the served schema of every version of the
// CRD, in a stable order, so that a schema change is a calibration change.
func (s LiveSource) CRDHash(ctx context.Context, name string) (string, error) {
	if s.Guard == nil {
		return "", fmt.Errorf("no guarded kubectl path to read CRD %s", name)
	}
	raw, err := s.Guard.Kubectl(ctx, "get", "crd", name, "-o", "json")
	if err != nil {
		return "", fmt.Errorf("read crd %s: %w", name, err)
	}
	hash, err := CRDSchemaHash(raw)
	if err != nil {
		return "", fmt.Errorf("crd %s: %w", name, err)
	}
	return hash, nil
}

// CRDSchemaHash hashes a served CRD's schemas in a stable order: versions sorted
// by name, each version's schema in canonical JSON (json.Marshal sorts map keys),
// sha256 over the lot.
//
// It is the ONE definition of a CRD fingerprint. The registry's `crds:` blocks
// (a bed's served CRDs) and a snapshot's `crds:` entries (a real environment's
// CRDs) are hashes of exactly this shape, so a fingerprint taken from one is
// directly comparable to a fingerprint taken from the other - which is what
// controller fingerprinting and the drift check both rely on.
func CRDSchemaHash(raw []byte) (string, error) {
	var crd struct {
		Spec struct {
			Versions []struct {
				Name   string         `json:"name"`
				Schema map[string]any `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &crd); err != nil {
		return "", fmt.Errorf("parse crd: %w", err)
	}
	if len(crd.Spec.Versions) == 0 {
		return "", fmt.Errorf("crd serves no version")
	}
	sort.Slice(crd.Spec.Versions, func(i, j int) bool { return crd.Spec.Versions[i].Name < crd.Spec.Versions[j].Name })
	parts := make([]any, 0, len(crd.Spec.Versions))
	for _, v := range crd.Spec.Versions {
		parts = append(parts, map[string]any{"version": v.Name, "schema": v.Schema})
	}
	// json.Marshal sorts map keys, so the same schema always hashes the same.
	canonical, err := json.Marshal(parts)
	if err != nil {
		return "", fmt.Errorf("canonicalise crd: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// CRDInfo is one served CRD reduced to what a snapshot and a drift check need:
// its name, the versions it serves, and the schema hash.
type CRDInfo struct {
	Name     string   `yaml:"name" json:"name"`
	Versions []string `yaml:"versions" json:"versions"`
	Hash     string   `yaml:"hash" json:"hash"`
}

// CRDInfosFromList decodes a `kubectl get crds -o json` List and reduces every
// CRD to its name, served versions and schema hash, sorted by name. A CRD whose
// schema cannot be hashed is an error, not a skip: a snapshot that silently
// omits a CRD would report drift that is not there, or miss drift that is.
func CRDInfosFromList(raw []byte) ([]CRDInfo, error) {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse crd list: %w", err)
	}
	out := make([]CRDInfo, 0, len(list.Items))
	for _, item := range list.Items {
		var meta struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Versions []struct {
					Name string `json:"name"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(item, &meta); err != nil {
			return nil, fmt.Errorf("parse crd entry: %w", err)
		}
		if meta.Metadata.Name == "" {
			return nil, fmt.Errorf("crd entry has no name")
		}
		hash, err := CRDSchemaHash(item)
		if err != nil {
			return nil, fmt.Errorf("crd %s: %w", meta.Metadata.Name, err)
		}
		versions := make([]string, 0, len(meta.Spec.Versions))
		for _, v := range meta.Spec.Versions {
			versions = append(versions, v.Name)
		}
		sort.Strings(versions)
		out = append(out, CRDInfo{Name: meta.Metadata.Name, Versions: versions, Hash: hash})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ImageDigest resolves an image reference to a content-addressed digest.
//
// It hashes the image's filesystem LAYERS, not its ID. An image ID is a digest
// of the image CONFIG, which includes the build timestamp, so a locally built
// image gets a new ID on every build even when its bytes are identical - which
// would make any calibration that records it unsatisfiable by a later build. The
// layers are a function of the content alone, so the digest is stable across
// builds of the same source and changes exactly when the content does. (The
// built artifact's own mtimes must be pinned for the same reason; see
// internal/policy.BuildBackstopImage.)
func ImageDigest(ctx context.Context, image string) (string, error) {
	if image == "" {
		return "", fmt.Errorf("no image to resolve")
	}
	out, err := execx.Command(ctx, "docker", "image", "inspect", "--format", "{{json .RootFS.Layers}}", image)
	if err != nil {
		return "", fmt.Errorf("inspect image %s: %w", image, err)
	}
	var layers []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &layers); err != nil {
		return "", fmt.Errorf("parse image %s layers: %w", image, err)
	}
	if len(layers) == 0 {
		return "", fmt.Errorf("image %s has no layers", image)
	}
	sum := sha256.Sum256([]byte(strings.Join(layers, ",")))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Drift is one calibration value that no longer matches the source.
type Drift struct {
	// ID is the check the value belongs to.
	ID string
	// Field names the calibration value, e.g. "pins/gatekeeper_chart".
	Field string
	// Recorded is what the registry says.
	Recorded string
	// Live is what the bed reports.
	Live string
}

// String renders a drift for a log line.
func (d Drift) String() string {
	return fmt.Sprintf("%s: %s recorded %q, live %q", d.ID, d.Field, d.Recorded, d.Live)
}

// CheckCalibration recomputes every check's calibration from the source and
// returns what no longer matches.
//
// This is the mechanism that makes a stale claim fail instead of quietly
// continuing to read as verified: change the emulator, bump the policy engine's
// chart, or change a served CRD schema, and every check calibrated against it
// reports drift until it is re-measured.
func CheckCalibration(ctx context.Context, reg *Registry, s Source) ([]Drift, error) {
	minor, err := s.Minor(ctx)
	if err != nil {
		return nil, err
	}
	digest, err := s.EmulatorDigest(ctx)
	if err != nil {
		return nil, err
	}
	pins, err := s.Pins(ctx)
	if err != nil {
		return nil, err
	}
	var out []Drift
	for _, c := range reg.Checks {
		cal := c.CalibratedAgainst
		if cal.KubernetesMinor != minor {
			out = append(out, Drift{c.ID, "kubernetes_minor", cal.KubernetesMinor, minor})
		}
		if cal.Emulator != "" && cal.Emulator != digest {
			out = append(out, Drift{c.ID, "emulator", cal.Emulator, digest})
		}
		for _, k := range sortedKeys(cal.Pins) {
			if reg.IsObservedPin(k) {
				// Recorded for the record, not calibrated: see
				// Registry.ObservedPins. Comparing it would report drift that
				// says nothing about the bed.
				continue
			}
			if live := pins[k]; live != cal.Pins[k] {
				out = append(out, Drift{c.ID, "pins/" + k, cal.Pins[k], live})
			}
		}
		for _, name := range sortedKeys(cal.CRDs) {
			live, err := s.CRDHash(ctx, name)
			if err != nil {
				return nil, err
			}
			if live != cal.CRDs[name] {
				out = append(out, Drift{c.ID, "crds/" + name, cal.CRDs[name], live})
			}
		}
	}
	return out, nil
}

// Recalibrate refreshes every check's calibration from the source.
//
// It changes no tag and records no evidence: it says what the bed measures, and
// whether a claim is still verified stays a human decision. A tool that
// re-tagged its own claims would be exactly the kind of thing this registry
// exists to prevent.
func Recalibrate(ctx context.Context, reg *Registry, s Source) error {
	minor, err := s.Minor(ctx)
	if err != nil {
		return err
	}
	digest, err := s.EmulatorDigest(ctx)
	if err != nil {
		return err
	}
	pins, err := s.Pins(ctx)
	if err != nil {
		return err
	}
	for i := range reg.Checks {
		cal := &reg.Checks[i].CalibratedAgainst
		cal.KubernetesMinor = minor
		if cal.Emulator != "" {
			cal.Emulator = digest
		}
		cal.Pins = pins
		for _, name := range sortedKeys(cal.CRDs) {
			hash, err := s.CRDHash(ctx, name)
			if err != nil {
				return err
			}
			cal.CRDs[name] = hash
		}
	}
	return nil
}

// CalibrationWriteRefusals reports every reason a recalibrated registry must not
// be written over the registry it came from. It is the guard on
// `calibrate --write`: the numbers are machine-written, so the gates around them
// have to be too, and every one of these is a way a write would leave a claim
// reading as verified against a bed that never produced it.
//
// before is the registry as loaded from disk; after is the same registry with
// Recalibrate applied. root is the directory evidence paths are relative to (see
// Lint). Each refusal is a sentence for a human; an empty result means the write
// may go ahead.
func CalibrationWriteRefusals(before, after *Registry, bed, root string) []string {
	var problems []string
	if msg := canonicalBedMismatch(after, bed); msg != "" {
		problems = append(problems, msg)
	}
	for _, d := range droppedPins(before, after) {
		problems = append(problems, fmt.Sprintf(
			"check %s would lose its %q pin: bed %s does not provide it, and a pin that is gone cannot be invalidated",
			d.Check, d.Pin, bed))
	}
	for _, f := range newLintFindings(Lint(before, root), Lint(after, root)) {
		problems = append(problems, "the rewrite would introduce a lint finding: "+f)
	}
	return problems
}

// canonicalBedMismatch reports why bed must not be calibrated into reg, or "".
//
// The registry is calibrated to ONE bed: the one carrying every layer every
// claim was measured against. Calibrating from any other bed replaces every
// number with one a different cluster produced - silently, and in a diff that
// looks exactly like a legitimate refresh.
func canonicalBedMismatch(reg *Registry, bed string) string {
	if reg.CanonicalBed == "" || reg.CanonicalBed == bed {
		return ""
	}
	return fmt.Sprintf("the registry is calibrated to bed %q; refusing to overwrite it from bed %q (use --force to override)",
		reg.CanonicalBed, bed)
}

// DroppedPin is a calibration pin a recalibration would remove.
type DroppedPin struct {
	Check string
	Pin   string
}

// droppedPins returns every pin a recalibration would remove.
//
// Pins are taken from the source wholesale, so a bed that pins fewer things than
// the registry records DROPS the difference rather than failing: the KWOK bed has
// no policy layer and therefore no backstop image, so calibrating from it would
// quietly delete that pin from every claim. The lint only requires that pins be
// non-empty, so a dropped pin is not otherwise caught.
func droppedPins(before, after *Registry) []DroppedPin {
	var out []DroppedPin
	for _, b := range before.Checks {
		a, err := after.CheckByID(b.ID)
		if err != nil {
			continue
		}
		for _, k := range sortedKeys(b.CalibratedAgainst.Pins) {
			if _, ok := a.CalibratedAgainst.Pins[k]; !ok {
				out = append(out, DroppedPin{Check: b.ID, Pin: k})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Check != out[j].Check {
			return out[i].Check < out[j].Check
		}
		return out[i].Pin < out[j].Pin
	})
	return out
}

// newLintFindings returns the findings present in after but not in before, as
// "id: problem" strings.
//
// Only findings the write would INTRODUCE are refused: a registry that already
// fails the lint is a separate problem, and blocking a refresh on it would mean
// the numbers could never be brought up to date.
func newLintFindings(before, after []LintResult) []string {
	seen := make(map[string]bool, len(before))
	for _, f := range before {
		seen[f.ID+": "+f.Problem] = true
	}
	var out []string
	for _, f := range after {
		key := f.ID + ": " + f.Problem
		if !seen[key] {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Marshal renders a registry as YAML.
func Marshal(reg *Registry) ([]byte, error) {
	raw, err := yaml.Marshal(reg)
	if err != nil {
		return nil, fmt.Errorf("render registry: %w", err)
	}
	return raw, nil
}

// WriteCalibration updates the calibration blocks in a registry FILE, in place,
// leaving everything else - including the comments - as the human wrote it.
//
// The values are replaced node by node rather than by re-rendering the struct,
// because the comments in a registry are the reasoning: a tool that re-rendered
// the file would delete the part a person wrote to explain the numbers.
func WriteCalibration(path string, reg *Registry) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read registry %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse registry %s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return fmt.Errorf("registry %s is empty", path)
	}
	checks := mappingValue(doc.Content[0], "checks")
	if checks == nil || checks.Kind != yaml.SequenceNode {
		return fmt.Errorf("registry %s has no checks sequence", path)
	}
	for _, check := range checks.Content {
		idNode := mappingValue(check, "id")
		if idNode == nil {
			return fmt.Errorf("registry %s has a check with no id", path)
		}
		c, err := reg.CheckByID(idNode.Value)
		if err != nil {
			return err
		}
		cal := mappingValue(check, "calibrated_against")
		if cal == nil {
			return fmt.Errorf("check %s has no calibration block", c.ID)
		}
		var replacement yaml.Node
		if err := replacement.Encode(c.CalibratedAgainst); err != nil {
			return fmt.Errorf("render calibration for %s: %w", c.ID, err)
		}
		*cal = replacement
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("render registry %s: %w", path, err)
	}
	// Write a sibling temp file and rename it into place. rename(2) is atomic
	// within a filesystem, whereas a truncate-then-write that fails halfway
	// leaves a half-written registry - and the registry is the trust anchor, so
	// losing it loses every claim at once.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".registry-*.yaml")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // a no-op once the rename succeeded
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// mappingValue returns the value node for a key in a YAML mapping node.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// Summarise renders the registry as a table: what is claimed, and what it is
// worth.
func Summarise(reg *Registry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-42s %-18s %-11s %s\n", "CHECK", "TAG", "ORACLE", "CLAIM")
	for _, c := range reg.Checks {
		fmt.Fprintf(&b, "%-42s %-18s %-11s %s\n", c.ID, c.Tag, c.Oracle, c.Claim)
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
