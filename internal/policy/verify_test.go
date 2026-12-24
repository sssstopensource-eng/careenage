package policy

import (
	"errors"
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
