package bed

import (
	"context"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/guard"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// fakeSubstrate stands in for kind so Load's behaviour around a bed that is not
// there can be pinned without a cluster. Exists is the only knob the test reads;
// every other operation is unused on the refusal paths.
type fakeSubstrate struct {
	dir    string
	exists bool
	// identity is what Identity returns: the live facts the four-point check
	// reads. The zero value is a cluster with nothing in it, which every check
	// refuses.
	identity substrate.Identity
	err      error
}

func (f *fakeSubstrate) Create(context.Context, substrate.Spec) (substrate.Identity, error) {
	return substrate.Identity{}, nil
}
func (f *fakeSubstrate) Destroy(context.Context, string) error { return nil }
func (f *fakeSubstrate) KubeconfigPath(_ context.Context, name string) (string, error) {
	return f.dir + "/" + name + ".kubeconfig", nil
}
func (f *fakeSubstrate) Identity(context.Context, string) (substrate.Identity, error) {
	return f.identity, f.err
}
func (f *fakeSubstrate) LoadImage(context.Context, string, string) error { return nil }
func (f *fakeSubstrate) AddNodes(context.Context, string, []substrate.Node) error {
	return nil
}
func (f *fakeSubstrate) Exists(context.Context, string) (bool, error) { return f.exists, nil }

func withFakeSubstrate(t *testing.T, exists bool) {
	t.Helper()
	orig := NewSubstrate
	t.Cleanup(func() { NewSubstrate = orig })
	NewSubstrate = func(kubeconfigDir string) substrate.Substrate {
		return &fakeSubstrate{dir: kubeconfigDir, exists: exists}
	}
}

func saveIdentity(t *testing.T, stateDir, name string) {
	t.Helper()
	id, err := guard.New(name, "1.37", "platform.acme.example/run-id", []string{name + "-control-plane"})
	if err != nil {
		t.Fatal(err)
	}
	if err := id.Save(IdentityPath(stateDir, name)); err != nil {
		t.Fatal(err)
	}
}

// A bed with no local state at all is "no such bed": a refusal, not a failure.
func TestLoadRefusesUnknownBed(t *testing.T) {
	withFakeSubstrate(t, false)

	_, err := Load(context.Background(), Config{Name: "ghost", StateDir: t.TempDir()})
	if err == nil {
		t.Fatal("Load of a bed with no local state returned nil error")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Refused {
		t.Fatalf("exit code = %v, want Refused(4): %v", got, err)
	}
	if !strings.Contains(err.Error(), "no such bed") {
		t.Fatalf("message %q does not say the bed does not exist", err)
	}
}

// Local state whose cluster is gone is STALE, and is told apart from a bed that
// never existed: the remedy (remove the state) is different from a typo'd name.
func TestLoadRefusesStaleState(t *testing.T) {
	stateDir := t.TempDir()
	saveIdentity(t, stateDir, "ghost")
	withFakeSubstrate(t, false)

	_, err := Load(context.Background(), Config{Name: "ghost", StateDir: stateDir})
	if err == nil {
		t.Fatal("Load of a stale bed returned nil error")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Refused {
		t.Fatalf("exit code = %v, want Refused(4): %v", got, err)
	}
	if !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("message %q does not say the cluster is gone", err)
	}
}

// A cluster that exists but whose kubeconfig cannot be read is a refusal that
// names the kubeconfig, rather than the raw client-go "no configuration has been
// provided" at exit 1.
func TestLoadRefusesUnusableKubeconfig(t *testing.T) {
	stateDir := t.TempDir()
	saveIdentity(t, stateDir, "ghost")
	withFakeSubstrate(t, true) // cluster present, but no kubeconfig file was written

	_, err := Load(context.Background(), Config{Name: "ghost", StateDir: stateDir})
	if err == nil {
		t.Fatal("Load with a missing kubeconfig returned nil error")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Refused {
		t.Fatalf("exit code = %v, want Refused(4): %v", got, err)
	}
	if !strings.Contains(err.Error(), "kubeconfig") {
		t.Fatalf("message %q does not name the kubeconfig", err)
	}
}

// The live check is what the guard runs before every command, so a cluster that
// is not this run's must be refused even when the command is a read.
func TestIdentityCheckAcceptsItsOwnClusterAndRefusesOthers(t *testing.T) {
	id, err := guard.New("bed1", "1.37", "platform.acme.example/run-id", []string{"bed1-control-plane"})
	if err != nil {
		t.Fatal(err)
	}
	mine := substrate.Identity{
		ServerURL: "https://127.0.0.1:44443",
		Nodes:     []string{"bed1-control-plane"},
		Minor:     "1.37",
	}

	cases := map[string]struct {
		live  substrate.Identity
		runID string
	}{
		"a second cluster of the same shape, another run id": {live: mine, runID: "00000000000000000000000000000000"},
		"a real cluster: another node set, another host": {
			live:  substrate.Identity{ServerURL: "https://10.0.0.5:6443", Nodes: []string{"ip-10-0-0-5"}, Minor: "1.37"},
			runID: id.RunID,
		},
		"a cluster that carries no run id": {live: mine, runID: ""},
		"a cluster at another minor": {
			live:  substrate.Identity{ServerURL: mine.ServerURL, Nodes: mine.Nodes, Minor: "1.30"},
			runID: id.RunID,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			check := identityCheck{
				sub:      &fakeSubstrate{identity: tc.live},
				identity: id,
				bedName:  "bed1",
				runID:    func(context.Context) (string, error) { return tc.runID, nil },
			}
			err := check.Check(context.Background())
			if got := exitcode.CodeOf(err); got != exitcode.Refused {
				t.Fatalf("exit code = %v, want Refused(4): %v", got, err)
			}
		})
	}

	// The bed's own cluster passes, so the refusals above mean something: a
	// check that refused everything would satisfy them too.
	ok := identityCheck{
		sub:      &fakeSubstrate{identity: mine},
		identity: id,
		bedName:  "bed1",
		runID:    func(context.Context) (string, error) { return id.RunID, nil },
	}
	if err := ok.Check(context.Background()); err != nil {
		t.Fatalf("the bed's own cluster must pass: %v", err)
	}
}
