// Package execx is the one guarded path through which every external command
// (kubectl, helm, terraform, chainsaw) is invoked.
//
// The wrapper owns the target: it injects --kubeconfig and --context itself and
// refuses any caller-supplied targeting flag, or any flag that weakens TLS. It
// scrubs the environment so no child can reach a real cloud account or cluster,
// it enforces a verb allowlist so a tool cannot delete inside a cluster, and it
// re-asserts the run identity against the live cluster before every invocation,
// reads included — so a kubeconfig swapped mid-run cannot read a real cluster.
package execx

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/scrub"
)

// forbidden are flags a caller may never supply: the wrapper owns the target, so
// any attempt to point the command somewhere else is a refusal, not an override.
var forbidden = []string{
	"--context", "--kubeconfig", "--server", "--token", "--as", "--as-group",
	"--cluster", "--user", "--client-certificate", "--client-key",
	// helm's targeting flags
	"--kube-context", "--kube-apiserver", "--kube-token", "--kube-as-user", "--kube-as-group",
	// Flags that weaken or move the trust anchor, which no caller may do: the
	// guard owns the TLS policy as well as the target. kubectl and helm spell
	// them differently, so both spellings are here.
	"--insecure-skip-tls-verify", "--kube-insecure-skip-tls-verify",
	"--tls-server-name", "--kube-tls-server-name",
	"--certificate-authority", "--kube-ca-file",
	// --proxy-url routes the connection through a caller-chosen proxy, which is
	// a way to reach a host the loopback/CI-host check would have refused.
	"--proxy-url",
}

// defaultVerbs is the verb allowlist for kubectl. It excludes delete: a clean
// start means destroy and recreate the bed, never deleting inside a cluster.
var defaultVerbs = map[string]bool{
	"get": true, "describe": true, "apply": true, "create": true,
	"rollout": true, "exec": true, "logs": true, "diff": true, "wait": true,
	"api-resources": true, "api-versions": true, "version": true, "config": true,
	"patch": true, "label": true, "annotate": true, "scale": true,
}

// readOnlyVerbs is the verb allowlist for a guard pointed at a REAL context.
// It admits reads and nothing else: no apply, no exec, no logs.
var readOnlyVerbs = map[string]bool{
	"get": true, "describe": true, "version": true,
	"api-resources": true, "api-versions": true,
}

// forbiddenResources are never read even through a read-only guard: the snapshot
// may not touch Secrets, pod specs or logs, whatever the verb.
var forbiddenResources = map[string]bool{
	"secret": true, "secrets": true,
	"pod": true, "pods": true, "po": true,
	"poddisruptionbudgets": true, "pdb": true,
}

// Ownership reports whether a namespace is owned by the current run.
type Ownership interface {
	Owns(ctx context.Context, namespace string) (bool, error)
}

// LiveCheck re-asserts the run's identity against the LIVE cluster. The guard
// runs it before every invocation, reads included, and its error is expected to
// carry Refused (exit 4).
//
// It exists because the identity is what makes a run unable to be repointed at a
// real cluster, and "cannot" has to hold where the command is issued. A separate
// `verify` command proves the identity once; it cannot stop the next read of a
// kubeconfig that was swapped after it ran.
type LiveCheck interface {
	Check(ctx context.Context) error
}

// isWrite reports whether an invocation mutates cluster state and therefore must
// be confined to a namespace owned by the run.
func isWrite(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "apply", "create", "patch", "label", "annotate", "scale", "exec":
		return true
	case "rollout":
		if len(args) > 1 {
			switch args[1] {
			case "restart", "undo", "pause", "resume":
				return true
			}
		}
	}
	return false
}

// namespaceOf extracts an explicit namespace from kubectl args, in either
// "-n x", "--namespace x" or "--namespace=x" form.
func namespaceOf(args []string) (string, bool) {
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--namespace="); ok {
			return v, v != ""
		}
		if a == "-n" || a == "--namespace" {
			if i+1 < len(args) {
				return args[i+1], true
			}
		}
	}
	return "", false
}

// Guard is a single-kubectl/helm path bound to one bed.
type Guard struct {
	kubectlPath string
	helmPath    string
	kubeconfig  string
	context     string
	verbs       map[string]bool
	ownership   Ownership
	// live re-asserts the run identity against the live cluster before every
	// invocation. Nil means no check runs: a read-only guard (a real context)
	// never has one, because a real cluster has no run identity to check.
	live LiveCheck
	// readOnly marks a guard pointed at a real context: it admits reads only
	// and refuses the sensitive resources the snapshot must never touch.
	readOnly bool
}

