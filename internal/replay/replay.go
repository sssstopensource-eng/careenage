// Package replay runs a platform change from ref A to ref B over the same state
// and reports whether anything broke or was recreated.
//
// The shape is fixed by goal.md: a replay plugin has the same hooks (baseline at
// the from-ref, apply to the to-ref, probes through the apply, state assertions,
// and a negative control), the runner owns the exit codes and `RUN INVALID`, and
// state is compared by UID, generation and content hash - never by
// resourceVersion, which changes on every write and would make every replay look
// like a change.
package replay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
)

// Object is one observed Kubernetes object, reduced to what a replay compares.
type Object struct {
	APIVersion string
	Kind       string
	Namespace  string
	Name       string
	// UID changes if - and only if - the object was deleted and recreated.
	UID string
	// Generation increments on every spec change. A change in generation is a
	// normal update; a change in UID is a recreation.
	Generation int64
	// Hash is a content hash of the object's spec, with volatile metadata
	// removed, so a real content change is visible and resourceVersion churn is
	// not.
	Hash string
}

// Key identifies the object across snapshots.
func (o Object) Key() string {
	return o.APIVersion + "/" + o.Kind + "/" + o.Namespace + "/" + o.Name
}

// State is a set of observed objects keyed by Object.Key.
type State struct {
	Objects map[string]Object
}

// Len is the number of objects in the state.
func (s State) Len() int { return len(s.Objects) }

// DiffKind classifies one difference between two states.
type DiffKind string

const (
	// DiffRecreated: same object, different UID - it was deleted and recreated.
	DiffRecreated DiffKind = "recreated"
	// DiffRemoved: an object present before is gone.
	DiffRemoved DiffKind = "removed"
	// DiffAdded: an object that was not there before.
	DiffAdded DiffKind = "added"
	// DiffChanged: same object, same UID, different content.
	DiffChanged DiffKind = "changed"
)

// Diff is one difference.
type Diff struct {
	Kind   DiffKind
	Key    string
	Detail string
}

// String renders a diff for a log line.
func (d Diff) String() string {
	if d.Detail == "" {
		return fmt.Sprintf("%s %s", d.Kind, d.Key)
	}
	return fmt.Sprintf("%s %s (%s)", d.Kind, d.Key, d.Detail)
}

// Broken returns the diffs that mean the platform did not survive the change: an
// object was recreated or removed. An added or changed object is reported but is
// not a break - an upgrade is expected to change things and to add objects (a new
// ReplicaSet, a new ConfigMap key).
func Broken(diffs []Diff) []Diff {
	var out []Diff
	for _, d := range diffs {
		if d.Kind == DiffRecreated || d.Kind == DiffRemoved {
			out = append(out, d)
		}
	}
	return out
}

