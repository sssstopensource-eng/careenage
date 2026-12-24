package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/fidelity"
)

// fakeSource is a Source built from literals, so Capture and Check can be driven
// without a cluster.
type fakeSource struct {
	ctxName  string
	minor    string
	crds     []fidelity.CRDInfo
	nodes    int
	zones    []string
	policies []Policy
}

func (f fakeSource) Context() string { return f.ctxName }
func (f fakeSource) KubernetesMinor(context.Context) (string, error) {
	return f.minor, nil
}
func (f fakeSource) CRDs(context.Context) ([]fidelity.CRDInfo, error) { return f.crds, nil }
func (f fakeSource) Topology(context.Context) (Topology, error) {
	return Topology{Nodes: f.nodes, Zones: f.zones}, nil
}
func (f fakeSource) Policies(context.Context) ([]Policy, error) { return f.policies, nil }

func hash(ch string) string { return "sha256:" + strings.Repeat(ch, 64) }

func schemaPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "snapshot", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Capture turns CRDs into fingerprinted controllers and refuses a capture that
// saw nothing.
func TestCaptureBuildsControllerFingerprints(t *testing.T) {
	src := fakeSource{
		ctxName: "acme-staging-admin",
		minor:   "1.37",
		crds: []fidelity.CRDInfo{
			{Name: "widgets.example.com", Versions: []string{"v1"}, Hash: hash("a")},
			{Name: "gadgets.other.example.com", Versions: []string{"v1beta1"}, Hash: hash("b")},
		},
		nodes: 3,
		zones: []string{"us-east-1a"},
	}
	m, err := Capture(context.Background(), src)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if m.Context != "acme-staging-admin" || m.KubernetesMinor != "1.37" || m.Topology.Nodes != 3 {
		t.Fatalf("manifest headers wrong: %+v", m)
	}
	if len(m.Controllers) != 2 {
		t.Fatalf("want 2 controllers, got %d", len(m.Controllers))
	}
	byCRD := map[string]Controller{}
	for _, c := range m.Controllers {
		byCRD[c.CRD] = c
	}
	if c := byCRD["widgets.example.com"]; c.Name != "example.com" || c.Fingerprint != hash("a") {
		t.Errorf("widgets controller = %+v, want name example.com fingerprint %s", c, hash("a"))
	}
	if c := byCRD["gadgets.other.example.com"]; c.Name != "other.example.com" {
		t.Errorf("gadgets controller name = %q, want other.example.com", c.Name)
	}
}

func TestCaptureRefusesWhatSawNothing(t *testing.T) {
	_, err := Capture(context.Background(), fakeSource{ctxName: "c", minor: "1.37", nodes: 3})
	if err == nil || !strings.Contains(err.Error(), "no CRDs") {
		t.Fatalf("want a saw-nothing error for no CRDs, got %v", err)
	}
	_, err = Capture(context.Background(), fakeSource{
		ctxName: "c", minor: "1.37",
		crds: []fidelity.CRDInfo{{Name: "x.example.com", Hash: hash("a")}},
	})
	if err == nil || !strings.Contains(err.Error(), "no nodes") {
		t.Fatalf("want a saw-nothing error for no nodes, got %v", err)
	}
}

// Check finds a changed schema, a missing CRD and an added CRD, and flags a
// minor mismatch.
func TestCheckDetectsDrift(t *testing.T) {
	manifest := &Manifest{
		KubernetesMinor: "1.37",
		CRDs: []fidelity.CRDInfo{
			{Name: "a.example.com", Hash: hash("a")}, // will differ
			{Name: "b.example.com", Hash: hash("b")}, // will be missing
		},
	}
	live := fakeSource{
		minor: "1.37",
		crds: []fidelity.CRDInfo{
			{Name: "a.example.com", Hash: hash("c")}, // changed
			{Name: "d.example.com", Hash: hash("d")}, // added
		},
	}
	drifts, err := Check(context.Background(), manifest, live, Empty())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(drifts) != 3 {
		t.Fatalf("want 3 drifts, got %d: %v", len(drifts), drifts)
	}
	kinds := map[DriftKind]string{}
	for _, d := range drifts {
		kinds[d.Kind] = d.Name
	}
	if kinds[DriftCRDChanged] != "a.example.com" || kinds[DriftCRDMissing] != "b.example.com" || kinds[DriftCRDAdded] != "d.example.com" {
		t.Fatalf("drift classification wrong: %v", drifts)
	}

	// A minor mismatch is its own drift.
	live.minor = "1.38"
	drifts, err = Check(context.Background(), manifest, live, Empty())
	if err != nil {
		t.Fatal(err)
	}
	foundMinor := false
	for _, d := range drifts {
		if d.Kind == DriftMinor {
			foundMinor = true
		}
	}
	if !foundMinor {
		t.Fatalf("minor mismatch not reported: %v", drifts)
	}
}