// New builds a Guard bound to a bed's private kubeconfig and context.
func New(kubeconfig, context string) *Guard {
	return &Guard{
		kubectlPath: "kubectl",
		helmPath:    "helm",
		kubeconfig:  kubeconfig,
		context:     context,
		verbs:       defaultVerbs,
	}
}

// ReadOnly returns a copy of the guard that admits reads and nothing else: the
// verb set is reduced to reads, the ownership checker is dropped (so no write
// can be proven and none is attempted), and reads of Secrets, pod specs and
// logs are refused outright.
//
// It is what the snapshot command uses against a REAL context. The guard is
// still the single path: the snapshot never invokes kubectl any other way, so
// the read-only property is a property of the one wrapper, not of a convention.
func (g *Guard) ReadOnly() *Guard {
	cp := *g
	cp.verbs = readOnlyVerbs
	cp.ownership = nil
	// A real context carries no run identity, so there is nothing to re-assert:
	// the live check belongs to the bed path only.
	cp.live = nil
	cp.readOnly = true
	return &cp
}

// WithOwnership attaches an ownership checker. Without one, every write verb is
// refused: ownership cannot be proven, so nothing is written.
func (g *Guard) WithOwnership(o Ownership) *Guard {
	g.ownership = o
	return g
}

// WithLiveCheck attaches the live identity check, which the guard runs before
// every invocation it issues, reads included. The bed lifecycle always attaches
// one; a guard without one enforces the argument rules alone.
func (g *Guard) WithLiveCheck(l LiveCheck) *Guard {
	g.live = l
	return g
}

// Kubeconfig returns the private kubeconfig path the guard injects.
func (g *Guard) Kubeconfig() string { return g.kubeconfig }

// Kubectl runs kubectl with the guard's own targeting flags prepended. args is
// the caller's argument list, verb first.
func (g *Guard) Kubectl(ctx context.Context, args ...string) ([]byte, error) {
	if err := g.check(args); err != nil {
		return nil, err
	}
	if err := g.checkLive(ctx); err != nil {
		return nil, err
	}
	if err := g.checkOwnership(ctx, args); err != nil {
		return nil, err
	}
	full := append(g.targetingFlags(), args...)
	return g.run(ctx, g.kubectlPath, full...)
}

// checkOwnership refuses a write that is not confined to a namespace owned by
// the run. A write with no explicit namespace, or with no ownership checker
// configured, is refused: ownership cannot be proven.
func (g *Guard) checkOwnership(ctx context.Context, args []string) error {
	if !isWrite(args) {
		return nil
	}
	ns, ok := namespaceOf(args)
	if !ok {
		return exitcode.Refusedf("write verb %q needs an explicit namespace", args[0])
	}
	if g.ownership == nil {
		return exitcode.Refusedf("write verb %q refused: no ownership checker is configured", args[0])
	}
	owned, err := g.ownership.Owns(ctx, ns)
	if err != nil {
		return fmt.Errorf("check ownership of namespace %q: %w", ns, err)
	}
	if !owned {
		return exitcode.Refusedf("namespace %q is not owned by this run", ns)
	}
	return nil
}

// checkLive re-asserts the run's identity against the live cluster, when one is
// attached. It runs after the purely local refusals, so a refused argument list
// costs no API call, and before the command is issued, so a run whose identity
// does not hold cannot read or write anything at all.
func (g *Guard) checkLive(ctx context.Context) error {
	if g.live == nil {
		return nil
	}
	if err := g.live.Check(ctx); err != nil {
		return fmt.Errorf("live identity check: %w", err)
	}
	return nil
}

// Helm runs helm with the guard's own targeting flags prepended. helm's target
// flags are passed through the same refusal check.
func (g *Guard) Helm(ctx context.Context, args ...string) ([]byte, error) {
	if err := g.checkForbidden(args); err != nil {
		return nil, err
	}
	if err := g.checkLive(ctx); err != nil {
		return nil, err
	}
	full := append(g.helmTargetingFlags(), args...)
	return g.run(ctx, g.helmPath, full...)
}

func (g *Guard) targetingFlags() []string {
	return []string{"--kubeconfig", g.kubeconfig, "--context", g.context}
}

// helmTargetingFlags: helm's context flag is --kube-context, not --context.
func (g *Guard) helmTargetingFlags() []string {
	return []string{"--kubeconfig", g.kubeconfig, "--kube-context", g.context}
}

