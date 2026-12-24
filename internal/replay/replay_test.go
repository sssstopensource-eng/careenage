package replay

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

type fakeObserver struct {
	fn func(call int) (State, error)
	n  int
}

func (f *fakeObserver) Observe(context.Context) (State, error) {
	f.n++
	return f.fn(f.n)
}

type fakePlugin struct {
	onApply   func()
	applyErr  error
	assertErr error
}

func (fakePlugin) Name() string                        { return "fake" }
func (fakePlugin) Baseline(context.Context, Env) error { return nil }
func (p fakePlugin) Apply(context.Context, Env) error {
	if p.onApply != nil {
		p.onApply()
	}
	return p.applyErr
}
func (p fakePlugin) Assertions(context.Context, Env) error { return p.assertErr }

func state(uid string) State {
	return State{Objects: map[string]Object{
		"apps/v1/Deployment/ns/app": {
			APIVersion: "apps/v1", Kind: "Deployment", Namespace: "ns", Name: "app",
			UID: uid, Generation: 1, Hash: "sha256:" + uid,
		},
	}}
}

func fastOpts(o *fakeObserver) Options {
	return Options{Observer: o, Interval: 5 * time.Millisecond, Settle: 15 * time.Millisecond, Timeout: 400 * time.Millisecond}
}

// A replay that ends where it started passes, and the probes saw samples.
func TestRunPassesWhenStable(t *testing.T) {
	obs := &fakeObserver{fn: func(int) (State, error) { return state("u1"), nil }}
	res, err := Run(context.Background(), fakePlugin{}, Env{}, fastOpts(obs))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Samples == 0 {
		t.Fatal("expected the probes to sample the state")
	}
	if !res.Settled {
		t.Fatal("expected the state to settle")
	}
	if len(res.Diffs) != 0 {
		t.Fatalf("expected no diffs, got %v", res.Diffs)
	}
}

