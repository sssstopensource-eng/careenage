package bed

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/forrestthomas/careenage/internal/addons"
	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/policy"
)

// Policy is the admission-policy layer a bed installs: rules selected from the
// core, and the engines that carry them.
//
// Beds are data: a bed says WHICH rules and engines, never what a rule says.
type Policy struct {
	// Rules are the rules to install, resolved from the core rule set.
	Rules []policy.Rule
	// Engines are the enforcement points to install.
	Engines []policy.Engine
	// Params are the org values the rules need.
	Params policy.Params
}

// has reports whether the bed installs an engine.
func (p *Policy) has(e policy.Engine) bool {
	for _, got := range p.Engines {
		if got == e {
			return true
		}
	}
	return false
}

// BackstopImageID is the digest of the fail-closed webhook's image once it has
// been built for this bed. It is empty when the bed installs no backstop.
func (b *Bed) BackstopImageID() string { return b.backstopImageID }

// installPolicy installs the bed's policy layer and proves the objects it
// created are the ones it intended: every object is applied through the guarded
// kubectl path, into a namespace the run owns.
//
// Order matters twice. Gatekeeper goes first because its chart owns the
// constraint CRDs the constraints instantiate. The backstop's rollout is waited
// for last, because a webhook registered with failurePolicy: Fail whose backend
// is not serving refuses every write that matches it - including the writes a
// later step would need.
func installPolicy(ctx context.Context, cfg Config, b *Bed) error {
	p := cfg.Policy
	if p == nil {
		return nil
	}
	if len(p.Rules) == 0 {
		return fmt.Errorf("policy layer installs no rules; a bed that installs no rules is not a policy bed")
	}

	if p.has(policy.Gatekeeper) {
		inst, err := addons.For(addons.Gatekeeper)
		if err != nil {
			return err
		}
		if err := inst.Install(ctx, addons.Env{
			BedName:   cfg.Name,
			Namespace: SystemNamespace,
			Helm:      b.Guard,
		}); err != nil {
			return err
		}
	}

	var objects []policy.Object
	if p.has(policy.Gatekeeper) {
		objs, err := policy.GatekeeperObjects(p.Rules, p.Params)
		if err != nil {
			return err
		}
		objects = append(objects, objs...)
	}
	if p.has(policy.VAP) {
		objs, err := policy.VAPObjects(p.Rules, p.Params)
		if err != nil {
			return err
		}
		objects = append(objects, objs...)
	}
	if p.has(policy.Backstop) {
		objs, err := backstopObjects(ctx, cfg, b)
		if err != nil {
			return err
		}
		objects = append(objects, objs...)
	}

	// The objects that serve a webhook go first, the objects that register it
	// last: a registered fail-closed webhook whose backend is not answering
	// refuses every write that matches it, so registering before the backend is
	// ready would take the bed's own writes down.
	serve, register := splitRegistration(objects)
	for _, o := range serve {
		if err := applyObject(ctx, cfg.StateDir, cfg.Name, b.Guard, o); err != nil {
			return fmt.Errorf("apply %s %s: %w", o.Kind, o.Name, err)
		}
	}
	if p.has(policy.Backstop) {
		if _, err := b.Guard.Kubectl(ctx, "rollout", "status",
			"deployment/"+policy.BackstopName, "-n", SystemNamespace, "--timeout=180s"); err != nil {
			// A rollout timeout on its own says nothing: the reason is in the
			// cluster's own account of it, so that is what the failure reports.
			return fmt.Errorf("wait for the backstop: %w\n%s", err, diagnose(ctx, b, SystemNamespace))
		}
	}
	for _, o := range register {
		if err := applyObject(ctx, cfg.StateDir, cfg.Name, b.Guard, o); err != nil {
			return fmt.Errorf("apply %s %s: %w", o.Kind, o.Name, err)
		}
	}
	return nil
}

// diagnose gathers what the cluster says about a namespace, so a failed install
// reports a reason rather than a timeout.
func diagnose(ctx context.Context, b *Bed, namespace string) string {
	var out strings.Builder
	for _, args := range [][]string{
		{"get", "deploy,rs,pods", "-n", namespace, "-o", "wide"},
		{"get", "events", "-n", namespace, "--sort-by=.lastTimestamp"},
	} {
		out.WriteString("$ kubectl " + strings.Join(args, " ") + "\n")
		raw, err := b.Guard.Kubectl(ctx, args...)
		out.Write(raw)
		if err != nil {
			out.WriteString("(" + err.Error() + ")\n")
		}
		out.WriteString("\n")
	}
	s := out.String()
	if len(s) > 4000 {
		s = "..." + s[len(s)-4000:]
	}
	return s
}

// splitRegistration separates the objects that serve a webhook from the objects
// that register it with the API server.
func splitRegistration(objects []policy.Object) (serve, register []policy.Object) {
	for _, o := range objects {
		if o.Kind == "ValidatingWebhookConfiguration" {
			register = append(register, o)
			continue
		}
		serve = append(serve, o)
	}
	return serve, register
}

// backstopObjects builds the fail-closed webhook's image from careenage's own
// source, loads it into the bed's nodes, and renders its objects.
func backstopObjects(ctx context.Context, cfg Config, b *Bed) ([]policy.Object, error) {
	if cfg.SourceDir == "" {
		return nil, fmt.Errorf("the policy layer includes the backstop engine, which is built from careenage's own source: pass --source-dir")
	}
	image := policy.BackstopImageTag(cfg.Name)
	id, err := policy.BuildBackstopImage(ctx, cfg.SourceDir, image)
	if err != nil {
		return nil, err
	}
	if err := b.substrate.LoadImage(ctx, cfg.Name, image); err != nil {
		return nil, err
	}
	b.backstopImageID = id

	cert, key, ca, err := policy.ServingCert(
		policy.ServiceDNSNames(policy.BackstopName, SystemNamespace), nil, 24*time.Hour)
	if err != nil {
		return nil, err
	}
	return policy.BackstopObjects(policy.BackstopConfig{
		BedName:     cfg.Name,
		Namespace:   SystemNamespace,
		LabelDomain: cfg.LabelDomain,
		Image:       image,
		Rules:       cfg.Policy.Rules,
		Params:      cfg.Policy.Params,
		CertPEM:     cert,
		KeyPEM:      key,
		CAPEM:       ca,
	})
}

// applyObject writes a rendered object under the bed's state directory and
// applies it through the guarded kubectl path.
//
// The file is kept rather than piped: it is the evidence of what the bed
// installed, and reading it back from disk is how a later run can tell what it
// asked for. The directory is 0700 and outside any git repo, because one of
// these objects is a TLS key.
func applyObject(ctx context.Context, stateDir, bedName string, guard *execx.Guard, o policy.Object) error {
	dir := filepath.Join(stateDir, "beds", bedName, "objects")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create objects dir: %w", err)
	}
	path := filepath.Join(dir, o.Kind+"-"+o.Name+".yaml")
	if err := os.WriteFile(path, o.YAML, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// The namespace is the run-owned system namespace for every object, including
	// the cluster-scoped ones: the guard refuses a write that names no owned
	// namespace, and the run owns this cluster outright.
	if _, err := guard.Kubectl(ctx, "apply", "-n", SystemNamespace, "-f", path); err != nil {
		return err
	}
	return nil
}
