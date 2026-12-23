// Package config loads the org config file: every value that is specific to an
// adopter's organisation. No org-specific string may appear anywhere in the
// careenage source; it all comes from here.
//
// The repo ships configs/example-org.yaml for a fictional org, and the test
// suite runs against it.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Config is the whole org config file.
type Config struct {
	// Org is a short identifier used in resource names.
	Org string `yaml:"org"`
	// LabelDomain prefixes every label careenage writes, e.g.
	// "example.com" yields "example.com/run-id".
	LabelDomain string `yaml:"labelDomain"`
	// RegistryHost is the production registry host that values files name
	// verbatim; the bed mirrors it locally so those values apply unchanged.
	RegistryHost string `yaml:"registryHost"`
	// AccountID is the AWS account the emulator impersonates.
	AccountID string `yaml:"accountID"`
	// Region the emulator serves.
	Region string `yaml:"region"`
	// RepoURLs maps a logical repo name to its git URL (infra, platform, ...).
	RepoURLs map[string]string `yaml:"repoURLs"`
	// Environments are the named deploy targets (dev, staging, prod).
	Environments []string `yaml:"environments"`
	// ReadOnlyContexts is the allowlist of real kubeconfig contexts the
	// snapshot command may read. Empty means no real access is possible.
	ReadOnlyContexts []string `yaml:"readOnlyContexts"`
	// TLSBundle is an optional path to a corporate CA bundle. It is never
	// used to disable verification, only to add trust.
	TLSBundle string `yaml:"tlsBundle"`
}

// Load reads and validates a config file from path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // reject typos rather than silently ignoring them
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return &c, nil
}

// Validate enforces the fields careenage cannot run without.
func (c *Config) Validate() error {
	required := map[string]string{
		"org":          c.Org,
		"labelDomain":  c.LabelDomain,
		"registryHost": c.RegistryHost,
		"accountID":    c.AccountID,
		"region":       c.Region,
	}
	for name, val := range required {
		if val == "" {
			return fmt.Errorf("missing required field %q", name)
		}
	}
	if len(c.RepoURLs) == 0 {
		return fmt.Errorf("missing required field %q", "repoURLs")
	}
	return nil
}

// RunLabel returns the fully-qualified label key for a careenage-owned label,
// e.g. RunLabel("run-id") == "example.com/run-id".
func (c *Config) RunLabel(name string) string {
	return c.LabelDomain + "/" + name
}

// ContextAllowed reports whether a real kubeconfig context may be read. An empty
// allowlist refuses everything.
func (c *Config) ContextAllowed(context string) bool {
	for _, allowed := range c.ReadOnlyContexts {
		if allowed == context {
			return true
		}
	}
	return false
}

// ExamplePath is the example config shipped in the repo, relative to the repo
// root.
func ExamplePath(repoRoot string) string {
	return filepath.Join(repoRoot, "configs", "example-org.yaml")
}
