package execx

import (
	"errors"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

func TestRefusesCallerSuppliedTargetingFlags(t *testing.T) {
	g := New("/tmp/kubeconfig", "kind-bed1")
	for _, arg := range []string{
		"--context", "--kubeconfig", "--server", "--token", "--as",
		"--kubeconfig=/etc/other", "--context=prod",
	} {
		err := g.check([]string{"get", "pods", arg, "x"})
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("arg %q: expected Refused, got %v", arg, err)
		}
	}
}

func TestVerbAllowlistExcludesDelete(t *testing.T) {
	g := New("/tmp/kubeconfig", "kind-bed1")
	for _, verb := range []string{"get", "apply", "rollout", "logs"} {
		if err := g.check([]string{verb, "pods"}); err != nil {
			t.Errorf("verb %q should be allowed: %v", verb, err)
		}
	}
	for _, verb := range []string{"delete", "edit", "drain", "cordon"} {
		err := g.check([]string{verb, "pod", "x"})
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("verb %q should be refused, got %v", verb, err)
		}
	}
}

func TestVerbMustBeFirst(t *testing.T) {
	if got := firstVerb([]string{"get", "--namespace", "x", "pods"}); got != "get" {
		t.Errorf("firstVerb = %q, want get", got)
	}
	if got := firstVerb([]string{"--namespace", "x", "get"}); got != "" {
		t.Errorf("firstVerb = %q, want empty when verb is not first", got)
	}
}

func TestNoVerbRefused(t *testing.T) {
	g := New("/tmp/kubeconfig", "ctx")
	err := g.check([]string{"--namespace", "x"})
	var ec *exitcode.Error
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Fatalf("expected Refused for no verb, got %v", err)
	}
}
