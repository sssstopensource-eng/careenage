package policy

import (
	"context"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/tools"
)

func testParams() Params { return Params{RegistryHost: "registry.acme.example"} }

// TestReferenceMatchesGrid is the reference evaluator's own test. The grid's
// expectations are hand-written, so this is a real test of the rule
// implementation rather than a restatement of it.
func TestReferenceMatchesGrid(t *testing.T) {
	rules := Rules()
	p := testParams()
	for _, c := range Grid() {
		got := messages(Evaluate(rules, p, WorkloadFromPod(c.Pod)))
		if diff := compare(c.Want, got); diff != "" {
			t.Errorf("%s (%s): %s", c.Name, c.Why, diff)
		}
	}
}

// TestGridHasBothSides refuses a grid that cannot tell the two verdicts apart:
// if every case were denied (or every case admitted), every engine would agree
// with the reference for the wrong reason.
func TestGridHasBothSides(t *testing.T) {
	admitted, denied := 0, 0
	for _, c := range Grid() {
		if len(c.Want) == 0 {
			admitted++
		} else {
			denied++
		}
	}
	if admitted == 0 || denied == 0 {
		t.Fatalf("grid has %d admitted and %d denied cases; a grid needs both", admitted, denied)
	}
	for _, r := range Rules() {
		var want []string
		for _, c := range Grid() {
			if w := wantFor(r, c); len(w) > 0 {
				want = append(want, c.Name)
			}
		}
		if len(want) == 0 {
			t.Errorf("rule %s has no case that violates it", r.Name)
		}
		if len(want) == len(Grid()) {
			t.Errorf("rule %s has no case that satisfies it", r.Name)
		}
	}
}

// TestEveryRuleIsCarriedAndTranslatable: a rule declared for an engine must have
// that engine's translation. An engine listed with no artifact would install
// nothing and look like enforcement.
func TestEveryRuleIsCarriedAndTranslatable(t *testing.T) {
	for _, r := range Rules() {
		if len(r.Engines) == 0 {
			t.Errorf("rule %s declares no engine", r.Name)
		}
		for _, e := range r.Engines {
			if !ValidEngine(string(e)) {
				t.Errorf("rule %s declares unknown engine %q", r.Name, e)
			}
		}
		if r.Rego == "" {
			t.Errorf("rule %s has no rego translation", r.Name)
		}
		if r.Kyverno == nil {
			t.Errorf("rule %s has no kyverno translation", r.Name)
		}
		if carriedBy(r, VAP) && r.VAP == nil {
			t.Errorf("rule %s is carried by vap but has no translation", r.Name)
		}
		if !carriedBy(r, VAP) && r.VAP != nil {
			t.Errorf("rule %s has a vap translation but is not carried by vap", r.Name)
		}
	}
}

// TestImagePinned pins the pinning boundary itself, because both the Go
// reference and the rego depend on it agreeing.
func TestImagePinned(t *testing.T) {
	cases := []struct {
		image string
		want  bool
	}{
		{"registry.acme.example/app:1.2.3", true},
		{"registry.acme.example/app@sha256:abc", true},
		{"registry.acme.example/app:latest", false},
		{"registry.acme.example/app", false},
		{"registry.acme.example/team/app:1.0", true},
		{"registry.acme.example:5000/app", false},
		{"registry.acme.example:5000/app:1.0", true},
		{"registry.acme.example/app:", false},
	}
	for _, c := range cases {
		if got := imagePinned(c.image); got != c.want {
			t.Errorf("imagePinned(%q) = %v, want %v", c.image, got, c.want)
		}
	}
}

// TestGatekeeperObjectsCarryNoOrgValue: the constraint template must be generic
// and the constraint must carry the org value, or the template would not be
// reusable across adopters.
func TestGatekeeperObjectsCarryNoOrgValue(t *testing.T) {
	p := testParams()
	objs, err := GatekeeperObjects(Rules(), p)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(objs) != 4 {
		t.Fatalf("rendered %d gatekeeper objects, want 4 (two templates, two constraints)", len(objs))
	}
	for _, o := range objs {
		var doc map[string]any
		if err := yaml.Unmarshal(o.YAML, &doc); err != nil {
			t.Fatalf("%s: rendered yaml does not parse: %v", o.Name, err)
		}
		if o.Kind == "ConstraintTemplate" && strings.Contains(string(o.YAML), p.RegistryHost) {
			t.Errorf("%s: constraint template contains the org registry host; it must come from the constraint", o.Name)
		}
		if o.Kind == "ConstraintTemplate" {
			continue
		}
		// A constraint carries its rule's org parameter, and nothing when the
		// rule needs none.
		r, err := RuleByName(o.Name)
		if err != nil {
			t.Fatalf("rendered a constraint for an unknown rule %q: %v", o.Name, err)
		}
		if r.Param == "" && strings.Contains(string(o.YAML), p.RegistryHost) {
			t.Errorf("%s: constraint carries the registry host but its rule takes no parameter", o.Name)
		}
		if r.Param != "" && !strings.Contains(string(o.YAML), p.RegistryHost) {
			t.Errorf("%s: constraint does not carry the org registry host", o.Name)
		}
	}
}

