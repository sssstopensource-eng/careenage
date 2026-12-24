package policy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
)

// VerifyConfig describes a verification run against a live bed.
type VerifyConfig struct {
	// Guard is the one guarded kubectl path. Every write in this file goes
	// through it, so the ownership and verb rules apply to verification too.
	Guard *execx.Guard
	// Namespace is the run-owned namespace the grid's workloads are applied to.
	Namespace string
	// ChainsawBin is the pinned assertion runner.
	ChainsawBin string
	// Kubeconfig is the bed's private kubeconfig. It is never a shared one.
	Kubeconfig string
	// Context is the bed's cluster context.
	Context string
	// TestDir is the directory holding the Chainsaw suites.
	TestDir string
}

// GridResult is one grid case's verdict from the live API server.
type GridResult struct {
	Case CaseVerdict
	// Admitted is what the API server did.
	Admitted bool
	// Engine is the enforcement point the denial came from, empty when admitted
	// or when the message named none this version ships.
	Engine string
	// Rule is the rule the denial is credited to, empty when admitted.
	Rule string
	// Message is the API server's own account of the verdict.
	Message string
}

// VerifyInCluster verifies the policy layer against a live bed in two parts:
// the value grid driven through the API server, then the declarative Chainsaw
// suites.
//
// The grid is the same one the offline testers run, and the verdicts are
// compared against its hand-written expectations. A denial is credited to a rule
// only when the API server's own message names that rule, so a refusal for some
// other reason (a typo, a missing namespace) fails instead of scoring.
func VerifyInCluster(ctx context.Context, cfg VerifyConfig) error {
	if cfg.Guard == nil {
		return exitcode.Refusedf("no guarded kubectl path")
	}
	results, err := verifyGrid(ctx, cfg)
	if err != nil {
		return err
	}
	if len(results) == 0 {
		return exitcode.Invalidf("the grid produced no case")
	}
	mismatches := 0
	admitted, denied := 0, 0
	for _, r := range results {
		switch {
		case r.Admitted != r.Case.Admitted:
			mismatches++
			fmt.Printf("  %-28s MISMATCH: the API server %s, the grid says %s\n",
				r.Case.Name, verdictWord(r.Admitted), verdictWord(r.Case.Admitted))
		case r.Admitted:
			admitted++
		default:
			denied++
			if r.Rule == "" {
				mismatches++
				fmt.Printf("  %-28s MISMATCH: denied, but the message names no rule this version ships: %s\n",
					r.Case.Name, oneLine(r.Message))
			} else if !containsString(r.Case.Rules, r.Rule) {
				mismatches++
				fmt.Printf("  %-28s MISMATCH: denied for %s, the grid credits %s\n",
					r.Case.Name, r.Rule, strings.Join(r.Case.Rules, ", "))
			} else {
				fmt.Printf("  %-28s denied by %-10s for %s\n", r.Case.Name, r.Engine, r.Rule)
			}
		}
	}
	fmt.Printf("grid: %d/%d cases match (%d admitted, %d denied)\n", len(results)-mismatches, len(results), admitted, denied)

	chainsawErr := verifyChainsaw(ctx, cfg)
	if mismatches > 0 {
		return fmt.Errorf("policy verify: %d of %d grid cases disagreed with the reference", mismatches, len(results))
	}
	return chainsawErr
}

// verifyGrid drives the value grid through the API server with a server-side
// dry-run, which runs the whole admission chain without persisting anything.
func verifyGrid(ctx context.Context, cfg VerifyConfig) ([]GridResult, error) {
	dir, err := os.MkdirTemp("", "careenage-grid-")
	if err != nil {
		return nil, fmt.Errorf("create grid dir: %w", err)
	}
	defer os.RemoveAll(dir)
	cases, err := WriteGrid(dir)
	if err != nil {
		return nil, err
	}
	var out []GridResult
	for _, c := range cases {
		_, err := cfg.Guard.Kubectl(ctx, "apply", "--dry-run=server",
			"-n", cfg.Namespace, "-f", filepath.Join(dir, c.File))
		message := ""
		if err != nil {
			message = err.Error()
		}
		out = append(out, GridResult{
			Case:     c,
			Admitted: err == nil,
			Engine:   engineOf(message),
			Rule:     RuleFor(message),
			Message:  message,
		})
	}
	return out, nil
}

// engineOf names the enforcement point a denial came from.
//
// The attribution comes from the API server's own message, not from what we
// expected to fire: the API server names the webhook or the policy that refused
// the request, so this reads the system under test.
func engineOf(message string) string {
	switch {
	case strings.Contains(message, `webhook "`+BackstopWebhookPrefix):
		return string(Backstop)
	case strings.Contains(message, `webhook "validation.gatekeeper.sh"`):
		return string(Gatekeeper)
	case strings.Contains(message, "ValidatingAdmissionPolicy"):
		return string(VAP)
	}
	return ""
}