// A recreation across the apply fails the run (exit 1).
func TestRunFailsOnRecreation(t *testing.T) {
	changed := false
	obs := &fakeObserver{fn: func(int) (State, error) {
		if changed {
			return state("u2"), nil
		}
		return state("u1"), nil
	}}
	p := fakePlugin{onApply: func() { changed = true }}
	_, err := Run(context.Background(), p, Env{}, fastOpts(obs))
	if err == nil {
		t.Fatal("a recreated object must fail the replay")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Fail {
		t.Fatalf("exit code = %v, want Fail(1): %v", got, err)
	}
}

// A state that never settles is RUN INVALID (exit 2), not a pass.
func TestRunInvalidWhenNeverSettles(t *testing.T) {
	i := 0
	obs := &fakeObserver{fn: func(int) (State, error) {
		i++
		return state("u" + string(rune('a'+i%26))), nil
	}}
	_, err := Run(context.Background(), fakePlugin{}, Env{}, fastOpts(obs))
	if err == nil {
		t.Fatal("a never-settling state must not pass")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Baseline {
		t.Fatalf("exit code = %v, want Baseline(2) RUN INVALID: %v", got, err)
	}
}

// A baseline that saw nothing is RUN INVALID (exit 2).
func TestRunInvalidOnEmptyBaseline(t *testing.T) {
	obs := &fakeObserver{fn: func(int) (State, error) { return State{Objects: map[string]Object{}}, nil }}
	_, err := Run(context.Background(), fakePlugin{}, Env{}, fastOpts(obs))
	if got := exitcode.CodeOf(err); got != exitcode.Baseline {
		t.Fatalf("exit code = %v, want Baseline(2) RUN INVALID: %v", got, err)
	}
}

// A failed apply fails the run even if the state happens to look unchanged.
func TestRunFailsOnApplyError(t *testing.T) {
	obs := &fakeObserver{fn: func(int) (State, error) { return state("u1"), nil }}
	p := fakePlugin{applyErr: context.DeadlineExceeded}
	_, err := Run(context.Background(), p, Env{}, fastOpts(obs))
	if err == nil || exitcode.CodeOf(err) != exitcode.Fail {
		t.Fatalf("a failed apply must fail the replay, got %v", err)
	}
}

// An apply that finishes inside one probe interval must still be observed: a
// fast, successful apply is not a run that saw nothing. With an interval longer
// than the whole run, the ONLY possible sample is the one taken at the start of
// the apply window, so a pass here means that sample happened.
func TestRunSamplesEvenWhenApplyIsInstant(t *testing.T) {
	obs := &fakeObserver{fn: func(int) (State, error) { return state("u1"), nil }}
	opt := Options{Observer: obs, Interval: time.Hour, Settle: 15 * time.Millisecond, Timeout: 400 * time.Millisecond}
	res, err := Run(context.Background(), fakePlugin{}, Env{}, opt)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Samples == 0 {
		t.Fatal("an instant apply produced no sample, so a successful run would be RUN INVALID")
	}
	if !res.Settled {
		t.Fatal("a settle must not outlast its own timeout when the interval is large")
	}
}

func TestCompareClassifies(t *testing.T) {
	before := State{Objects: map[string]Object{
		"a": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "a", UID: "u", Generation: 1, Hash: "h"},
		"b": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "b", UID: "u", Generation: 1, Hash: "h"},
		"c": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "c", UID: "u", Generation: 1, Hash: "h"},
	}}
	after := State{Objects: map[string]Object{
		"a": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "a", UID: "u", Generation: 1, Hash: "h"},  // unchanged
		"b": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "b", UID: "u2", Generation: 1, Hash: "h"}, // recreated
		"c": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "c", UID: "u", Generation: 2, Hash: "h2"}, // changed
		"d": {APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "d", UID: "u", Generation: 1, Hash: "h"},  // added
	}}
	// "e" was in before but not after -> removed.
	before.Objects["e"] = Object{APIVersion: "v1", Kind: "ConfigMap", Namespace: "ns", Name: "e", UID: "u", Generation: 1, Hash: "h"}

	diffs := Compare(before, after)
	kinds := map[DiffKind][]string{}
	for _, d := range diffs {
		kinds[d.Kind] = append(kinds[d.Kind], d.Key)
	}
	if len(kinds[DiffRecreated]) != 1 || kinds[DiffRecreated][0] != "b" {
		t.Errorf("recreated = %v, want [b]", kinds[DiffRecreated])
	}
	if len(kinds[DiffRemoved]) != 1 || kinds[DiffRemoved][0] != "e" {
		t.Errorf("removed = %v, want [e]", kinds[DiffRemoved])
	}
	if len(kinds[DiffAdded]) != 1 || kinds[DiffAdded][0] != "d" {
		t.Errorf("added = %v, want [d]", kinds[DiffAdded])
	}
	if len(kinds[DiffChanged]) != 1 || kinds[DiffChanged][0] != "c" {
		t.Errorf("changed = %v, want [c]", kinds[DiffChanged])
	}
	// Only "b" and "e" broke the platform.
	broken := Broken(diffs)
	if len(broken) != 2 {
		t.Fatalf("broken = %v, want recreated b and removed e", broken)
	}
}

// The content hash ignores the fields that change without the object changing.
func TestObjectHashIgnoresVolatile(t *testing.T) {
	base := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x","namespace":"ns","uid":"u1","resourceVersion":"1","creationTimestamp":"2020-01-01T00:00:00Z","generation":1,"annotations":{"deployment.kubernetes.io/revision":"1"}},"data":{"k":"v"},"status":{"a":1}}`
	changed := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x","namespace":"ns","uid":"u2","resourceVersion":"999","creationTimestamp":"2021-01-01T00:00:00Z","generation":7,"managedFields":[{"x":1}]},"data":{"k":"v"}}`
	h1, err := ObjectHash(json.RawMessage(base))
	if err != nil {
		t.Fatal(err)
	}
	h2, err := ObjectHash(json.RawMessage(changed))
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("volatile fields changed the hash: %s vs %s", h1, h2)
	}
	// A real content change does change the hash.
	real := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x","namespace":"ns"},"data":{"k":"different"}}`
	h3, err := ObjectHash(json.RawMessage(real))
	if err != nil {
		t.Fatal(err)
	}
	if h3 == h1 {
		t.Fatal("a real content change must change the hash")
	}
}
