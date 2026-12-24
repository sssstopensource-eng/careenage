package fidelity

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSource is a Source whose values a test chooses, so drift can be injected
// one field at a time.
type fakeSource struct {
	minor    string
	emulator string
	pins     map[string]string
	crds     map[string]string
}

func (f fakeSource) Minor(context.Context) (string, error) { return f.minor, nil }
func (f fakeSource) EmulatorDigest(context.Context) (string, error) {
	return f.emulator, nil
}
func (f fakeSource) Pins(context.Context) (map[string]string, error) { return f.pins, nil }
func (f fakeSource) CRDHash(_ context.Context, name string) (string, error) {
	if h, ok := f.crds[name]; ok {
		return h, nil
	}
	return "", os.ErrNotExist
}

// goodCheck is a check that passes the lint, so a test can break one thing at a
// time and see the lint notice.
func goodCheck() Check {
	return Check{
		ID:     "a-check",
		Claim:  "something the replica claims, in one line",
		Tag:    TagVerified,
		Oracle: OracleDirect,
		Positive: Case{
			What: "the happy path happens",
			How:  "the proof does it",
		},
		Negative: Case{
			What: "the broken variant is refused",
			How:  "the proof requires a refusal",
		},
		Evidence: "test/integration/milestone3.sh",
		CalibratedAgainst: Calibration{
			KubernetesMinor: "1.37",
			Emulator:        "sha256:" + strings.Repeat("a", 64),
			Pins:            map[string]string{"gator": "v3.24.0"},
			CRDs:            map[string]string{"a-crd.example": "sha256:" + strings.Repeat("b", 64)},
		},
	}
}

func goodSource() fakeSource {
	return fakeSource{
		minor:    "1.37",
		emulator: "sha256:" + strings.Repeat("a", 64),
		pins:     map[string]string{"gator": "v3.24.0"},
		crds:     map[string]string{"a-crd.example": "sha256:" + strings.Repeat("b", 64)},
	}
}

// writeRegistry writes a registry to a temp file, returning its path.
func writeRegistry(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	return path
}

// schemaPath is the shipped schema, relative to this package.
const schemaPath = "../../fidelity/schema.json"

// repoRoot is the directory a registry's evidence paths are relative to, seen
// from this package's directory - what the CLI passes as --root.
const repoRoot = "../.."

// TestLoadRejectsASchemaViolation is the negative control for the schema: a
// registry missing a case must not load, because a check with no negative side
// has never been shown to be able to fail.
func TestLoadRejectsASchemaViolation(t *testing.T) {
	body := `version: 1
checks:
  - id: no-negative-case
    claim: a claim with only a happy path
    tag: unverified
    oracle: direct
    positive:
      what: the happy path happens
      how: it does
    calibrated_against:
      kubernetes_minor: "1.37"
      pins: {gator: v3.24.0}
`
	path := writeRegistry(t, body)
	if _, err := Load(path, schemaPath); err == nil {
		t.Fatal("Load accepted a registry whose check has no negative case")
	} else if !strings.Contains(err.Error(), "schema") {
		t.Errorf("Load failed for the wrong reason: %v", err)
	}
}

// TestLoadRejectsAnUnknownField: a typo must be an error, not a silently ignored
// line. A misspelled tag would otherwise leave a claim looking stronger than it
// is.
func TestLoadRejectsAnUnknownField(t *testing.T) {
	body := `version: 1
checks:
  - id: a-check
    claim: something the replica claims, in one line
    tag: verified
    oracle: direct
    confidance: high
    positive: {what: the happy path, how: it happens}
    negative: {what: the broken variant, how: it is refused}
    calibrated_against:
      kubernetes_minor: "1.37"
      pins: {gator: v3.24.0}
`
	path := writeRegistry(t, body)
	if _, err := Load(path, schemaPath); err == nil {
		t.Fatal("Load accepted a registry with an unknown field")
	}
}

