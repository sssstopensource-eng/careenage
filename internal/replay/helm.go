package replay

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/tools"
)

// Helm is the reference replay: it manages one Helm release from a chart whose
// source, version and values come from the infra repo at each ref. The baseline
// installs the from-ref release; the apply upgrades it to the to-ref release over
// the same state.
//
// The chart may be a local path inside the infra repo (a vendored chart) or an
// upstream repo + chart + version. cert-manager, Gatekeeper and any other chart
// are the same code path; only the config differs.
type Helm struct{}

// Name implements Plugin.
func (Helm) Name() string { return "helm" }

// helmConfig is the replay's declaration, read from the infra repo at each ref.
type helmConfig struct {
	// Release is the Helm release name.
	Release string `yaml:"release"`
	// Chart is where the chart comes from.
	Chart helmChart `yaml:"chart"`
	// Values are values files, relative to the infra repo root at the ref.
	Values []string `yaml:"values"`
	// Checks is a Chainsaw test directory, relative to the infra repo root at
	// the ref, run as the replay's state assertions. Optional.
	Checks string `yaml:"checks"`
}

type helmChart struct {
	// Path is a chart directory inside the infra repo at the ref.
	Path string `yaml:"path"`
	// Repo, Name and Version describe an upstream chart.
	Repo    string `yaml:"repo"`
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

// ConfigPath is where a ref declares its Helm replay. It is read from each ref's
// materialised tree.
const ConfigPath = "replay/helm.yaml"

// Baseline implements Plugin: install the from-ref release.
func (Helm) Baseline(ctx context.Context, env Env) error {
	cfg, err := loadHelmConfig(env.FromDir)
	if err != nil {
		return fmt.Errorf("baseline config: %w", err)
	}
	return helmUpgrade(ctx, env, env.FromDir, cfg)
}

// Apply implements Plugin: upgrade to the to-ref release over the same state.
func (Helm) Apply(ctx context.Context, env Env) error {
	cfg, err := loadHelmConfig(env.ToDir)
	if err != nil {
		return fmt.Errorf("apply config: %w", err)
	}
	return helmUpgrade(ctx, env, env.ToDir, cfg)
}

// Assertions implements Plugin: run the ref's Chainsaw suite if it declares one.
func (Helm) Assertions(ctx context.Context, env Env) error {
	cfg, err := loadHelmConfig(env.ToDir)
	if err != nil {
		return err
	}
	if cfg.Checks == "" {
		return nil
	}
	dir := filepath.Join(env.ToDir, cfg.Checks)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("checks directory %s: %w", dir, err)
	}
	bin, err := tools.Ensure(ctx, "chainsaw")
	if err != nil {
		return err
	}
	if env.Guard == nil {
		return fmt.Errorf("no guarded path for chainsaw")
	}
	if _, err := execx.Command(ctx, bin, "test", dir,
		"--kubeconfig", env.Guard.Kubeconfig(), "--context", env.Context); err != nil {
		return fmt.Errorf("chainsaw %s: %w", dir, err)
	}
	return nil
}

func helmUpgrade(ctx context.Context, env Env, refDir string, cfg helmConfig) error {
	if env.Guard == nil {
		return fmt.Errorf("no guarded helm path")
	}
	if cfg.Release == "" {
		return exitcode.Refusedf("helm replay config has no release name")
	}
	chart, err := chartArg(refDir, cfg.Chart)
	if err != nil {
		return err
	}
	args := []string{"upgrade", "--install", cfg.Release, chart,
		"--namespace", env.Namespace, "--create-namespace",
		// --wait makes the apply fail if the release does not become ready, so a
		// broken upgrade is a failure rather than a silent pass.
		"--wait", "--timeout", "4m"}
	if cfg.Chart.Repo != "" && cfg.Chart.Path == "" {
		args = append(args, "--repo", cfg.Chart.Repo)
		if cfg.Chart.Version != "" {
			args = append(args, "--version", cfg.Chart.Version)
		}
	}
	for _, v := range cfg.Values {
		args = append(args, "-f", filepath.Join(refDir, v))
	}
	env.logf("  helm %s", cfg.Release)
	if _, err := env.Guard.Helm(ctx, args...); err != nil {
		return err
	}
	return nil
}

// chartArg turns the config's chart reference into helm's chart argument.
func chartArg(refDir string, c helmChart) (string, error) {
	if c.Path != "" {
		p := filepath.Join(refDir, c.Path)
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("chart path %s: %w", p, err)
		}
		return p, nil
	}
	if c.Name == "" {
		return "", exitcode.Refusedf("helm replay config has no chart (path or name)")
	}
	return c.Name, nil
}

func loadHelmConfig(refDir string) (helmConfig, error) {
	path := filepath.Join(refDir, ConfigPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return helmConfig{}, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg helmConfig
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return helmConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return cfg, nil
}
