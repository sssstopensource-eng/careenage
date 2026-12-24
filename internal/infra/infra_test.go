package infra

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
)

func writeTf(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The parser reads what a ref declares: required_version, the backend, provider
// versions and module sources - from HCL, not from a regex.
func TestExtractDir(t *testing.T) {
	dir := t.TempDir()
	writeTf(t, dir, "versions.tf", `
terraform {
  required_version = ">= 1.5.0"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.60"
    }
    null = {
      source = "hashicorp/null"
    }
  }
  backend "local" {}
}
`)
	writeTf(t, dir, "main.tf", `
provider "aws" {
  region = "us-east-1"
  endpoints {
    s3 = "http://127.0.0.1:9000"
  }
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.8.1"
}
`)

	inv, err := ExtractDir(dir)
	if err != nil {
		t.Fatalf("ExtractDir: %v", err)
	}
	if inv.RequiredVersion != ">= 1.5.0" {
		t.Errorf("required_version = %q", inv.RequiredVersion)
	}
	if len(inv.Backends) != 1 || inv.Backends[0].Type != "local" {
		t.Errorf("backends = %+v", inv.Backends)
	}
	got := map[string]Provider{}
	for _, p := range inv.Providers {
		got[p.Name] = p
	}
	if got["aws"].Version != "~> 5.60" || !got["aws"].Configured || got["aws"].EndpointOverride == "" {
		t.Errorf("aws provider = %+v", got["aws"])
	}
	if got["null"].Version != "" || got["null"].Configured {
		t.Errorf("null provider = %+v", got["null"])
	}
	if len(inv.Modules) != 1 || inv.Modules[0].Source != "terraform-aws-modules/vpc/aws" || inv.Modules[0].Version != "5.8.1" {
		t.Errorf("modules = %+v", inv.Modules)
	}
}

// A version that is not a literal (a variable) is not a pin, and must not be
// reported as one.
func TestExtractDirIgnoresNonLiterals(t *testing.T) {
	dir := t.TempDir()
	writeTf(t, dir, "main.tf", `
variable "chart_version" { default = "1.2.3" }
module "x" {
  source  = "example.com/x/y"
  version = var.chart_version
}
`)
	inv, err := ExtractDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Modules[0].Version != "" {
		t.Fatalf("a variable version must not be reported as a pin: %q", inv.Modules[0].Version)
	}
}

// Terraform that could reach a real cloud is refused (exit 4).
func TestRefuseRealCloud(t *testing.T) {
	cases := []struct {
		name  string
		inv   *Inventory
		refus bool
	}{
		{
			name:  "remote backend",
			inv:   &Inventory{Backends: []Backend{{Type: "s3"}}},
			refus: true,
		},
		{
			name:  "cloud provider with no endpoint override",
			inv:   &Inventory{Providers: []Provider{{Name: "aws", Configured: true}}},
			refus: true,
		},
		{
			name: "cloud provider pointed at a local endpoint",
			inv:  &Inventory{Providers: []Provider{{Name: "aws", Configured: true, EndpointOverride: "http://127.0.0.1:9000"}}},
		},
		{
			name: "a requirement alone is not a configuration",
			inv:  &Inventory{Providers: []Provider{{Name: "aws", Version: "~> 5.0", Configured: false}}},
		},
		{
			name: "local backend and a local provider",
			inv:  &Inventory{Backends: []Backend{{Type: "local"}}, Providers: []Provider{{Name: "null", Configured: true}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := RefuseRealCloud(tc.inv)
			if tc.refus {
				var ec *exitcode.Error
				if !errors.As(err, &ec) || ec.Code != exitcode.Refused {
					t.Fatalf("expected Refused, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected allowed, got %v", err)
			}
		})
	}
}

// Materialize reads a ref out of a git repo without touching its working tree,
// and the tree it writes is parseable.
func TestMaterialize(t *testing.T) {
	if _, err := execx.Command(context.Background(), "git", "--version"); err != nil {
		t.Skip("git is not available")
	}
	repo := t.TempDir()
	// -b trunk: the machine's global pre-commit hook refuses commits on main, and
	// this fixture is a throwaway repo, not a change to the platform.
	runGit(t, repo, "init", "-q", "-b", "trunk")
	runGit(t, repo, "config", "user.email", "t@example.com")
	runGit(t, repo, "config", "user.name", "t")
	writeTf(t, repo, "main.tf", "terraform {\n  required_version = \"1.6.0\"\n}\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "v1")
	first := revParse(t, repo, "HEAD")

	writeTf(t, repo, "main.tf", "terraform {\n  required_version = \"1.7.0\"\n}\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "v2")

	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "at-ref")
	if err := Materialize(ctx, repo, first, dest); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	inv, err := ExtractDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if inv.RequiredVersion != "1.6.0" {
		t.Fatalf("materialised the wrong ref: required_version = %q", inv.RequiredVersion)
	}
	// The caller's working tree is untouched.
	invHead, err := ExtractDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if invHead.RequiredVersion != "1.7.0" {
		t.Fatalf("the working tree changed: required_version = %q", invHead.RequiredVersion)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := execx.Command(context.Background(), "git", append([]string{"-C", dir}, args...)...); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}

func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	out, err := execx.Command(context.Background(), "git", "-C", dir, "rev-parse", rev)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