// TestLintCatchesWeakerClaims is the negative control for the lint: each
// mutation below would let a claim read as stronger than it is, so each must be
// reported.
func TestLintCatchesWeakerClaims(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Registry)
		problem string
	}{
		{"verified through a simulator", func(r *Registry) {
			r.Checks[0].Oracle = OracleSimulator
		}, "only a direct oracle earns verified"},
		{"verified with no evidence", func(r *Registry) {
			r.Checks[0].Evidence = ""
		}, "no evidence recorded"},
		{"verified with no pins", func(r *Registry) {
			r.Checks[0].CalibratedAgainst.Pins = nil
		}, "no pins"},
		{"divergent with no explanation", func(r *Registry) {
			r.Checks[0].Tag = TagDivergent
		}, "without saying how it diverges"},
		{"a divergence on a check that is not divergent", func(r *Registry) {
			r.Checks[0].Divergence = "it differs"
		}, "not tagged divergent"},
		{"real-only with local evidence", func(r *Registry) {
			r.Checks[0].Tag = TagRealOnly
		}, "records local evidence"},
		{"undefined with evidence", func(r *Registry) {
			r.Checks[0].Tag = TagUndefined
		}, "decide what the evidence is worth"},
		{"an incomplete negative case", func(r *Registry) {
			r.Checks[0].Negative.How = ""
		}, "negative case is incomplete"},
		{"a duplicate id", func(r *Registry) {
			r.Checks = append(r.Checks, goodCheck())
		}, "duplicate id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := &Registry{Version: 1, Checks: []Check{goodCheck()}}
			tc.mutate(reg)
			findings := Lint(reg, repoRoot)
			if len(findings) == 0 {
				t.Fatalf("the lint accepted %s", tc.name)
			}
			found := false
			for _, f := range findings {
				if strings.Contains(f.Problem, tc.problem) {
					found = true
				}
			}
			if !found {
				t.Errorf("the lint reported %v, none of which mentions %q", findings, tc.problem)
			}
		})
	}
}

// TestLintAcceptsAGoodCheck is the positive control for the lint, so the
// negative cases above cannot pass for the wrong reason.
func TestLintAcceptsAGoodCheck(t *testing.T) {
	reg := &Registry{Version: 1, Checks: []Check{goodCheck()}}
	if findings := Lint(reg, repoRoot); len(findings) > 0 {
		t.Errorf("the lint rejected a check that satisfies every rule: %v", findings)
	}
}

// TestCheckCalibrationDetectsDrift is the negative control for the calibration:
// a change to any value a claim was measured against must be reported, or the
// claim keeps reading as verified against a bed that no longer exists.
func TestCheckCalibrationDetectsDrift(t *testing.T) {
	reg := &Registry{Version: 1, Checks: []Check{goodCheck()}}
	ctx := context.Background()

	if drifts, err := CheckCalibration(ctx, reg, goodSource()); err != nil {
		t.Fatalf("check calibration: %v", err)
	} else if len(drifts) != 0 {
		t.Fatalf("a matching source reported drift: %v", drifts)
	}

	cases := []struct {
		name    string
		source  fakeSource
		wantHas string
	}{
		{"a different kubernetes minor", fakeSource{
			minor: "1.38", emulator: goodSource().emulator, pins: goodSource().pins, crds: goodSource().crds,
		}, "kubernetes_minor"},
		{"a different emulator digest", fakeSource{
			minor: "1.37", emulator: "sha256:" + strings.Repeat("c", 64), pins: goodSource().pins, crds: goodSource().crds,
		}, "emulator"},
		{"a bumped pin", fakeSource{
			minor: "1.37", emulator: goodSource().emulator, pins: map[string]string{"gator": "v3.25.0"}, crds: goodSource().crds,
		}, "pins/gator"},
		{"a changed crd schema", fakeSource{
			minor: "1.37", emulator: goodSource().emulator, pins: goodSource().pins,
			crds: map[string]string{"a-crd.example": "sha256:" + strings.Repeat("d", 64)},
		}, "crds/a-crd.example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drifts, err := CheckCalibration(ctx, reg, tc.source)
			if err != nil {
				t.Fatalf("check calibration: %v", err)
			}
			found := false
			for _, d := range drifts {
				if d.Field == tc.wantHas {
					found = true
				}
			}
			if !found {
				t.Errorf("drift in %s was not reported: %v", tc.wantHas, drifts)
			}
		})
	}
}

