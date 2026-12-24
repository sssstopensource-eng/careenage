package replay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// EvidenceVersion is the version of the evidence bundle's own format. A bundle
// states which version it is so a reader can refuse one it does not understand
// rather than guess at it.
const EvidenceVersion = 1

// Evidence is the machine-readable record of one replay run.
//
// A replay's verdict is an exit code, and an exit code on its own cannot be
// audited after the job that produced it is gone. The bundle is what makes a
// green run reviewable later: the refs that were compared, the samples the
// probes took, the diffs, the run's own log, the claims the run is evidence for,
// and a snapshot of the registry it was measured against.
type Evidence struct {
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	// Bed is the bed the run happened on, for a bundle that outlives the bed.
	Bed string `json:"bed,omitempty"`
	// Plugin, FromRef, ToRef and Namespace identify what was compared where.
	Plugin     string    `json:"plugin"`
	FromRef    string    `json:"from_ref"`
	ToRef      string    `json:"to_ref"`
	Namespace  string    `json:"namespace,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	// Samples is how many times the state was observed through the apply. Zero
	// samples is RUN INVALID, whatever the final state looks like.
	Samples int `json:"samples"`
	// Settled reports whether the state stopped changing within the timeout.
	Settled bool `json:"settled"`
	// Diffs is every difference the run saw, including the ones that are not
	// failures (an upgrade is expected to add and change objects).
	Diffs []EvidenceDiff `json:"diffs"`
	// Verdict is the run's exit code and what it means.
	Verdict Verdict `json:"verdict"`
	// Log is the run's own progress output, kept with the result so the bundle
	// can be read without the CI job's console log.
	Log []string `json:"log"`
	// Claims are the registry checks this run is evidence for. Empty when the
	// caller did not say which proof the run is (see SnapshotRegistry).
	Claims []EvidenceClaim `json:"claims"`
	// Registry is the snapshot of the fidelity registry the run was measured
	// against.
	Registry EvidenceRegistry `json:"registry"`
}

// EvidenceDiff is one difference, in the bundle's own shape.
type EvidenceDiff struct {
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Detail string `json:"detail,omitempty"`
}

// Verdict is the run's outcome: the exit code and the word for it.
type Verdict struct {
	ExitCode int    `json:"exit_code"`
	Outcome  string `json:"outcome"`
	// Detail carries the error the run returned, when it returned one.
	Detail string `json:"detail,omitempty"`
}

// Outcome words. They are deliberately the contract's words, not synonyms:
// "pass" is exit 0, "fail" is exit 1, "run-invalid" is exit 2 (nothing was
// proven), "transient" is exit 3, "refused" is exit 4.
const (
	OutcomePass       = "pass"
	OutcomeFail       = "fail"
	OutcomeRunInvalid = "run-invalid"
	OutcomeTransient  = "transient"
	OutcomeRefused    = "refused"
)

// VerdictFor turns a run's error into a verdict. A nil error is a pass; every
// other error carries its exit code, and the message is kept so a reader can see
// why without the CI log.
func VerdictFor(err error) Verdict {
	code := exitcode.CodeOf(err)
	v := Verdict{ExitCode: int(code)}
	switch code {
	case exitcode.Pass:
		v.Outcome = OutcomePass
	case exitcode.Fail:
		v.Outcome = OutcomeFail
	case exitcode.Baseline:
		v.Outcome = OutcomeRunInvalid
	case exitcode.Transient:
		v.Outcome = OutcomeTransient
	case exitcode.Refused:
		v.Outcome = OutcomeRefused
	default:
		v.Outcome = "unknown"
	}
	if err != nil {
		v.Detail = err.Error()
	}
	return v
}

// EvidenceClaim is one registry claim the run is evidence for.
type EvidenceClaim struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

// EvidenceRegistry is a snapshot of the fidelity registry at the moment of the
// run: the claims and the calibration each was measured against. It is what lets
// a bundle be read years later without wondering which numbers were pinned when
// the run happened.
type EvidenceRegistry struct {
	Version int             `json:"version"`
	Checks  []EvidenceCheck `json:"checks"`
}

// EvidenceCheck is one registry check, reduced to what calibrates a run.
type EvidenceCheck struct {
	ID              string            `json:"id"`
	Tag             string            `json:"tag"`
	KubernetesMinor string            `json:"kubernetes_minor"`
	Emulator        string            `json:"emulator,omitempty"`
	Pins            map[string]string `json:"pins,omitempty"`
	CRDs            map[string]string `json:"crds,omitempty"`
}

// EvidenceSource is what the bundle needs from a registry check. The caller maps
// its own registry types onto it, so the replay package does not depend on the
// registry's schema.
type EvidenceSource struct {
	ID              string
	Tag             string
	Evidence        string
	KubernetesMinor string
	Emulator        string
	Pins            map[string]string
	CRDs            map[string]string
}

// SnapshotRegistry builds the bundle's registry snapshot, and the claims the run
// is evidence for: a claim is referenced when its own evidence field names the
// proof (the script or file) that ran this replay. An empty proof references no
// claim, and the whole snapshot is recorded either way - a bundle with no
// referenced claim is still a bundle with the numbers it was measured against.
func SnapshotRegistry(version int, checks []EvidenceSource, proof string) (EvidenceRegistry, []EvidenceClaim) {
	reg := EvidenceRegistry{Version: version, Checks: make([]EvidenceCheck, 0, len(checks))}
	var claims []EvidenceClaim
	for _, c := range checks {
		reg.Checks = append(reg.Checks, EvidenceCheck{
			ID:              c.ID,
			Tag:             c.Tag,
			KubernetesMinor: c.KubernetesMinor,
			Emulator:        c.Emulator,
			Pins:            c.Pins,
			CRDs:            c.CRDs,
		})
		if proof != "" && referencesProof(c.Evidence, proof) {
			claims = append(claims, EvidenceClaim{ID: c.ID, Tag: c.Tag})
		}
	}
	return reg, claims
}

// referencesProof reports whether a claim's evidence field names a proof. The
// evidence field is a comma-separated list of paths, so a proof matches when it
// is one of the entries - not when it merely shares a prefix.
func referencesProof(evidence, proof string) bool {
	proof = strings.TrimSpace(proof)
	if proof == "" {
		return false
	}
	for _, part := range strings.Split(evidence, ",") {
		if strings.TrimSpace(part) == proof {
			return true
		}
	}
	return false
}

// MarshalEvidence renders a bundle as the JSON that is written to disk.
func MarshalEvidence(e Evidence) ([]byte, error) {
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal evidence: %w", err)
	}
	return append(raw, '\n'), nil
}

// WriteEvidence writes the bundle to path, creating the parent directory.
func WriteEvidence(path string, e Evidence) error {
	raw, err := MarshalEvidence(e)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