// A comparison where neither side lists a CRD saw nothing: RUN INVALID (exit 2),
// never a green empty result.
func TestCheckNoSampleIsInvalid(t *testing.T) {
	_, err := Check(context.Background(), &Manifest{KubernetesMinor: "1.37"}, fakeSource{minor: "1.37"}, Empty())
	if err == nil {
		t.Fatal("want an error for a comparison that saw nothing")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Baseline {
		t.Fatalf("exit code = %v, want Baseline(2) (RUN INVALID): %v", got, err)
	}
	if !strings.Contains(err.Error(), "RUN INVALID") {
		t.Fatalf("error %q is not marked RUN INVALID", err)
	}
}

// An allowlisted difference is reported but does not fail the run; the allowlist
// entry must give a reason.
func TestAllowlistMarksAllowed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allow.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nallow:\n  - crd: d.example.com\n    reason: tracked in INFRA-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	allow, err := LoadAllowlist(path)
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	manifest := &Manifest{KubernetesMinor: "1.37", CRDs: []fidelity.CRDInfo{{Name: "a.example.com", Hash: hash("a")}}}
	live := fakeSource{minor: "1.37", crds: []fidelity.CRDInfo{
		{Name: "a.example.com", Hash: hash("a")},
		{Name: "d.example.com", Hash: hash("d")},
	}}
	drifts, err := Check(context.Background(), manifest, live, allow)
	if err != nil {
		t.Fatal(err)
	}
	if len(drifts) != 1 {
		t.Fatalf("want 1 drift, got %d: %v", len(drifts), drifts)
	}
	if !drifts[0].Allowed || drifts[0].Reason != "tracked in INFRA-1" {
		t.Fatalf("drift not marked allowed: %+v", drifts[0])
	}
	if len(Unallowed(drifts)) != 0 {
		t.Fatalf("an allowlisted drift must not fail the run: %v", Unallowed(drifts))
	}
}

func TestAllowlistRequiresReason(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allow.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nallow:\n  - crd: d.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAllowlist(path); err == nil {
		t.Fatal("an allowlist entry with no reason must be refused")
	}
}

// The committed example manifest satisfies the schema, and a manifest with an
// unknown field does not.
func TestManifestSchemaValidation(t *testing.T) {
	ex, err := filepath.Abs(filepath.Join("..", "..", "snapshot", "example-manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(ex, schemaPath(t))
	if err != nil {
		t.Fatalf("the example manifest must load: %v", err)
	}
	if m.Version != Version || len(m.CRDs) == 0 || len(m.Controllers) == 0 {
		t.Fatalf("example manifest parsed incompletely: %+v", m)
	}

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("version: 1\ncontext: c\nkubernetes_minor: \"1.37\"\ncrds: []\ncontrollers: []\ntopology:\n  nodes: 1\n  zones: []\nbogus: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad, schemaPath(t)); err == nil {
		t.Fatal("a manifest with an unknown field must be refused")
	}
}

func TestManifestVersionRefused(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "v2.yaml")
	// Satisfies nothing else either; the version check is what we assert on.
	body := "version: 2\ncontext: c\nkubernetes_minor: \"1.37\"\ncrds:\n  - name: a.example.com\n    versions: [v1]\n    hash: " + hash("a") + "\ncontrollers: []\ntopology:\n  nodes: 1\n  zones: []\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(p, schemaPath(t))
	if err == nil {
		t.Fatal("an unknown manifest version must be refused")
	}
}

// CRDInfosFromList reduces a kubectl List to name/versions/hash, using the same
// schema hash the fidelity registry uses.
func TestCRDInfosFromList(t *testing.T) {
	raw := []byte(`{"items":[
      {"metadata":{"name":"widgets.example.com"},"spec":{"versions":[{"name":"v1beta1"},{"name":"v1"}]}},
      {"metadata":{"name":"gadgets.example.com"},"spec":{"versions":[{"name":"v1"}]}}
    ]}`)
	infos, err := fidelity.CRDInfosFromList(raw)
	if err != nil {
		t.Fatalf("CRDInfosFromList: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("want 2, got %d", len(infos))
	}
	if infos[0].Name != "gadgets.example.com" {
		t.Fatalf("not sorted by name: %v", infos)
	}
	if got := infos[1].Versions; len(got) != 2 || got[0] != "v1" || got[1] != "v1beta1" {
		t.Fatalf("versions not sorted: %v", got)
	}
	if !strings.HasPrefix(infos[1].Hash, "sha256:") {
		t.Fatalf("hash missing: %q", infos[1].Hash)
	}
}

// A CRD with no served version is an error, not a silent skip.
func TestCRDInfosFromListRejectsEmpty(t *testing.T) {
	raw := []byte(`{"items":[{"metadata":{"name":"x.example.com"},"spec":{"versions":[]}}]}`)
	if _, err := fidelity.CRDInfosFromList(raw); err == nil {
		t.Fatal("a CRD with no versions must be an error")
	}
}
