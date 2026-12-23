package floci

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/forrestthomas/careenage/internal/emulator"
)

// TestEnsureUserAgainstLiveEmulator runs only when CAREENAGE_FLOCI_ENDPOINT is
// set (e.g. http://127.0.0.1:4599) and CAREENAGE_FLOCI_ACCOUNT is the emulator's
// account id. It proves the seam can create a scoped user and get its key.
func TestEnsureUserAgainstLiveEmulator(t *testing.T) {
	ep := os.Getenv("CAREENAGE_FLOCI_ENDPOINT")
	if ep == "" {
		t.Skip("set CAREENAGE_FLOCI_ENDPOINT and CAREENAGE_FLOCI_ACCOUNT to run")
	}
	u, err := url.Parse(ep)
	if err != nil {
		t.Fatalf("bad endpoint %q: %v", ep, err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("endpoint %q has no port", ep)
	}
	e := New("probe", port, os.Getenv("CAREENAGE_FLOCI_ACCOUNT"), "us-east-1", "")

	policy := emulator.IAMPolicy{
		Name:     "careenage-test-sqs",
		Document: `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["sqs:SendMessage"],"Resource":"*"}]}`,
	}
	creds, err := e.EnsureUser(context.Background(), emulator.IAMUser{Name: "careenage-test", PolicyName: policy.Name}, policy)
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		t.Fatalf("empty credentials: %+v", creds)
	}
	t.Logf("scoped user access key: %s", creds.AccessKeyID)

	// Idempotent: a second call must also succeed.
	if _, err := e.EnsureUser(context.Background(), emulator.IAMUser{Name: "careenage-test", PolicyName: policy.Name}, policy); err != nil {
		t.Fatalf("EnsureUser not idempotent: %v", err)
	}
}
