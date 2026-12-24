package execx

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

// The refusal to re-add a scrubbed name is what keeps a caller from handing a
// child the ambient cluster credentials, so it must stay in force on the generic
// path even though one deliberate exception now exists.
func TestCommandEnvStillRefusesAScrubbedName(t *testing.T) {
	for _, kv := range []string{"KUBECONFIG=/tmp/other", "AWS_PROFILE=prod", "HELM_KUBECONTEXT=x", "TF_VAR_token=x"} {
		_, err := CommandEnv(context.Background(), []string{kv}, "true")
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("%s: expected Refused, got %v", kv, err)
		}
	}
}

// ...and the exception really does reach the child, since that is the only way
// chainsaw can be pointed at the bed at all.
func TestCommandKubeconfigDeliversTheTarget(t *testing.T) {
	out, err := CommandKubeconfig(context.Background(), "/bed/kubeconfig", "sh", "-c", `printf %s "$KUBECONFIG"`)
	if err != nil {
		t.Fatalf("CommandKubeconfig: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "/bed/kubeconfig" {
		t.Errorf("child saw KUBECONFIG=%q, want /bed/kubeconfig", got)
	}
}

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

// The guard owns the TLS policy too: a caller may not disable verification,
// retarget the trust anchor or route the connection through its own proxy.
func TestRefusesFlagsThatWeakenTLS(t *testing.T) {
	g := New("/tmp/kubeconfig", "kind-bed1")
	for _, arg := range []string{
		"--insecure-skip-tls-verify", "--insecure-skip-tls-verify=true",
		"--tls-server-name", "--tls-server-name=evil.example",
		"--certificate-authority=/etc/ca.crt",
		"--kube-insecure-skip-tls-verify", "--kube-tls-server-name=evil.example",
		"--kube-ca-file", "--kube-ca-file=/etc/ca.crt",
		"--proxy-url=http://proxy.example:8080",
	} {
		err := g.checkForbidden([]string{"get", "pods", arg})
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("flag %q: expected Refused, got %v", arg, err)
		}
	}

	// The same check is what the helm path runs, so a helm caller cannot
	// disable verification either.
	err := g.checkForbidden([]string{"install", "x", "./chart", "--kube-insecure-skip-tls-verify"})
	var ec *exitcode.Error
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Errorf("helm flag: expected Refused, got %v", err)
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

// A read-only guard (a real context) admits reads, refuses writes, and refuses
// the sensitive resources the snapshot must never touch.
func TestReadOnlyGuard(t *testing.T) {
	g := New("/tmp/real-kubeconfig", "prod-admin").ReadOnly()

	for _, args := range [][]string{
		{"get", "crds", "-o", "json"},
		{"get", "nodes", "-o", "json"},
		{"get", "validatingadmissionpolicies", "-o", "json"},
		{"version", "-o", "json"},
	} {
		if err := g.check(args); err != nil {
			t.Errorf("read-only guard should allow %v: %v", args, err)
		}
	}

	// Writes are refused even though the default guard allows them.
	for _, args := range [][]string{
		{"apply", "-f", "x.yaml"},
		{"create", "configmap", "x"},
		{"patch", "deployment", "x"},
		{"exec", "pod/x", "--", "sh"},
		{"logs", "pod/x"},
		{"delete", "pod", "x"},
	} {
		err := g.check(args)
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("read-only guard should refuse %v, got %v", args, err)
		}
	}

	// Sensitive resources are refused even for a read.
	for _, args := range [][]string{
		{"get", "secrets", "-A"},
		{"get", "secret", "db-password"},
		{"get", "pods", "-A"},
		{"get", "pods/x", "-o", "json"},
		{"describe", "secret", "tls"},
	} {
		err := g.check(args)
		var ec *exitcode.Error
		if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
			t.Errorf("read-only guard should refuse reading %v, got %v", args, err)
		}
	}
}
