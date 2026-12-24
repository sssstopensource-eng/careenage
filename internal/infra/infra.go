// Package infra reads the infrastructure repository: it extracts the versions a
// ref pins - Terraform providers and modules - with a REAL HCL parser (never a
// regex), and refuses Terraform that could reach a real cloud.
//
// Two things are deliberate:
//
//   - The versions come from the infra repo AT A REF, not from the bed. A bed is
//     a place to run; what the platform pins is what the replay is about.
//   - A ref is materialised read-only (git archive into a temp dir), so reading
//     an infra ref never touches the caller's working tree.
package infra

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
)

// Inventory is what a ref's Terraform declares.
type Inventory struct {
	// RequiredVersion is terraform.required_version.
	RequiredVersion string
	// Backends are terraform.backend blocks.
	Backends []Backend
	// Providers are required/provided providers, with their version constraint
	// and whether they are pointed at a local (non-cloud) endpoint.
	Providers []Provider
	// Modules are module blocks, with their source and version.
	Modules []Module
}

// Backend is a terraform backend block.
type Backend struct {
	Type string
	// Attrs are the backend's attribute names (values may be expressions, so
	// only the names are recorded).
	Attrs []string
}

// Provider is one provider requirement or configuration.
type Provider struct {
	// Name is the provider's local name, e.g. "aws".
	Name string
	// Version is the constraint from required_providers, if any.
	Version string
	// EndpointOverride is a non-empty endpoint the provider configuration sets,
	// which is how a bed points a cloud provider at the local emulator.
	EndpointOverride string
	// Configured reports whether a provider block (not just a requirement)
	// exists.
	Configured bool
}

// Module is one module block.
type Module struct {
	Name    string
	Source  string
	Version string
}

// cloudProviders are providers that reach a real cloud by default. A provider
// block for one of these is refused unless it sets an endpoint override.
var cloudProviders = map[string]bool{
	"aws": true, "awscc": true, "google": true, "google-beta": true,
	"azurerm": true, "azuread": true, "azurestack": true, "alicloud": true,
	"oci": true, "digitalocean": true, "linode": true, "vsphere": true,
	"huaweicloud": true, "ibm": true, "tencentcloud": true, "openstack": true,
	"heroku": true, "cloudflare": true, "datadog": true,
}

// ExtractDir reads every *.tf file in dir and returns what it declares. A parse
// error is fatal: a file this parser cannot read is a file whose versions are
// unknown, and an unknown tower is not a pin.
func ExtractDir(dir string) (*Inventory, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read infra dir %s: %w", dir, err)
	}
	inv := &Inventory{}
	files := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tf") {
			continue
		}
		files++
		path := filepath.Join(dir, e.Name())
		if err := extractFile(path, inv); err != nil {
			return nil, err
		}
	}
	if files == 0 {
		return nil, fmt.Errorf("no .tf files in %s", dir)
	}
	inv.normalise()
	return inv, nil
}

func extractFile(path string, inv *Inventory) error {
	p := hclparse.NewParser()
	f, diags := p.ParseHCLFile(path)
	if diags.HasErrors() {
		return fmt.Errorf("parse %s: %s", path, diags.Error())
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return fmt.Errorf("parse %s: unexpected body type", path)
	}
	for _, block := range body.Blocks {
		switch block.Type {
		case "terraform":
			extractTerraform(block, inv)
		case "provider":
			extractProvider(block, inv)
		case "module":
			extractModule(block, inv)
		}
	}
	return nil
}

func extractTerraform(block *hclsyntax.Block, inv *Inventory) {
	if attr, ok := block.Body.Attributes["required_version"]; ok {
		inv.RequiredVersion = literal(attr.Expr)
	}
	for _, nested := range block.Body.Blocks {
		switch nested.Type {
		case "backend":
			if len(nested.Labels) > 0 {
				inv.Backends = append(inv.Backends, Backend{Type: nested.Labels[0], Attrs: attrNames(nested.Body)})
			}
		case "required_providers":
			for name, attr := range nested.Body.Attributes {
				inv.Providers = append(inv.Providers, Provider{Name: name, Version: objectString(attr.Expr, "version")})
			}
		}
	}
}

func extractProvider(block *hclsyntax.Block, inv *Inventory) {
	if len(block.Labels) == 0 {
		return
	}
	name := block.Labels[0]
	override := ""
	if attr, ok := block.Body.Attributes["endpoint"]; ok {
		override = literal(attr.Expr)
	}
	for _, nested := range block.Body.Blocks {
		if nested.Type == "endpoints" || nested.Type == "endpoint" {
			// endpoints { s3 = "http://..." } - take any non-empty literal.
			for _, attr := range nested.Body.Attributes {
				if v := literal(attr.Expr); v != "" {
					override = v
				}
			}
		}
	}
	inv.Providers = append(inv.Providers, Provider{Name: name, EndpointOverride: override, Configured: true})
}