// verifyChainsaw runs the declarative assertion suites.
//
// Chainsaw is a CLI, so it is reached the same way every other external command
// is: through the one guarded exec path, with a scrubbed environment and the
// bed's own kubeconfig passed as an argument rather than inherited from the
// environment. That is why the cluster is named with --cluster: KUBECONFIG is
// scrubbed from every child, so a runner that only reads the environment could
// not be pointed at a bed at all.
func verifyChainsaw(ctx context.Context, cfg VerifyConfig) error {
	if cfg.TestDir == "" {
		return exitcode.Refusedf("no test directory given")
	}
	// The suites are held to the guard's own standard before anything runs: a
	// step that would delete, exec, or run an arbitrary command escapes the
	// guarded path, so it is refused rather than allowed to make the registry's
	// guard-refuses-delete claim quietly false.
	findings, err := CheckChainsawSuites(cfg.TestDir)
	if err != nil {
		return fmt.Errorf("chainsaw suites: %w", err)
	}
	if len(findings) > 0 {
		for _, f := range findings {
			fmt.Fprintf(os.Stderr, "  %s\n", f.String())
		}
		return exitcode.Refusedf("%d chainsaw step(s) run outside the guarded path in %s", len(findings), cfg.TestDir)
	}
	if cfg.ChainsawBin == "" {
		return exitcode.Refusedf("no chainsaw binary: run `careenage tools install`")
	}
	if cfg.Kubeconfig == "" {
		return exitcode.Refusedf("no kubeconfig for the bed")
	}
	// chainsaw is handed a PATH and loads the file itself, so a kubeconfig that
	// cannot be read becomes chainsaw's error - "invalid configuration: no
	// configuration has been provided" - which names neither the file nor the
	// cause and reads as a chainsaw problem. Assert it here, where the message can
	// say which file was unusable.
	if err := checkKubeconfig(cfg.Kubeconfig); err != nil {
		return err
	}
	// chainsaw resolves its client through client-go's default loading rules,
	// NOT through --cluster (which registers a name without supplying the
	// config). So the kubeconfig travels in the environment, and the two flags
	// only name the target. Without the environment half this step failed on a
	// runner with no ambient kubeconfig and, on a machine that has one, silently
	// asserted against whatever cluster that file named.
	out, runErr := execx.CommandKubeconfig(ctx, cfg.Kubeconfig, cfg.ChainsawBin,
		chainsawArgs(cfg.Kubeconfig, cfg.Context, cfg.TestDir)...)
	summary := string(out)

	tests, failed := chainsawCounts(summary)
	if tests == 0 {
		// Nothing ran, so nothing was asserted. That is never a pass - but WHY
		// nothing ran matters, and the exit error is the only evidence when the
		// runner DIED (killed, out of memory, unable to reach the cluster) as
		// opposed to exiting cleanly on a bad --test-dir. Leaving it out is how a
		// silently killed process reads as a mystery: the verdict says "ran no
		// test" and the reason is nowhere in the output.
		return exitcode.Invalidf("chainsaw ran no test in %s (%s):\n%s",
			cfg.TestDir, chainsawWhy(runErr), tail(summary, 2000))
	}
	if failed > 0 || runErr != nil {
		return fmt.Errorf("policy verify: %d of %d chainsaw tests failed (%s):\n%s",
			failed, tests, chainsawWhy(runErr), tail(summary, 4000))
	}
	fmt.Printf("chainsaw: %d/%d tests passed in %s\n", tests-failed, tests, cfg.TestDir)
	return nil
}

// chainsawWhy says why the runner stopped, for a message that would otherwise
// blame the tests: a non-nil error means chainsaw failed (or was killed), and nil
// means it exited on its own.
func chainsawWhy(runErr error) string {
	if runErr == nil {
		return "chainsaw exited on its own"
	}
	return fmt.Sprintf("chainsaw failed: %v", runErr)
}

// chainsawArgs is the argument list for the assertion runner.
//
// --cluster registers the cluster name the suite resolves against, and
// --kube-context names the context explicitly instead of leaving it to the
// kubeconfig's current-context. Neither one supplies the configuration: that
// arrives as KUBECONFIG (see execx.CommandKubeconfig), which is the half that was
// missing. Kept as a function so the target the runner is given can be asserted
// on directly, rather than only observed after a cluster is up.
func chainsawArgs(kubeconfig, context, testDir string) []string {
	return []string{
		"test",
		"--cluster", fmt.Sprintf("careenage=%s:%s", kubeconfig, context),
		"--kube-context", context,
		"--test-dir", testDir,
		"--no-color",
	}
}

// checkKubeconfig reports why the kubeconfig handed to chainsaw cannot be used,
// or nil when it can.
//
// chainsaw receives a path and loads the file itself, with no environment to fall
// back on (careenage scrubs KUBE* from every child), so a file that is missing or
// empty produces chainsaw's own "no configuration has been provided" - a message
// that names neither the file nor careenage, and sends a reader looking for a
// chainsaw bug. Checking it first is what makes the difference legible.
func checkKubeconfig(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return exitcode.Refusedf("chainsaw needs the bed's kubeconfig, and %s cannot be read: %v", path, err)
	}
	if info.Size() == 0 {
		return exitcode.Refusedf("chainsaw needs the bed's kubeconfig, and %s is empty", path)
	}
	return nil
}

var (
	chainsawTests  = regexp.MustCompile(`(?m)^- (?:Passed|Failed|Skipped)\s+tests\s+(\d+)`)
	chainsawFailed = regexp.MustCompile(`(?m)^- Failed\s+tests\s+(\d+)`)
)

// chainsawCounts reads the runner's own summary. The counts come from the tool
// that ran the assertions, not from how many suites the caller expected.
func chainsawCounts(out string) (tests, failed int) {
	for _, m := range chainsawTests.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[1])
		tests += n
	}
	if m := chainsawFailed.FindStringSubmatch(out); m != nil {
		failed, _ = strconv.Atoi(m[1])
	}
	return tests, failed
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func verdictWord(admitted bool) string {
	if admitted {
		return "admitted"
	}
	return "denied"
}

// oneLine collapses a message for a log line.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// tail keeps the end of a long output, which is where a runner puts its verdict.
func tail(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
