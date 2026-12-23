package policy

import (
	"fmt"
	"strings"
)

// Kyverno's policy type changed upstream: v1.20 removed execution of the legacy
// kyverno.io/v1 ClusterPolicy (the API stays readable but the CLI refuses to run
// it). Rules are therefore rendered as policies.kyverno.io/v1 ValidatingPolicy,
// whose CEL validations mirror the ValidatingAdmissionPolicy shape.
//
// It remains a genuinely separate translation rather than a copy of the VAP: a
// second CEL implementation with its own compiler, its own environment and its
// own library set, run offline by the Kyverno CLI.
func KyvernoPolicy(rules []Rule, p Params) ([]Object, error) {
	var out []Object
	for _, r := range rules {
		if r.Kyverno == nil {
			return nil, fmt.Errorf("rule %s has no kyverno translation", r.Name)
		}
		cel := r.Kyverno(p)
		if cel.Expression == "" || cel.Message == "" {
			return nil, fmt.Errorf("rule %s has an incomplete kyverno translation", r.Name)
		}
		doc := kyvernoValidatingPolicy{
			APIVersion: "policies.kyverno.io/v1",
			Kind:       "ValidatingPolicy",
			Metadata:   objectMeta{Name: r.Name},
			Spec: kyvernoPolicySpec{
				ValidationActions: []string{"Deny"},
				MatchConstraints:  matchConstraints{ResourceRules: []resourceRule{podResourceRule()}},
				Validations:       []celValidation{{Expression: cel.Expression, Message: cel.Message}},
			},
		}
		raw, err := marshalYAML(doc)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: r.Name, Kind: "ValidatingPolicy", YAML: raw})
	}
	return out, nil
}

// podResourceRule is the match every engine shares: Pods, on create and update.
//
// CREATE and UPDATE only, because DELETE carries a null object: an expression
// that denied it would block removal of the very workloads the rules reject.
func podResourceRule() resourceRule {
	return resourceRule{
		APIGroups:   []string{""},
		APIVersions: []string{"v1"},
		Operations:  []string{"CREATE", "UPDATE"},
		Resources:   []string{"pods"},
		Scope:       "Namespaced",
	}
}

// imageProvenanceKyverno is the provenance rule as CEL.
//
// The init-container branch is guarded with has(): the field is optional, and an
// unguarded access to an absent list is an evaluation error, which under a
// fail-closed action denies every write.
func imageProvenanceKyverno(p Params) CELPolicy {
	per := compliantContainer(p.RegistryHost)
	return CELPolicy{
		Expression: fmt.Sprintf(`object == null || (
  object.spec.containers.all(c, %s) &&
  (!has(object.spec.initContainers) || object.spec.initContainers.all(c, %s))
)`, per, per),
		Message: fmt.Sprintf("%s: every container image must come from %s and be pinned to an immutable tag or digest",
			RuleImageProvenance, p.RegistryHost),
	}
}

// compliantContainer is the per-container predicate: the image comes from the org
// registry and is pinned, by digest or by an explicit tag that is not "latest".
//
// It deliberately uses plain string predicates rather than a regex. A regex for
// the host would need `\.` in the pattern, and a CEL string literal has no `\.`
// escape, so the expression would fail to compile in the engine while looking
// correct in the Go source. Anchoring by `startsWith` is also exact: a host that
// merely begins with the registry's name does not match.
//
// `contains(':')` is the tag test, and it is safe here because the image must
// already start with "<host>/", which has no port. An image with no tag resolves
// to the mutable :latest, so it must fail - that is the case the reference
// distinguishes and the one a naive "not :latest" check lets through.
func compliantContainer(host string) string {
	return fmt.Sprintf(`(c.image.startsWith('%s/') && (c.image.contains('@sha256:') || (c.image.contains(':') && !c.image.endsWith(':latest') && !c.image.endsWith(':'))))`, host)
}

// workloadHardeningKyverno is the hardening rule as CEL. It is the same
// expression the VAP carries, deliberately: two CEL engines, one expression, so
// a disagreement is a difference between the engines rather than between two
// hand-written translations.
func workloadHardeningKyverno(p Params) CELPolicy { return workloadHardeningVAP(p) }

// KyvernoTestCases renders one resource file per grid case, keyed by case name.
// The CLI is run once per resource, so a case's verdict can be attributed to the
// workload that produced it.
func KyvernoTestCases() (Files, error) {
	files := Files{}
	for _, c := range Grid() {
		raw, err := marshalYAML(PodManifest(c))
		if err != nil {
			return nil, err
		}
		files["resources/"+c.Name+".yaml"] = raw
	}
	return files, nil
}

// PodObjects renders the grid as Pod manifests, keyed by case name: what the
// in-cluster proof applies and what the offline testers consume.
func PodObjects() (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, c := range Grid() {
		raw, err := marshalYAML(PodManifest(c))
		if err != nil {
			return nil, err
		}
		out[c.Name] = raw
	}
	return out, nil
}

// RuleFor returns the rule whose name appears in a message, or "" when the
// message names no rule this version ships. It is how a denial is credited to a
// rule instead of merely observed.
func RuleFor(message string) string {
	for _, r := range Rules() {
		if strings.Contains(message, r.Name) {
			return r.Name
		}
	}
	return ""
}

// Kyverno ValidatingPolicy shapes.
type kyvernoValidatingPolicy struct {
	APIVersion string            `yaml:"apiVersion"`
	Kind       string            `yaml:"kind"`
	Metadata   objectMeta        `yaml:"metadata"`
	Spec       kyvernoPolicySpec `yaml:"spec"`
}

type kyvernoPolicySpec struct {
	ValidationActions []string         `yaml:"validationActions"`
	MatchConstraints  matchConstraints `yaml:"matchConstraints"`
	Validations       []celValidation  `yaml:"validations"`
}