func extractModule(block *hclsyntax.Block, inv *Inventory) {
	if len(block.Labels) == 0 {
		return
	}
	m := Module{Name: block.Labels[0]}
	if attr, ok := block.Body.Attributes["source"]; ok {
		m.Source = literal(attr.Expr)
	}
	if attr, ok := block.Body.Attributes["version"]; ok {
		m.Version = literal(attr.Expr)
	}
	inv.Modules = append(inv.Modules, m)
}

// normalise merges provider requirements and configurations by name and sorts
// everything, so the inventory is stable.
func (inv *Inventory) normalise() {
	merged := map[string]Provider{}
	for _, p := range inv.Providers {
		cur, ok := merged[p.Name]
		if !ok {
			cur.Name = p.Name
		}
		if p.Version != "" {
			cur.Version = p.Version
		}
		if p.Configured {
			cur.Configured = true
		}
		if p.EndpointOverride != "" {
			cur.EndpointOverride = p.EndpointOverride
		}
		merged[p.Name] = cur
	}
	inv.Providers = inv.Providers[:0]
	for _, p := range merged {
		inv.Providers = append(inv.Providers, p)
	}
	sort.Slice(inv.Providers, func(i, j int) bool { return inv.Providers[i].Name < inv.Providers[j].Name })
	for i := range inv.Backends {
		sort.Strings(inv.Backends[i].Attrs)
	}
	sort.Slice(inv.Backends, func(i, j int) bool { return inv.Backends[i].Type < inv.Backends[j].Type })
	sort.Slice(inv.Modules, func(i, j int) bool { return inv.Modules[i].Name < inv.Modules[j].Name })
}

// RefuseRealCloud refuses Terraform that could reach a real cloud: any backend
// that is not the local one, and any cloud provider that is configured without an
// endpoint override. It is a refusal (exit 4), not a warning: careenage must not
// be the thing that runs a real apply.
func RefuseRealCloud(inv *Inventory) error {
	for _, b := range inv.Backends {
		if b.Type != "local" {
			return exitcode.Refusedf("terraform backend %q can hold state in a real cloud; only \"local\" is allowed", b.Type)
		}
	}
	for _, p := range inv.Providers {
		if !cloudProviders[p.Name] || !p.Configured {
			continue
		}
		if p.EndpointOverride == "" {
			return exitcode.Refusedf("provider %q is configured with no endpoint override; it could reach the real cloud", p.Name)
		}
	}
	return nil
}

// Materialize writes the tree at ref, from the git repo at repo, into dir. It
// never touches the caller's working tree.
func Materialize(ctx context.Context, repo, ref, dir string) error {
	if repo == "" || ref == "" {
		return fmt.Errorf("materialise needs a repo and a ref")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	out, err := execx.Command(ctx, "git", "-C", repo, "archive", "--format=tar", ref)
	if err != nil {
		return fmt.Errorf("read ref %s of %s: %w", ref, repo, err)
	}
	return untar(bytes.NewReader(out), dir)
}

func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		// Reject a path that escapes dir (a malicious archive).
		clean := filepath.Clean(hdr.Name)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
			return fmt.Errorf("archive entry %q escapes the destination", hdr.Name)
		}
		target := filepath.Join(dir, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
	}
}

// literal returns a string value for an expression that is a literal string, or
// "" when it is anything else (a variable, a function call). A version that is
// not statically known is not a pin, and must not be reported as one.
func literal(e hcl.Expression) string {
	v, diags := e.Value(nil)
	if diags.HasErrors() || v.IsNull() || !v.IsKnown() || v.Type() != cty.String {
		return ""
	}
	return v.AsString()
}

// objectString returns a named string attribute of an object expression, e.g.
// the "version" of { source = "...", version = "~> 5.0" }.
func objectString(e hcl.Expression, key string) string {
	v, diags := e.Value(nil)
	if diags.HasErrors() || !v.IsKnown() || v.IsNull() {
		return ""
	}
	if !v.Type().IsObjectType() && !v.Type().IsMapType() {
		return ""
	}
	if _, ok := v.Type().AttributeTypes()[key]; !ok {
		return ""
	}
	attr := v.GetAttr(key)
	if attr.IsNull() || !attr.IsKnown() || attr.Type() != cty.String {
		return ""
	}
	return attr.AsString()
}

func attrNames(body *hclsyntax.Body) []string {
	out := make([]string, 0, len(body.Attributes))
	for name := range body.Attributes {
		out = append(out, name)
	}
	return out
}
