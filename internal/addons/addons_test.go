package addons

import (
	"context"
	"strings"
	"testing"
)

type fakeHelm struct{ calls [][]string }

func (f *fakeHelm) Helm(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	return nil, nil
}

func TestForRejectsUnknown(t *testing.T) {
	for _, bad := range []string{"ack-ec2", "istio", "", "kro-extra"} {
		if _, err := For(bad); err == nil {
			t.Errorf("For(%q) should error", bad)
		}
	}
	for _, ok := range []string{"ack-s3", "ack-iam", "ack-sqs", "kro"} {
		if _, err := For(ok); err != nil {
			t.Errorf("For(%q) should be supported: %v", ok, err)
		}
	}
}

func TestACKInstallPointsAtEmulator(t *testing.T) {
	inst, _ := For("ack-sqs")
	h := &fakeHelm{}
	err := inst.Install(context.Background(), Env{
		Endpoint: "http://bed1-floci:4566", Region: "us-east-1",
		CredentialsSecret: "careenage-iam-sqs-controller", Namespace: "careenage-system",
		Helm: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(h.calls[0], " ")
	for _, want := range []string{
		"aws.endpoint_url=http://bed1-floci:4566",
		"aws.identity_endpoint_url=http://bed1-floci:4566",
		"aws.allow_unsafe_aws_endpoint_urls=true",
		"aws.credentials.secretName=careenage-iam-sqs-controller",
		"sqs-chart",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("install args missing %q:\n%s", want, joined)
		}
	}
}
