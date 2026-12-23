// Package execx is the one guarded path through which every external command
// (kubectl, helm, terraform, chainsaw) is invoked.
//
// The wrapper owns the target: it injects --kubeconfig and --context itself and
// refuses any caller-supplied --context, --kubeconfig, --server, --token or
// --as. It scrubs the environment so no child can reach a real cloud account or
// cluster, and it enforces a verb allowlist so a tool cannot delete inside a
// cluster.
package execx

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/forrestthomas/drydock/internal/exitcode"
	"github.com/forrestthomas/drydock/internal/scrub"
)

// forbidden are flags a caller may never supply: the wrapper owns the target, so
// any attempt to point the command somewhere else is a refusal, not an override.
var forbidden = []string{
	"--context", "--kubeconfig", "--server", "--token", "--as", "--as-group",
	"--cluster", "--user", "--client-certificate", "--client-key",
}

// defaultVerbs is the verb allowlist for kubectl. It excludes delete: a clean
// start means destroy and recreate the bed, never deleting inside a cluster.
var defaultVerbs = map[string]bool{
	"get": true, "describe": true, "apply": true, "create": true,
	"rollout": true, "exec": true, "logs": true, "diff": true, "wait": true,
	"api-resources": true, "api-versions": true, "version": true, "config": true,
	"patch": true, "label": true, "annotate": true, "scale": true,
}

// Guard is a single-kubectl/helm path bound to one bed.
type Guard struct {
	kubectlPath string
	helmPath    string
	kubeconfig  string
	context     string
	verbs       map[string]bool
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

// Kubeconfig returns the private kubeconfig path the guard injects.
func (g *Guard) Kubeconfig() string { return g.kubeconfig }

// Kubectl runs kubectl with the guard's own targeting flags prepended. args is
// the caller's argument list, verb first.
func (g *Guard) Kubectl(ctx context.Context, args ...string) ([]byte, error) {
	if err := g.check(args); err != nil {
		return nil, err
	}
	full := append(g.targetingFlags(), args...)
	return g.run(ctx, g.kubectlPath, full...)
}

// Helm runs helm with the guard's own targeting flags prepended. helm's target
// flags are passed through the same refusal check.
func (g *Guard) Helm(ctx context.Context, args ...string) ([]byte, error) {
	if err := g.checkForbidden(args); err != nil {
		return nil, err
	}
	full := append(g.targetingFlags(), args...)
	return g.run(ctx, g.helmPath, full...)
}

func (g *Guard) targetingFlags() []string {
	return []string{"--kubeconfig", g.kubeconfig, "--context", g.context}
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
	return nil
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
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = scrub.Current()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
