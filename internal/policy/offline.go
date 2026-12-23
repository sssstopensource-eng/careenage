package policy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
)

// OfflineConfig names the tester binaries. They are pinned and verified by
// package tools; this package only runs them.
type OfflineConfig struct {
	GatorBin   string
	KyvernoBin string
}

// EngineResult is one engine's verdict over the value grid.
type EngineResult struct {
	// Engine is the translation under test: reference, gator or kyverno.
	Engine string
	// Cases is how many grid workloads the engine actually produced a verdict
	// for. Zero cases is never a pass.
	Cases int
	// Failures names the cases whose verdict disagreed with the grid.
	Failures []string
	// Evidence is the raw output, kept so a failure can be read rather than
	// guessed at.
	Evidence string
}

// Passed reports whether the engine agreed with the grid on every case it saw.
func (r EngineResult) Passed() bool { return len(r.Failures) == 0 && r.Cases > 0 }

// Summary renders the result for a log line.
func (r EngineResult) Summary() string {
	if r.Cases == 0 {
		return fmt.Sprintf("%s: RUN INVALID (no case produced a verdict)", r.Engine)
	}
	if len(r.Failures) > 0 {
		return fmt.Sprintf("%s: %d/%d cases failed: %s", r.Engine, len(r.Failures), r.Cases, strings.Join(r.Failures, "; "))
	}
	return fmt.Sprintf("%s: %d/%d cases agree with the grid", r.Engine, r.Cases, r.Cases)
}

// ReferenceResult runs the grid through the reference evaluator. It is the
// control for the two translations: if the reference disagreed with the grid,
// every comparison below would be against a moving target.
func ReferenceResult(rules []Rule, p Params) EngineResult {
	res := EngineResult{Engine: "reference"}
	for _, c := range Grid() {
		res.Cases++
		got := messages(Evaluate(rules, p, WorkloadFromPod(c.Pod)))
		if diff := compare(c.Want, got); diff != "" {
			res.Failures = append(res.Failures, fmt.Sprintf("%s: %s", c.Name, diff))
		}
	}
	return res
}

// RunOffline runs every offline positive/negative case: the reference
// evaluator, then the compiled rego through gator, then the compiled Kyverno
// policy through the Kyverno CLI. Each is driven through the same grid with the
// same hand-written expectations, so a translation that disagrees with the
// reference is a failure rather than a pass on a happy path.
func RunOffline(ctx context.Context, cfg OfflineConfig, rules []Rule, p Params) ([]EngineResult, error) {
	out := []EngineResult{ReferenceResult(rules, p)}

	gator, err := runGator(ctx, cfg.GatorBin, rules, p)
	if err != nil {
		return out, err
	}
	out = append(out, gator)

	kyverno, err := runKyverno(ctx, cfg.KyvernoBin, rules, p)
	if err != nil {
		return out, err
	}
	out = append(out, kyverno)
	return out, nil
}

// runGator renders the gator suite and runs it. The suite's expectations are the
// grid's, so gator is comparing the compiled rego against the hand-written
// truth, not against the Go implementation of the same rule.
func runGator(ctx context.Context, bin string, rules []Rule, p Params) (EngineResult, error) {
	res := EngineResult{Engine: "gator"}
	if bin == "" {
		return res, exitcode.Refusedf("no gator binary: run `careenage tools install`")
	}
	files, err := GatorSuite(rules, p)
	if err != nil {
		return res, err
	}
	dir, err := os.MkdirTemp("", "careenage-gator-")
	if err != nil {
		return res, fmt.Errorf("create gator workdir: %w", err)
	}
	defer os.RemoveAll(dir)
	if err := writeFiles(dir, files); err != nil {
		return res, err
	}
	// gator needs an absolute suite path but only relative paths inside it.
	// -v is required: the per-case results are the evidence that the cases ran
	// at all, and a suite that ran nothing must not be read as a pass.
	out, runErr := execx.Command(ctx, bin, "verify", "-v", filepath.Join(dir, "suite.yaml"))
	res.Evidence = string(out)
	// Count the cases gator actually ran. A suite that ran nothing must not be
	// read as a pass, so the count comes from gator's own output.
	res.Cases = strings.Count(string(out), "--- PASS:") + strings.Count(string(out), "--- FAIL:")
	for _, c := range Grid() {
		if strings.Contains(string(out), "--- FAIL: "+c.Name) {
			res.Failures = append(res.Failures, c.Name)
		}
	}
	if res.Cases == 0 {
		// Distinguish "gator could not run the suite" from "cases failed".
		if runErr != nil {
			return res, fmt.Errorf("gator verify: %w: %s", runErr, strings.TrimSpace(string(out)))
		}
		return res, fmt.Errorf("gator verify produced no case results: %s", strings.TrimSpace(string(out)))
	}
	// Every grid case must appear per rule; a suite that silently skipped cases
	// is not a pass.
	wantCases := len(Grid()) * len(RuleNames(rules, Gatekeeper))
	if res.Cases < wantCases {
		res.Failures = append(res.Failures, fmt.Sprintf(
			"gator reported %d cases, the grid has %d (%d per rule): a missing case is not a pass",
			res.Cases, wantCases, len(Grid())))
	}
	return res, nil
}