// TestObservedPinsAreRecordedNotCalibrated pins the one exception to the drift
// control. A pin whose value is a function of the machine that recorded it cannot
// be a calibration value: the backstop image is built locally and its digest
// depends on the builder, so linting it reported drift on every machine but the
// one that recorded it - and on every source change, since a rebuilt image is a
// new digest. Drift like that teaches a reader to ignore drift.
func TestObservedPinsAreRecordedNotCalibrated(t *testing.T) {
	check := goodCheck()
	check.CalibratedAgainst.Pins["backstop_image"] = "sha256:recorded"
	reg := &Registry{Version: 1, Checks: []Check{check}, ObservedPins: []string{"backstop_image"}}
	ctx := context.Background()

	// Built elsewhere: a different digest, and not a word about the bed.
	other := goodSource()
	other.pins = map[string]string{"gator": "v3.24.0", "backstop_image": "sha256:built-elsewhere"}
	if drifts, err := CheckCalibration(ctx, reg, other); err != nil {
		t.Fatalf("check calibration: %v", err)
	} else if len(drifts) != 0 {
		t.Errorf("an observed pin must not be calibrated, got %v", drifts)
	}

	// A bed that cannot supply it at all is not drift either.
	absent := goodSource()
	absent.pins = map[string]string{"gator": "v3.24.0"}
	if drifts, err := CheckCalibration(ctx, reg, absent); err != nil {
		t.Fatalf("check calibration: %v", err)
	} else if len(drifts) != 0 {
		t.Errorf("an absent observed pin must not read as drift, got %v", drifts)
	}

	// Every other pin in the same map is still held to its recorded value.
	bumped := goodSource()
	bumped.pins = map[string]string{"gator": "v3.25.0", "backstop_image": "sha256:built-elsewhere"}
	drifts, err := CheckCalibration(ctx, reg, bumped)
	if err != nil {
		t.Fatalf("check calibration: %v", err)
	}
	found := false
	for _, d := range drifts {
		if d.Field == "pins/gator" {
			found = true
		}
	}
	if !found {
		t.Errorf("a calibrated pin beside an observed one must still be checked, got %v", drifts)
	}
}

