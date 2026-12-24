package policy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestChainsawWhyNamesTheExitError pins the diagnostic that was missing when the
// CI matrix found chainsaw dying silently on a runner: the verdict said "ran no
// test", the output stopped mid-run, and the reason was nowhere - because the
// exec error was dropped on the floor.
//
// The distinction it has to preserve: a runner that DIED (killed, out of memory,
// unable to reach the cluster) is not the same as one that exited cleanly having
// found nothing to run, and only the exit error tells them apart.
func TestChainsawWhyNamesTheExitError(t *testing.T) {
	killed := errors.New("signal: killed")
	got := chainsawWhy(killed)
	if !strings.Contains(got, "signal: killed") {
		t.Errorf("the exit error must be reported, got %q", got)
	}
	if !strings.Contains(got, "failed") {
		t.Errorf("a non-nil error means the runner failed, got %q", got)
	}

	clean := chainsawWhy(nil)
	if !strings.Contains(clean, "exited on its own") {
		t.Errorf("a clean exit must say so, got %q", clean)
	}
	if strings.Contains(clean, "failed") {
		t.Errorf("a clean exit must not be reported as a failure, got %q", clean)
	}
}

// TestCheckKubeconfigNamesTheFile pins the gate that turns chainsaw's opaque
// "no configuration has been provided" into a statement about careenage's own
// input: which file, and what is wrong with it.
func TestCheckKubeconfigNamesTheFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.kubeconfig")
	if err := checkKubeconfig(missing); err == nil {
		t.Error("a missing kubeconfig must be reported")
	} else if !strings.Contains(err.Error(), missing) {
		t.Errorf("the message must name the file, got %v", err)
	}

	empty := filepath.Join(dir, "empty.kubeconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkKubeconfig(empty); err == nil {
		t.Error("an empty kubeconfig must be reported")
	} else if !strings.Contains(err.Error(), "is empty") {
		t.Errorf("the message must say it is empty, got %v", err)
	}

	good := filepath.Join(dir, "good.kubeconfig")
	if err := os.WriteFile(good, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkKubeconfig(good); err != nil {
		t.Errorf("a readable kubeconfig must pass, got %v", err)
	}
}

// TestChainsawArgsNameTheTarget pins the flags the runner is given. They are the
// visible half of the target: the configuration itself travels in the child's
// environment, because chainsaw builds its client from client-go's default
// loading rules and ignores the path in --cluster for that purpose.
func TestChainsawArgsNameTheTarget(t *testing.T) {
	got := strings.Join(chainsawArgs("/bed/kubeconfig", "kind-bed3", "test/chainsaw/policy"), " ")
	for _, want := range []string{
		"test",
		"--cluster careenage=/bed/kubeconfig:kind-bed3",
		"--kube-context kind-bed3",
		"--test-dir test/chainsaw/policy",
		"--no-color",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("chainsaw args %q are missing %q", got, want)
		}
	}
}