var kyvernoCounts = regexp.MustCompile(`pass:\s*(\d+),\s*fail:\s*(\d+),\s*warn:\s*(\d+),\s*error:\s*(\d+),\s*skip:\s*(\d+)`)

// runKyverno applies the rendered Kyverno policy to each grid workload with the
// Kyverno CLI and compares the CLI's verdict with the grid. Kyverno exits
// non-zero when a resource fails validation, so the verdict is read from the
// CLI's own summary line rather than from its exit status: an exit status alone
// cannot tell a policy violation from a broken policy.
func runKyverno(ctx context.Context, bin string, rules []Rule, p Params) (EngineResult, error) {
	res := EngineResult{Engine: "kyverno"}
	if bin == "" {
		return res, exitcode.Refusedf("no kyverno binary: run `careenage tools install`")
	}
	objects, err := KyvernoPolicy(rules, p)
	if err != nil {
		return res, err
	}
	dir, err := os.MkdirTemp("", "careenage-kyverno-")
	if err != nil {
		return res, fmt.Errorf("create kyverno workdir: %w", err)
	}
	defer os.RemoveAll(dir)

	files := Files{}
	var policyPaths []string
	for _, o := range objects {
		rel := "policies/" + o.Name + ".yaml"
		files[rel] = o.YAML
		policyPaths = append(policyPaths, filepath.Join(dir, rel))
	}
	resources, err := KyvernoTestCases()
	if err != nil {
		return res, err
	}
	for k, v := range resources {
		files[k] = v
	}
	if err := writeFiles(dir, files); err != nil {
		return res, err
	}

	var evidence strings.Builder
	for _, c := range Grid() {
		args := append(append([]string{}, policyPaths...), "--resource", filepath.Join(dir, "resources", c.Name+".yaml"))
		out, runErr := execx.Command(ctx, bin, append([]string{"apply"}, args...)...)
		evidence.WriteString("### " + c.Name + "\n")
		evidence.Write(out)
		if runErr != nil {
			// The CLI exits non-zero when a policy rejects a resource, which is
			// an expected outcome, so the error is recorded rather than scored.
			fmt.Fprintf(&evidence, "exit: %v\n", runErr)
		}
		evidence.WriteString("\n")

		counts := kyvernoCounts.FindStringSubmatch(string(out))
		if counts == nil {
			// No summary line means no verdict was produced: a failure, not a
			// case that quietly did not run.
			res.Failures = append(res.Failures, fmt.Sprintf("%s: kyverno produced no verdict summary", c.Name))
			continue
		}
		res.Cases++
		denied := atoi(counts[2])+atoi(counts[4]) > 0
		if denied != (len(c.Want) > 0) {
			res.Failures = append(res.Failures, fmt.Sprintf("%s: kyverno says denied=%v, the grid says denied=%v",
				c.Name, denied, len(c.Want) > 0))
		}
	}
	res.Evidence = evidence.String()
	return res, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// messages renders violations as their message strings, sorted, for comparison
// with a grid case's hand-written expectations.
func messages(vs []Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Message())
	}
	return out
}

// compare returns "" when got and want are the same set, else a description of
// the difference.
func compare(want, got []string) string {
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[w] = true
	}
	gotSet := map[string]bool{}
	for _, g := range got {
		gotSet[g] = true
	}
	var missing, extra []string
	for w := range wantSet {
		if !gotSet[w] {
			missing = append(missing, w)
		}
	}
	for g := range gotSet {
		if !wantSet[g] {
			extra = append(extra, g)
		}
	}
	if len(missing) == 0 && len(extra) == 0 {
		return ""
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "missing "+strings.Join(sorted(missing), " | "))
	}
	if len(extra) > 0 {
		parts = append(parts, "unexpected "+strings.Join(sorted(extra), " | "))
	}
	return strings.Join(parts, "; ")
}

func sorted(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

// writeFiles writes a set of relative-path files under dir, creating parents.
func writeFiles(dir string, files Files) error {
	for rel, content := range files {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	return nil
}
