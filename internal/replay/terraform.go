package replay

import (
	"context"
	"fmt"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/infra"
)

// Terraform is the Terraform replay: it applies the infra repo at each ref with
// terraform, after refusing any configuration that could reach a real cloud.
//
// The refusal runs BEFORE anything else: an unsafe ref is a refusal (exit 4), not
// a failed apply, because careenage must not be the thing that runs a real apply.
// It reads the ref's HCL with a real parser (internal/infra), never a regex.
type Terraform struct{}

// Name implements Plugin.
func (Terraform) Name() string { return "terraform" }

// Baseline implements Plugin: apply the from-ref.
func (Terraform) Baseline(ctx context.Context, env Env) error {
	return terraformApply(ctx, env, env.FromDir)
}

// Apply implements Plugin: apply the to-ref over the same state.
func (Terraform) Apply(ctx context.Context, env Env) error {
	return terraformApply(ctx, env, env.ToDir)
}

// Assertions implements Plugin: this replay has no declarative assertions of its
// own; a caller that wants them uses the helm replay's Checks.
func (Terraform) Assertions(context.Context, Env) error { return nil }

func terraformApply(ctx context.Context, env Env, dir string) error {
	inv, err := infra.ExtractDir(dir)
	if err != nil {
		return err
	}
	if err := infra.RefuseRealCloud(inv); err != nil {
		return err
	}
	env.logf("  terraform apply in %s (required_version %q)", dir, inv.RequiredVersion)
	if _, err := execx.CommandDir(ctx, dir, nil, "terraform", "init", "-input=false", "-backend=false"); err != nil {
		return fmt.Errorf("terraform init: %w", err)
	}
	if _, err := execx.CommandDir(ctx, dir, nil, "terraform", "apply", "-input=false", "-auto-approve", "-no-color"); err != nil {
		return fmt.Errorf("terraform apply: %w", err)
	}
	return nil
}
