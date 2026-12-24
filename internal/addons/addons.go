// Package addons installs the platform add-ons a bed declares: the ACK
// controllers and kro, each pointed at the emulator.
//
// Every install goes through the guarded helm path, so an add-on cannot be
// pointed at a cluster the run does not own.
package addons

import (
	"context"
	"fmt"
	"strings"
)

// HelmRunner runs helm through the guarded path.
type HelmRunner interface {
	Helm(ctx context.Context, args ...string) ([]byte, error)
}

// Env is what an installer needs. Every value is org-neutral: the endpoint and
// region come from the bed, the secret name from the bed's IAM provisioning.
type Env struct {
	BedName string
	// Endpoint is the emulator endpoint reachable from inside the cluster.
	Endpoint string
	Region   string
	// CredentialsSecret is the Secret name, in Namespace, holding the
	// credentials the add-on runs as.
	CredentialsSecret string
	Namespace         string
	Helm              HelmRunner
}

// Installer installs one add-on.
type Installer interface {
	Name() string
	Install(ctx context.Context, env Env) error
}

// Gatekeeper is the add-on name for the main policy engine.
const Gatekeeper = "gatekeeper"

// KWOK is the add-on name for the simulated-node controller. It is not an org
// choice a bed author makes: a bed that declares simulated (kwok) nodes cannot
// come up without it, so the bed lifecycle installs it automatically rather
// than asking the author to remember a second declaration.
const KWOK = "kwok"

// KWOKChartVersion pins the controller's charts (kwok and stage-fast share a
// version). The pin is recorded in the fidelity registry: the controller decides
// what a simulated node reports, so a chart bump changes the topology a bed
// reproduces and must invalidate the calibration.
const KWOKChartVersion = "0.3.0"

// kwokRepo is where the pinned charts are published.
const kwokRepo = "https://kwok.sigs.k8s.io/charts/"

// GatekeeperChartVersion pins the policy engine's chart. The pin is recorded in
// the fidelity registry: a chart bump changes how a rule is evaluated, so it
// must invalidate the calibration rather than pass silently.
const GatekeeperChartVersion = "3.24.0"

// gatekeeperRepo is where the pinned chart is published.
const gatekeeperRepo = "https://open-policy-agent.github.io/gatekeeper/charts"

// ackServices are the ACK controllers this version supports.
var ackServices = map[string]bool{"s3": true, "iam": true, "sqs": true}

// For returns the installer for a declared add-on name, or an error for one this
// version cannot honour (so a declared add-on is never a silent no-op).
func For(name string) (Installer, error) {
	if svc, ok := strings.CutPrefix(name, "ack-"); ok {
		if !ackServices[svc] {
			return nil, fmt.Errorf("unknown ACK service %q", svc)
		}
		return ackInstaller{service: svc}, nil
	}
	if name == "kro" {
		return kroInstaller{}, nil
	}
	if name == Gatekeeper {
		return gatekeeperInstaller{}, nil
	}
	if name == KWOK {
		return kwokInstaller{}, nil
	}
	return nil, fmt.Errorf("unknown add-on %q", name)
}

// ackInstaller installs one ACK service controller, pointed at the emulator.
type ackInstaller struct{ service string }

func (a ackInstaller) Name() string { return "ack-" + a.service }

func (a ackInstaller) Install(ctx context.Context, env Env) error {
	chart := fmt.Sprintf("oci://public.ecr.aws/aws-controllers-k8s/%s-chart", a.service)
	// identity_endpoint_url is set separately: the controller's startup STS
	// GetCallerIdentity call is otherwise hijacked by the global endpoint
	// override. allow_unsafe_aws_endpoint_urls is required for an http endpoint.
	args := []string{
		"upgrade", "--install", "ack-" + a.service, chart,
		"--namespace", env.Namespace, "--create-namespace",
		"--wait", "--timeout", "5m",
		"--set", "aws.region=" + env.Region,
		"--set", "aws.endpoint_url=" + env.Endpoint,
		"--set", "aws.identity_endpoint_url=" + env.Endpoint,
		"--set", "aws.allow_unsafe_aws_endpoint_urls=true",
		"--set", "aws.endpoint_use_path_style=true",
		"--set", "aws.credentials.secretName=" + env.CredentialsSecret,
	}
	if _, err := env.Helm.Helm(ctx, args...); err != nil {
		return fmt.Errorf("install %s: %w", a.Name(), err)
	}
	return nil
}