// TestGatorSuiteCoversEveryRuleAndCase: a suite that quietly omits a case would
// report green on less than the grid.
func TestGatorSuiteCoversEveryRuleAndCase(t *testing.T) {
	files, err := GatorSuite(Rules(), testParams())
	if err != nil {
		t.Fatalf("render suite: %v", err)
	}
	var suite gatorSuite
	if err := yaml.Unmarshal(files["suite.yaml"], &suite); err != nil {
		t.Fatalf("suite does not parse: %v", err)
	}
	wantTests := len(RuleNames(Rules(), Gatekeeper))
	if len(suite.Tests) != wantTests {
		t.Fatalf("suite has %d tests, want %d", len(suite.Tests), wantTests)
	}
	for _, test := range suite.Tests {
		if len(test.Cases) != len(Grid()) {
			t.Errorf("test %s has %d cases, the grid has %d", test.Name, len(test.Cases), len(Grid()))
		}
		for _, c := range test.Cases {
			if _, ok := files[c.Object]; !ok {
				t.Errorf("test %s case %s references %s, which was not rendered", test.Name, c.Name, c.Object)
			}
		}
	}
}

// TestVAPObjectsGuardOptionalFields: every has() must sit on a field the Pod
// schema marks optional. A has() on a field the API server defaults is a CEL
// type error, and under failurePolicy: Fail that denies every write.
func TestVAPObjectsGuardOptionalFields(t *testing.T) {
	objs, err := VAPObjects(Rules(), testParams())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("rendered %d vap objects, want 2 (a policy and a binding)", len(objs))
	}
	var expr string
	for _, o := range objs {
		var doc map[string]any
		if err := yaml.Unmarshal(o.YAML, &doc); err != nil {
			t.Fatalf("%s: rendered yaml does not parse: %v", o.Name, err)
		}
		if o.Kind == "ValidatingAdmissionPolicy" {
			spec := doc["spec"].(map[string]any)
			validations := spec["validations"].([]any)
			expr = validations[0].(map[string]any)["expression"].(string)
		}
	}
	for _, guarded := range []string{
		"has(object.spec.hostNetwork)", "has(object.spec.volumes)", "has(v.hostPath)",
		"has(c.securityContext)", "has(c.securityContext.privileged)", "has(object.spec.initContainers)",
	} {
		if !strings.Contains(expr, guarded) {
			t.Errorf("expression does not guard %s: a field the API server defaults must not be has()'d, and an optional one must be", guarded)
		}
	}
	if strings.Contains(expr, "!= null") {
		t.Errorf("expression uses a != null guard on a non-nullable field, which is a CEL type error under failurePolicy: Fail")
	}
}

// TestOfflineHarnessCatchesABrokenTranslation is the negative control for the
// offline differential: a deliberately broken rego translation must turn gator
// red. Without this, a harness that cannot fail would look exactly like a
// harness that passes.
func TestOfflineHarnessCatchesABrokenTranslation(t *testing.T) {
	if ok, _ := tools.Status("gator"); !ok {
		t.Skip("gator is not installed; run `careenage tools install`")
	}
	bin, err := tools.Ensure(context.Background(), "gator")
	if err != nil {
		t.Fatalf("gator: %v", err)
	}
	// Drop the mutable-tag check: an engine that no longer refuses :latest must
	// disagree with the grid.
	rules := Rules()
	for i := range rules {
		if rules[i].Name == RuleImageProvenance {
			broken := strings.Replace(rules[i].Rego, "\ttag != \"latest\"\n", "", 1)
			if broken == rules[i].Rego {
				t.Fatal("could not break the rego: the expected line was not found, so this control proves nothing")
			}
			rules[i].Rego = broken
		}
	}
	res, err := runGator(context.Background(), bin, rules, testParams())
	if err == nil && res.Passed() {
		t.Fatalf("gator passed a translation that drops the mutable-tag check:\n%s", res.Evidence)
	}
	if len(res.Failures) == 0 {
		t.Fatalf("gator reported no failing case for the broken translation:\n%s", res.Evidence)
	}
}

// TestOfflineEnginesAgreeWithTheGrid runs the real testers when they are
// installed. It is skipped rather than failing when a tool is absent, because
// `go test` must not download binaries; the milestone proof installs them and
// calls `careenage policy test`.
func TestOfflineEnginesAgreeWithTheGrid(t *testing.T) {
	cfg := OfflineConfig{}
	if ok, _ := tools.Status("gator"); ok {
		bin, err := tools.Ensure(context.Background(), "gator")
		if err != nil {
			t.Fatalf("gator: %v", err)
		}
		cfg.GatorBin = bin
	}
	if ok, _ := tools.Status("kyverno"); ok {
		bin, err := tools.Ensure(context.Background(), "kyverno")
		if err != nil {
			t.Fatalf("kyverno: %v", err)
		}
		cfg.KyvernoBin = bin
	}
	if cfg.GatorBin == "" || cfg.KyvernoBin == "" {
		t.Skip("gator or kyverno is not installed; run `careenage tools install`")
	}
	results, err := RunOffline(context.Background(), cfg, Rules(), testParams())
	if err != nil {
		t.Fatalf("offline run: %v", err)
	}
	for _, r := range results {
		if !r.Passed() {
			t.Errorf("%s\n%s", r.Summary(), r.Evidence)
		}
	}
}
