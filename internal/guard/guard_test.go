package guard

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

func TestRunIDUniqueAndHex(t *testing.T) {
	seen := map[string]bool{}
	for n := 0; n < 1000; n++ {
		id, err := NewRunID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != 32 {
			t.Fatalf("run id %q not 32 hex chars", id)
		}
		if seen[id] {
			t.Fatalf("duplicate run id %q", id)
		}
		seen[id] = true
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "beds", "bed1", "identity.json")
	id, err := New("bed1", "1.37", "example.com/run-id", []string{"bed1-control-plane", "bed1-worker"})
	if err != nil {
		t.Fatal(err)
	}
	if err := id.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != id.RunID || got.BedName != id.BedName || got.Minor != id.Minor {
		t.Fatalf("round trip mismatch: %+v vs %+v", got, id)
	}
}

func baseIdentity(t *testing.T) *Identity {
	t.Helper()
	id, err := New("bed1", "1.37", "example.com/run-id", []string{"bed1-control-plane"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func goodFacts(id *Identity) Facts {
	return Facts{
		ServerURL: "https://127.0.0.1:44443",
		Nodes:     []string{"bed1-control-plane"},
		Minor:     id.Minor,
		RunID:     id.RunID,
	}
}

func TestVerifyAcceptsMatchingFacts(t *testing.T) {
	id := baseIdentity(t)
	if err := id.Verify(goodFacts(id), nil); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
}

func TestVerifyRefusesEachFault(t *testing.T) {
	id := baseIdentity(t)

	cases := map[string]struct {
		mutate       func(*Facts)
		allowedHosts []string
	}{
		"non-loopback server": {
			mutate: func(f *Facts) { f.ServerURL = "https://10.0.0.5:6443" },
		},
		"declared CI host allowed": {
			mutate:       func(f *Facts) { f.ServerURL = "https://ci-1.internal:6443" },
			allowedHosts: []string{"ci-1.internal"},
		},
		"wrong node set": {
			mutate: func(f *Facts) { f.Nodes = []string{"someone-elses-cluster"} },
		},
		"wrong minor": {
			mutate: func(f *Facts) { f.Minor = "1.30" },
		},
		"missing run id": {
			mutate: func(f *Facts) { f.RunID = "" },
		},
		"mismatched run id": {
			mutate: func(f *Facts) { f.RunID = "deadbeef" },
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := goodFacts(id)
			tc.mutate(&f)
			err := id.Verify(f, tc.allowedHosts)
			wantRefused := name != "declared CI host allowed"
			if wantRefused {
				var ec *exitcode.Error
				if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
					t.Fatalf("expected Refused, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("expected pass for allowed CI host, got %v", err)
			}
		})
	}
}

func TestVerifyRefusesSecondClusterSameShape(t *testing.T) {
	// A second cluster with the same node names and minor but a different run
	// ID — exactly the scenario milestone 1 must refuse.
	id := baseIdentity(t)
	f := goodFacts(id)
	f.RunID = "00000000000000000000000000000000"
	err := id.Verify(f, nil)
	var ec *exitcode.Error
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Fatalf("expected Refused for foreign run id, got %v", err)
	}
	if ec.Code.Proof() {
		t.Fatal("a refusal must never count as proof")
	}
}