// Compare reports every difference between before and after, sorted.
func Compare(before, after State) []Diff {
	var out []Diff
	for _, key := range sortedKeys(before.Objects) {
		b := before.Objects[key]
		a, ok := after.Objects[key]
		if !ok {
			out = append(out, Diff{Kind: DiffRemoved, Key: key})
			continue
		}
		switch {
		case a.UID != b.UID:
			out = append(out, Diff{Kind: DiffRecreated, Key: key, Detail: b.UID + " -> " + a.UID})
		case a.Generation != b.Generation || a.Hash != b.Hash:
			out = append(out, Diff{Kind: DiffChanged, Key: key,
				Detail: fmt.Sprintf("generation %d -> %d, hash %s", b.Generation, a.Generation, cmp(b.Hash, a.Hash))})
		}
	}
	for _, key := range sortedKeys(after.Objects) {
		if _, ok := before.Objects[key]; !ok {
			out = append(out, Diff{Kind: DiffAdded, Key: key})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func cmp(a, b string) string {
	if a == b {
		return "same"
	}
	return "different"
}

// Observer reads the live state a replay compares.
type Observer interface {
	Observe(ctx context.Context) (State, error)
}

// Plugin is one replay: it knows how to bring the platform to each ref and how
// to assert the result. Every replay implements the same hooks, so adding one is
// writing a plugin, not copying a tool.
type Plugin interface {
	// Name identifies the replay.
	Name() string
	// Baseline brings the platform to the from-ref state.
	Baseline(ctx context.Context, env Env) error
	// Apply brings the platform to the to-ref state over the same state.
	Apply(ctx context.Context, env Env) error
	// Assertions runs the replay's declarative state assertions, if any.
	Assertions(ctx context.Context, env Env) error
}

// Env is what a plugin needs: the guarded path, the infra refs (materialised),
// the namespace the platform lands in, and the cache.
type Env struct {
	Guard     *execx.Guard
	FromRef   string
	ToRef     string
	FromDir   string
	ToDir     string
	Namespace string
	// Context is the kube context name, for tools that take one (chainsaw).
	Context string
	// CacheEndpoint is the image cache's loopback endpoint, for a replay that
	// installs a chart which was mirrored into the cache. Empty means no cache is
	// known, and a plugin that needs one refuses rather than guessing an address.
	CacheEndpoint string
	Log           io.Writer
}

func (e Env) logf(format string, a ...any) {
	if e.Log != nil {
		fmt.Fprintf(e.Log, format+"\n", a...)
	}
}

// Options configure a run.
type Options struct {
	// Observer reads the live state.
	Observer Observer
	// Interval is how often probes sample the state.
	Interval time.Duration
	// Settle is how long the state must be stable before the run is done.
	Settle time.Duration
	// Timeout bounds both the apply and the settle.
	Timeout time.Duration
	// Log receives progress.
	Log io.Writer
}

func (o Options) withDefaults() Options {
	if o.Interval <= 0 {
		o.Interval = 2 * time.Second
	}
	if o.Settle <= 0 {
		o.Settle = 10 * time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	return o
}

// Result is what a replay produced.
type Result struct {
	Plugin  string
	FromRef string
	ToRef   string
	Diffs   []Diff
	// Samples is how many times the state was observed through the apply. Zero
	// samples means the run saw nothing and is RUN INVALID.
	Samples int
	// Settled reports whether the state stopped changing.
	Settled bool
}

// Run drives a replay: baseline, probes through the apply, a bounded settle, the
// plugin's assertions, and a comparison by UID, generation and content hash.
//
// It returns a Result and an error. The error carries the exit code: a break or
// recreation is Fail (1), a run that saw nothing is RUN INVALID (2), a refusal is
// 4, and anything else that stopped the replay is Fail.
func Run(ctx context.Context, plugin Plugin, env Env, opt Options) (*Result, error) {
	opt = opt.withDefaults()
	if opt.Observer == nil {
		return nil, fmt.Errorf("replay %s: no observer", plugin.Name())
	}
	res := &Result{Plugin: plugin.Name(), FromRef: env.FromRef, ToRef: env.ToRef}

	env.logf("replay %s: baseline at %s", plugin.Name(), env.FromRef)
	if err := plugin.Baseline(ctx, env); err != nil {
		return res, fmt.Errorf("baseline at %s: %w", env.FromRef, err)
	}
	before, err := opt.Observer.Observe(ctx)
	if err != nil {
		return res, err
	}
	if before.Len() == 0 {
		return res, exitcode.Invalidf("replay %s: the baseline saw no objects, so nothing was compared", plugin.Name())
	}

	// Probes run continuously through the apply, so a recreation mid-change is
	// caught even if the final state looks fine.
	probeCtx, stopProbes := context.WithCancel(ctx)
	defer stopProbes() // also covers the RUN INVALID return before the explicit stop below
	probes := make(chan State, 64)
	go func() {
		defer close(probes)
		ticker := time.NewTicker(opt.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				st, err := opt.Observer.Observe(probeCtx)
				if err != nil {
					return
				}
				select {
				case probes <- st:
				default:
				}
			}
		}
	}()

	// Sample ONCE at the start of the apply window, before calling Apply. The
	// prober samples through the apply, so the window must be bracketed even
	// when the apply finishes inside a single interval: without this, a fast
	// apply is observed zero times, and zero samples is RUN INVALID - a
	// successful run would read as one that saw nothing. A sample the observer
	// cannot take is RUN INVALID too, never a pass.
	first, err := opt.Observer.Observe(ctx)
	if err != nil {
		return res, exitcode.Invalidf("replay %s: the first probe could not read the state (RUN INVALID): %v", plugin.Name(), err)
	}

	env.logf("replay %s: apply %s over %s", plugin.Name(), env.ToRef, env.FromRef)
	applyErr := plugin.Apply(ctx, env)
	// Give the final probe a moment, then stop. Bounded, so a large probe
	// interval cannot make this wait outlast the run's own timeout.
	time.Sleep(boundedWait(opt.Interval, time.Second))
	stopProbes()

	samples := []State{first}
	for st := range probes {
		samples = append(samples, st)
	}
	res.Samples = len(samples)

	after, err := settle(ctx, opt, env)
	if err != nil {
		return res, err
	}
	res.Settled = true

	if applyErr == nil {
		// Only the plugin's own assertions when the apply itself succeeded.
		if err := plugin.Assertions(ctx, env); err != nil {
			return res, fmt.Errorf("assertions: %w", err)
		}
	}

	// A run that saw nothing through the apply produced no evidence, whatever
	// the final state looks like.
	if res.Samples == 0 {
		return res, exitcode.Invalidf("replay %s: the probes saw no sample through the apply (RUN INVALID)", plugin.Name())
	}

	res.Diffs = Compare(before, after)
	// Fold in churn observed mid-apply: a recreation between two samples is a
	// break even if the object is back to normal at the end.
	for i := 1; i < len(samples); i++ {
		for _, d := range Broken(Compare(samples[i-1], samples[i])) {
			res.Diffs = append(res.Diffs, Diff{Kind: d.Kind, Key: d.Key, Detail: "during apply: " + d.Detail})
		}
	}

	if applyErr != nil {
		return res, fmt.Errorf("apply at %s: %w", env.ToRef, applyErr)
	}
	if broken := Broken(res.Diffs); len(broken) > 0 {
		for _, d := range broken {
			env.logf("  BROKE: %s", d)
		}
		return res, fmt.Errorf("replay %s: %d object(s) broke or were recreated across %s -> %s",
			plugin.Name(), len(broken), env.FromRef, env.ToRef)
	}
	return res, nil
}

// settle polls until the state has been unchanged for Settle, or Timeout passes.
func settle(ctx context.Context, opt Options, env Env) (State, error) {
	deadline := time.Now().Add(opt.Timeout)
	var last State
	stableSince := time.Now()
	for {
		cur, err := opt.Observer.Observe(ctx)
		if err != nil {
			return State{}, err
		}
		if last.Objects != nil && len(Compare(last, cur)) == 0 {
			if time.Since(stableSince) >= opt.Settle {
				return cur, nil
			}
		} else {
			stableSince = time.Now()
		}
		last = cur
		if time.Now().After(deadline) {
			env.logf("replay: the state did not settle within %s", opt.Timeout)
			return cur, exitcode.Invalidf("replay: the state never settled within %s; the platform is still changing", opt.Timeout)
		}
		select {
		case <-ctx.Done():
			return State{}, ctx.Err()
		case <-time.After(boundedWait(time.Until(deadline), opt.Interval)):
		}
	}
}

// boundedWait returns d, capped at max, and never negative. It keeps a wait
// bounded by the run's own timeout even when a caller configures a large probe
// interval: nothing here may block for longer than the deadline it is under.
func boundedWait(d, max time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if d > max {
		return max
	}
	return d
}

func sortedKeys(m map[string]Object) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ObjectHash hashes an object's content with the volatile fields removed, so a
// real change is visible and resourceVersion/status churn is not.
func ObjectHash(raw json.RawMessage) (string, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("parse object: %w", err)
	}
	stripVolatile(obj)
	canonical, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("canonicalise object: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// stripVolatile removes the fields that change without the object changing:
// server-assigned metadata, and status.
func stripVolatile(obj map[string]any) {
	delete(obj, "status")
	md, ok := obj["metadata"].(map[string]any)
	if !ok {
		return
	}
	for _, k := range []string{
		"resourceVersion", "uid", "creationTimestamp", "generation",
		"managedFields", "selfLink", "deletionTimestamp", "annotations",
	} {
		delete(md, k)
	}
}
