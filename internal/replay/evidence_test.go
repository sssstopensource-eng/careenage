package replay

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// TestVerdictForMapsExitCodes pins the bundle's verdict words to the exit-code
// contract: a bundle that called a refusal a failure would be read as a verdict
// it never was.
func TestVerdictForMapsExitCodes(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		code    int
		outcome string
	}{
		{"pass", nil, 0, OutcomePass},
		{"fail", errors.New("replay: 1 object broke"), 1, OutcomeFail},
		{"run invalid", exitcode.Invalidf("saw nothing"), 2, OutcomeRunInvalid},
		{"transient", exitcode.Transientf("download failed"), 3, OutcomeTransient},
		{"refused", exitcode.Refusedf("unsafe ref"), 4, OutcomeRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := VerdictFor(tc.err)
			if v.ExitCode != tc.code {
				t.Errorf("exit code: want %d, got %d", tc.code, v.ExitCode)
			}
			if v.Outcome != tc.outcome {
				t.Errorf("outcome: want %q, got %q", tc.outcome, v.Outcome)
			}
			if tc.err != nil && v.Detail == "" {
				t.Error("a failed verdict keeps the error text so the bundle explains itself")
			}
			if tc.err == nil && v.Detail != "" {
				t.Errorf("a pass carries no detail, got %q", v.Detail)
			}
		})
	}
}

// TestSnapshotRegistryReferencesTheClaimTheProofBacks pins the rule that decides
// "claims referenced": a claim is referenced only when the proof is one of the
// paths its evidence names, not when it merely shares a prefix.
func TestSnapshotRegistryReferencesTheClaimTheProofBacks(t *testing.T) {
	checks := []EvidenceSource{
		{ID: "replay-compares-by-uid", Tag: "verified", Evidence: "test/integration/milestone5.sh, internal/replay/replay_test.go",
			KubernetesMinor: "1.37", Pins: map[string]string{"chainsaw": "v0.2.15"}},
		{ID: "kwok-topology-materialised", Tag: "verified", Evidence: "test/integration/milestone6.sh", KubernetesMinor: "1.37"},
		{ID: "guard-refuses-delete", Tag: "verified", Evidence: "test/integration/milestone1.sh", KubernetesMinor: "1.37"},
	}
	reg, claims := SnapshotRegistry(1, checks, "test/integration/milestone5.sh")
	if len(reg.Checks) != len(checks) {
		t.Fatalf("the snapshot records every check, got %d", len(reg.Checks))
	}
	if len(claims) != 1 || claims[0].ID != "replay-compares-by-uid" {
		t.Fatalf("want the one claim that names the proof, got %v", claims)
	}
	if claims[0].Tag != "verified" {
		t.Errorf("the claim carries its tag, got %q", claims[0].Tag)
	}
	// The second path in a comma-separated evidence list references too.
	if _, c := SnapshotRegistry(1, checks, "internal/replay/replay_test.go"); len(c) != 1 {
		t.Errorf("a proof that is a later entry in the list references, got %v", c)
	}
	// A prefix is not a match.
	if _, c := SnapshotRegistry(1, checks, "test/integration/milestone5"); len(c) != 0 {
		t.Errorf("a prefix of a path must not reference a claim, got %v", c)
	}
	// No proof given: a snapshot with no referenced claim.
	if _, c := SnapshotRegistry(1, checks, ""); len(c) != 0 {
		t.Errorf("no proof references no claim, got %v", c)
	}
	// The registry's calibration is carried into the snapshot.
	if reg.Checks[0].Pins["chainsaw"] != "v0.2.15" {
		t.Errorf("the snapshot keeps the pins, got %v", reg.Checks[0].Pins)
	}
}

// TestWriteEvidenceRoundTrips is the artifact contract: the file is JSON at the
// version it declares, and its parent directory is created.
func TestWriteEvidenceRoundTrips(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "evidence.json")
	reg, claims := SnapshotRegistry(1, []EvidenceSource{{ID: "a", Tag: "verified", Evidence: "p"}}, "p")
	ev := Evidence{
		Version:  EvidenceVersion,
		Kind:     "replay",
		Bed:      "bed5",
		Plugin:   "helm",
		FromRef:  "REF_A",
		ToRef:    "REF_B",
		Samples:  3,
		Settled:  true,
		Diffs:    []EvidenceDiff{{Kind: "changed", Key: "apps/v1/Deployment/ns/web"}},
		Verdict:  VerdictFor(exitcode.Refusedf("unsafe ref")),
		Log:      []string{"replay helm: baseline at REF_A"},
		Claims:   claims,
		Registry: reg,
	}
	if err := WriteEvidence(path, ev); err != nil {
		t.Fatalf("WriteEvidence: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var got Evidence
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the bundle is JSON: %v", err)
	}
	if got.Version != EvidenceVersion {
		t.Errorf("version: want %d, got %d", EvidenceVersion, got.Version)
	}
	if got.Verdict.Outcome != OutcomeRefused || got.Verdict.ExitCode != 4 {
		t.Errorf("verdict: want refused/4, got %s/%d", got.Verdict.Outcome, got.Verdict.ExitCode)
	}
	if len(got.Registry.Checks) != 1 || got.Registry.Checks[0].ID != "a" {
		t.Errorf("the registry snapshot survives the round trip, got %v", got.Registry)
	}
	if len(got.Claims) != 1 || got.Claims[0].ID != "a" {
		t.Errorf("claims survive the round trip, got %v", got.Claims)
	}
	if !got.Settled || got.Samples != 3 {
		t.Errorf("the run's own numbers survive, got settled=%v samples=%d", got.Settled, got.Samples)
	}
}