// kroInstaller installs kro (Kube Resource Orchestrator). kro is cloud-neutral:
// it composes Kubernetes resources, including ACK CRs, so it reaches the
// emulator through the ACK controllers rather than directly.
type kroInstaller struct{}

func (k kroInstaller) Name() string { return "kro" }

func (k kroInstaller) Install(ctx context.Context, env Env) error {
	args := []string{
		"upgrade", "--install", "kro", "oci://registry.k8s.io/kro/charts/kro",
		"--namespace", env.Namespace, "--create-namespace",
		"--wait", "--timeout", "5m",
	}
	if _, err := env.Helm.Helm(ctx, args...); err != nil {
		return fmt.Errorf("install kro: %w", err)
	}
	return nil
}

// kwokInstaller installs the KWOK controller and its stage policies. Together
// they are what turns a bare Node object into a simulated node that stays Ready
// and whose assigned pods report Running.
//
// It installs TWO charts, and the second is not optional: the controller alone
// does nothing, because the "stages" are the rules that say how a simulated
// node and pod behave. Installing the controller without them would produce a
// bed whose fake nodes never became Ready - a topology that looks declared and
// is not there.
type kwokInstaller struct{}

func (k kwokInstaller) Name() string { return KWOK }

func (k kwokInstaller) Install(ctx context.Context, env Env) error {
	// hostNetwork is required in kind: the controller's webhook and the node it
	// runs on reach the API server through the host network on a kind node.
	controller := []string{
		"upgrade", "--install", "kwok", "kwok",
		"--repo", kwokRepo, "--version", KWOKChartVersion,
		"--namespace", env.Namespace, "--create-namespace",
		"--wait", "--timeout", "5m",
		"--set", "hostNetwork=true",
	}
	if _, err := env.Helm.Helm(ctx, controller...); err != nil {
		return fmt.Errorf("install kwok controller: %w", err)
	}
	stages := []string{
		"upgrade", "--install", "kwok-stage-fast", "stage-fast",
		"--repo", kwokRepo, "--version", KWOKChartVersion,
		"--namespace", env.Namespace,
		"--wait", "--timeout", "5m",
	}
	if _, err := env.Helm.Helm(ctx, stages...); err != nil {
		return fmt.Errorf("install kwok stage policies: %w", err)
	}
	return nil
}

// gatekeeperInstaller installs Gatekeeper, the main policy engine, as the bed's
// policy webhook.
//
// The failure policy is set EXPLICITLY to Ignore rather than left to the chart's
// default, even though Ignore IS the default: this webhook is the one that fails
// open, and the fail-closed backstop exists because of it. Writing the value
// down makes the bed's premise visible instead of inherited, so a chart that
// changes its default cannot quietly change what the bed is proving.
type gatekeeperInstaller struct{}

func (g gatekeeperInstaller) Name() string { return Gatekeeper }

func (g gatekeeperInstaller) Install(ctx context.Context, env Env) error {
	// The chart reference is the bare name: with --repo, helm resolves it
	// against that index, and the "repo/chart" form is not accepted there.
	args := []string{
		"upgrade", "--install", "gatekeeper", "gatekeeper",
		"--repo", gatekeeperRepo,
		"--version", GatekeeperChartVersion,
		"--namespace", env.Namespace, "--create-namespace",
		"--wait", "--timeout", "5m",
		"--set", "validatingWebhookFailurePolicy=Ignore",
		"--set", "mutatingWebhookFailurePolicy=Ignore",
		// The chart's default is three controller replicas. A bed is a local
		// replica, and three controllers per bed is the difference between one
		// bed and two on a laptop's Docker VM.
		"--set", "replicas=1",
	}
	if _, err := env.Helm.Helm(ctx, args...); err != nil {
		return fmt.Errorf("install gatekeeper: %w", err)
	}
	return nil
}
