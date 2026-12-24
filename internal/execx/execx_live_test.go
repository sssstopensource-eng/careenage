package execx

import (
	"context"
	"errors"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// fakeLive stands in for the bed's four-point check.
type fakeLive struct {
	err   error
	calls int
}

func (f *fakeLive) Check(context.Context) error {
	f.calls++
	return f.err
}

// The live check runs before the command is issued, for reads as well as writes:
// the whole point is that a kubeconfig repointed at a real cluster must not even
// be READ through, which the argument rules alone never covered.
func TestLiveCheckRefusesReadsAndWrites(t *testing.T) {
	live := &fakeLive{err: exitcode.Refusedf("run id mismatch: cluster has %q", "deadbeef")}
	g := New("/kc", "ctx").
		WithOwnership(fakeOwnership{owned: map[string]bool{"app": true}}).
		WithLiveCheck(live)

	for _, args := range [][]string{
		{"get", "pods", "-n", "kube-system"},   // a read the argument rules allow
		{"logs", "pod/x"},                      // another read
		{"apply", "-n", "app", "-f", "x.yaml"}, // a write inside an owned namespace
	} {
		if _, err := g.Kubectl(context.Background(), args...); err == nil {
			t.Errorf("%v: expected a refusal", args)
		} else {
			refused(t, err)
		}
	}
	if live.calls != 3 {
		t.Fatalf("live check ran %d times, want 3", live.calls)
	}
}

// A live check that passes does not mask the ownership rules: the checks compose,
// and the identity is checked first.
func TestLiveCheckRunsBeforeOwnership(t *testing.T) {
	live := &fakeLive{}
	g := New("/kc", "ctx").
		WithOwnership(fakeOwnership{owned: map[string]bool{"app": true}}).
		WithLiveCheck(live)

	if _, err := g.Kubectl(context.Background(), "apply", "-n", "kube-system", "-f", "x.yaml"); err == nil {
		t.Fatal("a write to a foreign namespace must still be refused")
	} else {
		refused(t, err)
	}
	if live.calls != 1 {
		t.Fatalf("live check ran %d times, want 1", live.calls)
	}
}

// A refused argument list costs no API call: the purely local checks come first.
func TestRefusedArgsCostNoLiveCheck(t *testing.T) {
	live := &fakeLive{}
	g := New("/kc", "ctx").WithLiveCheck(live)
	if _, err := g.Kubectl(context.Background(), "delete", "pod", "x"); err == nil {
		t.Fatal("delete must be refused")
	}
	if live.calls != 0 {
		t.Fatalf("live check ran %d times for a refused verb, want 0", live.calls)
	}
}

// helm is the same path, so its commands are checked as well.
func TestLiveCheckAppliesToHelm(t *testing.T) {
	live := &fakeLive{err: exitcode.Refusedf("server minor %q is not the expected %q", "1.30", "1.37")}
	g := New("/kc", "ctx").WithLiveCheck(live)
	if _, err := g.Helm(context.Background(), "install", "x", "./chart"); err == nil {
		t.Fatal("helm must run the live check")
	} else {
		refused(t, err)
	}
}

// A read-only guard is pointed at a REAL context, which carries no run identity,
// so the live check is dropped along with the ownership checker: reading the real
// context must not become a refusal only because the bed path has a check.
func TestReadOnlyGuardDropsTheLiveCheck(t *testing.T) {
	live := &fakeLive{err: exitcode.Refusedf("no run id under the label")}
	g := New("/kc", "prod-admin").WithLiveCheck(live).ReadOnly()

	// The command proceeds to exec and fails there (there is no such kubeconfig
	// or no kubectl); what matters is that it is not a Refusal from the check.
	_, err := g.Kubectl(context.Background(), "get", "nodes")
	var ec *exitcode.Error
	if errors.As(err, &ec) {
		t.Fatalf("read-only guard refused on the bed's live check: %v", err)
	}
	if live.calls != 0 {
		t.Fatalf("live check ran %d times on a read-only guard, want 0", live.calls)
	}
}
