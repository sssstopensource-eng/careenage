package scrub

import (
	"strings"
	"testing"
)

func TestEnvDropsDangerousAndForcesFiles(t *testing.T) {
	in := []string{
		"AWS_ACCESS_KEY_ID=AKIAREAL",
		"AWS_SECRET_ACCESS_KEY=secret",
		"AWS_PROFILE=prod",
		"KUBECONFIG=/home/u/.kube/config",
		"KUBE_EDITOR=vim",
		"HELM_KUBECONTEXT=prod",
		"TF_VAR_aws_key=xyz",
		"GOOGLE_APPLICATION_CREDENTIALS=/home/u/gcp.json",
		"AZURE_CLIENT_SECRET=azsecret",
		"ARM_CLIENT_SECRET=armsecret",
		"VAULT_TOKEN=hvs.realtoken",
		"DOCKER_CONTEXT=remote-prod",
		"PATH=/usr/bin",
		"HOME=/home/u",
	}
	got := Env(in)
	joined := strings.Join(got, "\n")

	for _, banned := range []string{
		"AKIAREAL", "KUBECONFIG=", "HELM_KUBECONTEXT", "TF_VAR_", "AWS_PROFILE",
		"GOOGLE_APPLICATION_CREDENTIALS", "AZURE_CLIENT_SECRET", "ARM_CLIENT_SECRET",
		"VAULT_TOKEN", "DOCKER_CONTEXT=",
	} {
		if strings.Contains(joined, banned) {
			t.Errorf("scrubbed env still contains %q:\n%s", banned, joined)
		}
	}
	for _, keep := range []string{"PATH=/usr/bin", "HOME=/home/u"} {
		if !strings.Contains(joined, keep) {
			t.Errorf("scrubbed env dropped harmless %q", keep)
		}
	}
	for _, forced := range []string{
		"AWS_CONFIG_FILE=/dev/null",
		"AWS_SHARED_CREDENTIALS_FILE=/dev/null",
		"AWS_EC2_METADATA_DISABLED=true",
	} {
		if !strings.Contains(joined, forced) {
			t.Errorf("scrubbed env missing forced %q", forced)
		}
	}
}

func TestDroppedListsKeys(t *testing.T) {
	in := []string{"AWS_A=1", "PATH=/x", "KUBECONFIG=/y", "TF_VAR_b=2"}
	got := Dropped(in)
	want := []string{"AWS_A", "KUBECONFIG", "TF_VAR_b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Dropped = %v, want %v", got, want)
	}
}
