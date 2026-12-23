package execx

import (
	"context"
	"errors"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

type fakeOwnership struct {
	owned map[string]bool
	err   error
}

func (f fakeOwnership) Owns(_ context.Context, ns string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.owned[ns], nil
}

func refused(t *testing.T, err error) {
	t.Helper()
	var ec *exitcode.Error
	if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
		t.Fatalf("expected Refused, got %v", err)
	}
}

func TestWriteWithoutNamespaceRefused(t *testing.T) {
	g := New("/kc", "ctx").WithOwnership(fakeOwnership{owned: map[string]bool{"app": true}})
	refused(t, g.checkOwnership(context.Background(), []string{"apply", "-f", "x.yaml"}))
}

func TestWriteWithoutCheckerRefused(t *testing.T) {
	g := New("/kc", "ctx") // no ownership checker
	refused(t, g.checkOwnership(context.Background(), []string{"apply", "-n", "app", "-f", "x.yaml"}))
}

func TestWriteToForeignNamespaceRefused(t *testing.T) {
	g := New("/kc", "ctx").WithOwnership(fakeOwnership{owned: map[string]bool{"app": true}})
	refused(t, g.checkOwnership(context.Background(), []string{"apply", "-n", "kube-system", "-f", "x.yaml"}))
}

func TestWriteToOwnedNamespaceAllowed(t *testing.T) {
	g := New("/kc", "ctx").WithOwnership(fakeOwnership{owned: map[string]bool{"app": true}})
	for _, args := range [][]string{
		{"apply", "-n", "app", "-f", "x.yaml"},
		{"apply", "--namespace=app", "-f", "x.yaml"},
		{"patch", "--namespace", "app", "deploy", "x"},
	} {
		if err := g.checkOwnership(context.Background(), args); err != nil {
			t.Errorf("%v: expected allow, got %v", args, err)
		}
	}
}

func TestReadNeverNeedsOwnership(t *testing.T) {
	g := New("/kc", "ctx") // no checker
	for _, args := range [][]string{
		{"get", "pods"},
		{"logs", "pod"},
		{"rollout", "status", "deploy"},
		{"describe", "node", "x"},
	} {
		if err := g.checkOwnership(context.Background(), args); err != nil {
			t.Errorf("%v: read should not need ownership, got %v", args, err)
		}
	}
}

func TestRolloutRestartIsAWrite(t *testing.T) {
	if !isWrite([]string{"rollout", "restart", "deploy"}) {
		t.Error("rollout restart must be treated as a write")
	}
	if isWrite([]string{"rollout", "status", "deploy"}) {
		t.Error("rollout status must not be treated as a write")
	}
}
