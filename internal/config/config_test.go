package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadExampleConfig(t *testing.T) {
	// The test suite runs against the shipped example config.
	c, err := Load(filepath.Join("..", "..", "configs", "example-org.yaml"))
	if err != nil {
		t.Fatalf("load example config: %v", err)
	}
	if c.Org != "acme" {
		t.Errorf("org = %q, want acme", c.Org)
	}
	if got := c.RunLabel("run-id"); got != "platform.acme.example/run-id" {
		t.Errorf("RunLabel = %q", got)
	}
	if !c.ContextAllowed("acme-staging-admin") {
		t.Error("staging context should be allowed")
	}
	if c.ContextAllowed("prod-admin") {
		t.Error("unknown context must not be allowed")
	}
}

func TestValidateRejectsMissingFields(t *testing.T) {
	c := &Config{Org: "acme"}
	if err := c.Validate(); err == nil {
		t.Fatal("expected validation error for missing fields")
	}
}

func TestLoadRejectsUnknownField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(path, []byte("org: acme\nnotAField: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected error for unknown field")
	}
}