// TestWriteCalibrationPreservesTheReasoning: the calibration values are
// machine-managed, but the comments are what a person wrote to explain them. A
// refresh must not delete them.
func TestWriteCalibrationPreservesTheReasoning(t *testing.T) {
	body := `# why this file exists
version: 1
checks:
  # why this check exists
  - id: a-check
    claim: something the replica claims, in one line
    tag: verified
    oracle: direct
    positive: {what: the happy path happens, how: the proof does it}
    negative: {what: the broken variant is refused, how: the proof requires a refusal}
    evidence: test/integration/milestone3.sh
    calibrated_against:
      kubernetes_minor: "1.99"
      pins: {gator: v0.0.1}
`
	path := writeRegistry(t, body)
	reg, err := Load(path, schemaPath)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	// The check records a CRD, which the recalibration must hash from the source.
	reg.Checks[0].CalibratedAgainst.CRDs = map[string]string{"a-crd.example": "sha256:" + strings.Repeat("0", 64)}
	if err := Recalibrate(context.Background(), reg, goodSource()); err != nil {
		t.Fatalf("recalibrate: %v", err)
	}
	if err := WriteCalibration(path, reg); err != nil {
		t.Fatalf("write calibration: %v", err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	for _, want := range []string{"# why this file exists", "# why this check exists"} {
		if !strings.Contains(string(updated), want) {
			t.Errorf("the rewrite dropped %q:\n%s", want, updated)
		}
	}
	if strings.Contains(string(updated), "1.99") || strings.Contains(string(updated), "v0.0.1") {
		t.Errorf("the rewrite did not refresh the calibration values:\n%s", updated)
	}
	reloaded, err := Load(path, schemaPath)
	if err != nil {
		t.Fatalf("the rewritten registry no longer loads: %v", err)
	}
	if drifts, err := CheckCalibration(context.Background(), reloaded, goodSource()); err != nil {
		t.Fatalf("check calibration: %v", err)
	} else if len(drifts) != 0 {
		t.Errorf("the rewritten registry still drifts: %v", drifts)
	}
}

// TestLintFlagsEvidenceThatNoLongerExists pins the evidence rule: a claim cannot
// rot the way an unrun proof does, but it can cite a proof that was renamed or
// deleted and go on reading as verified.
func TestLintFlagsEvidenceThatNoLongerExists(t *testing.T) {
	reg := &Registry{Version: 1, Checks: []Check{goodCheck()}}
	if findings := Lint(reg, repoRoot); len(findings) != 0 {
		t.Fatalf("the good check's evidence is a real file: %v", findings)
	}
	reg.Checks[0].Evidence = "test/integration/milestone99.sh"
	if findings := Lint(reg, repoRoot); !mentionsFinding(findings, "does not exist") {
		t.Fatalf("a claim citing a file that is not there must be a finding, got %v", findings)
	}
}

// TestLintDoesNotStatACommand: an evidence entry may be a command rather than a
// path ("careenage policy test" - the shipped registry has one). A command is
// what was run, not a file a reader can open, so it must not be stat'd; the
// paths beside it still must be.
func TestLintDoesNotStatACommand(t *testing.T) {
	reg := &Registry{Version: 1, Checks: []Check{goodCheck()}}
	reg.Checks[0].Evidence = "careenage policy test; test/integration/milestone3.sh"
	if findings := Lint(reg, repoRoot); len(findings) != 0 {
		t.Errorf("a command must not be treated as a path: %v", findings)
	}
	reg.Checks[0].Evidence = "careenage policy test; test/integration/milestone99.sh"
	if findings := Lint(reg, repoRoot); !mentionsFinding(findings, "does not exist") {
		t.Errorf("a path beside a command is still checked, got %v", findings)
	}
}

// TestCalibrationWriteRefusals pins the gates on `calibrate --write`: the wrong
// bed, a pin the bed cannot supply, and a lint finding the write would
// introduce. Each is a way the registry could be left reading as verified
// against a bed that never produced its numbers.
func TestCalibrationWriteRefusals(t *testing.T) {
	withPins := func(pins map[string]string) *Registry {
		r := &Registry{Version: 1, CanonicalBed: "bed3", Checks: []Check{goodCheck()}}
		r.Checks[0].CalibratedAgainst.Pins = pins
		return r
	}
	clone := func(r *Registry) *Registry {
		out := &Registry{Version: r.Version, CanonicalBed: r.CanonicalBed, Checks: make([]Check, len(r.Checks))}
		copy(out.Checks, r.Checks)
		return out
	}

	t.Run("the canonical bed with nothing dropped is writable", func(t *testing.T) {
		before := withPins(map[string]string{"gator": "v3.24.0", "backstop_image": "sha256:x"})
		if got := CalibrationWriteRefusals(before, clone(before), "bed3", repoRoot); len(got) != 0 {
			t.Errorf("want no refusal, got %v", got)
		}
	})

	t.Run("another bed is refused", func(t *testing.T) {
		before := withPins(map[string]string{"gator": "v3.24.0"})
		got := CalibrationWriteRefusals(before, clone(before), "bed6", repoRoot)
		if !mentions(got, "calibrated to bed") {
			t.Errorf("want a canonical-bed refusal, got %v", got)
		}
	})

	t.Run("a registry that declares no canonical bed is not gated on it", func(t *testing.T) {
		before := withPins(map[string]string{"gator": "v3.24.0"})
		before.CanonicalBed = ""
		if got := CalibrationWriteRefusals(before, clone(before), "bed6", repoRoot); len(got) != 0 {
			t.Errorf("want no refusal when no canonical bed is declared, got %v", got)
		}
	})

	t.Run("a dropped pin is refused", func(t *testing.T) {
		before := withPins(map[string]string{"gator": "v3.24.0", "backstop_image": "sha256:x"})
		after := clone(before)
		// The bed has no policy layer, so it supplies no backstop image.
		after.Checks[0].CalibratedAgainst.Pins = map[string]string{"gator": "v3.24.0"}
		got := CalibrationWriteRefusals(before, after, "bed3", repoRoot)
		if !mentions(got, "backstop_image") {
			t.Errorf("want a dropped-pin refusal naming the pin, got %v", got)
		}
	})
}

// mentions reports whether any refusal string contains substr. The refusals are
// sentences for a human, so the test asserts on the phrase.
func mentions(strs []string, substr string) bool {
	for _, s := range strs {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// mentionsFinding is mentions for lint findings, which carry an id and a problem.
func mentionsFinding(findings []LintResult, substr string) bool {
	for _, f := range findings {
		if strings.Contains(f.Problem, substr) {
			return true
		}
	}
	return false
}

// TestShippedRegistrySatisfiesTheSchemaAndLint runs the registry that ships in
// the repo through the same checks CI runs. It does not calibrate against a bed:
// that needs a live cluster, and the proof does it.
func TestShippedRegistrySatisfiesTheSchemaAndLint(t *testing.T) {
	reg, err := Load("../../fidelity/registry.yaml", schemaPath)
	if err != nil {
		t.Fatalf("the shipped registry does not load: %v", err)
	}
	if len(reg.Checks) == 0 {
		t.Fatal("the shipped registry has no checks")
	}
	if findings := Lint(reg, repoRoot); len(findings) > 0 {
		for _, f := range findings {
			t.Errorf("%s: %s", f.ID, f.Problem)
		}
	}
}