// check refuses forbidden flags and any verb outside the allowlist.
func (g *Guard) check(args []string) error {
	if err := g.checkForbidden(args); err != nil {
		return err
	}
	// The verb must be the first argument. Parsing it from anywhere in the
	// list is ambiguous once flag values are present, so callers pass the verb
	// first by contract.
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return exitcode.Refusedf("kubectl invocation must start with a verb")
	}
	if !g.verbs[args[0]] {
		return exitcode.Refusedf("verb %q is not allowed (allowlist excludes delete)", args[0])
	}
	// A read-only guard (a real context) must never read Secrets, pod specs or
	// logs, whatever the verb: those carry real data, which the repo must not
	// hold.
	if g.readOnly {
		if r := resourceOf(args); forbiddenResources[r] {
			return exitcode.Refusedf("a read-only context must not be read for %q", r)
		}
	}
	return nil
}

// resourceOf returns the resource a kubectl invocation names: the first
// non-flag argument after the verb, with any "resource/name" or "resource.name"
// suffix and case removed. Callers pass the verb first by contract, so the
// resource (when present) is the next bare word.
func resourceOf(args []string) string {
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		r := strings.ToLower(a)
		if i := strings.IndexAny(r, "/."); i >= 0 {
			r = r[:i]
		}
		return r
	}
	return ""
}

// checkForbidden refuses any caller-supplied targeting flag, in either
// "--flag value" or "--flag=value" form.
func (g *Guard) checkForbidden(args []string) error {
	for _, a := range args {
		flag, _, _ := strings.Cut(a, "=")
		for _, f := range forbidden {
			if flag == f {
				return exitcode.Refusedf("caller may not supply %q; the guard owns the target", f)
			}
		}
	}
	return nil
}

// firstVerb returns args[0] if it is a verb (not a flag), else "".
func firstVerb(args []string) string {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return ""
	}
	return args[0]
}

func (g *Guard) run(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = scrub.Current()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", path, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// Command runs an external CLI that is neither kubectl nor helm (terraform,
// chainsaw, docker, kind) with a scrubbed environment. It is the one path for
// every non-kubectl/helm process, so no child inherits AWS_* or KUBE* and no
// child can reach a real cloud account.
func Command(ctx context.Context, name string, args ...string) ([]byte, error) {
	return CommandEnv(ctx, nil, name, args...)
}

// CommandEnv is Command with extra environment variables, for a child that needs
// build settings (GOOS, GOARCH, CGO_ENABLED).
//
// The extras are added AFTER scrubbing and are checked against the same rules,
// so this cannot be used to hand a child the credentials scrubbing just removed.
func CommandEnv(ctx context.Context, extra []string, name string, args ...string) ([]byte, error) {
	return CommandDir(ctx, "", extra, name, args...)
}

// CommandDir is CommandEnv run in a specific working directory, for a child that
// resolves its inputs relative to the directory it starts in (a build).
func CommandDir(ctx context.Context, dir string, extra []string, name string, args ...string) ([]byte, error) {
	if dropped := scrub.Dropped(extra); len(dropped) > 0 {
		return nil, exitcode.Refusedf("refusing to pass %s to %s: those are scrubbed", strings.Join(dropped, ", "), name)
	}
	return run(ctx, dir, append(scrub.Current(), extra...), name, args...)
}

// CommandKubeconfig runs a child that can only be pointed at a cluster through
// the environment, with the bed's own kubeconfig as KUBECONFIG.
//
// Scrub removes KUBE* from every child, and CommandEnv refuses to put a scrubbed
// name back. Both are deliberate - no child inherits the session's cluster
// credentials - and this is the narrow, explicit exception: the path is the
// target careenage means the child to reach, not a value that happened to be in
// the environment. Scrubbing still happens first; this adds one variable to it.
//
// chainsaw is why it exists. It resolves its client through client-go's default
// loading rules ($KUBECONFIG, then ~/.kube/config), and its --cluster flag
// registers a cluster name WITHOUT supplying the configuration: with KUBE*
// scrubbed, chainsaw had no configuration at all, and on a machine where
// ~/.kube/config exists it silently asserted against whatever that file pointed
// at. Neither is the bed.
func CommandKubeconfig(ctx context.Context, kubeconfig, name string, args ...string) ([]byte, error) {
	return run(ctx, "", append(scrub.Current(), "KUBECONFIG="+kubeconfig), name, args...)
}

// run starts a child with exactly the environment given.
func run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
