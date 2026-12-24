package policy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SystemNamespace is where careenage's own components run: controllers, the
// policy engine, the backstop, and the policy objects themselves.
const SystemNamespace = "careenage-system"

// WorkloadNamespace is where the workloads a policy layer is proven against
// land. It is separate from the system namespace because a test workload is not
// a system component.
const WorkloadNamespace = "careenage-workloads"

// ExemptNamespaces are the namespaces the rules do not police.
//
// This is not an oversight, it is what makes the rules usable. kube-proxy, the
// CNI and the storage plugin run privileged and on the host network by design,
// so a rule that matched kube-system would refuse the control plane's own
// components - and the storage plugin's own pod mounts a hostPath volume, so the
// hardening rule would refuse it too, taking the cluster's storage with it. And a
// fail-closed backstop that matched careenage's own namespace could refuse the
// very pods that answer it: the webhook would lock the operator out of the
// cluster it exists to protect. Everything a bed's policy layer is proven
// against lives in WorkloadNamespace instead.
var ExemptNamespaces = []string{
	"kube-system",
	"kube-public",
	"kube-node-lease",
	// The cluster's own storage plugin: kind ships it, and it mounts a hostPath
	// volume because that is what a node-local provisioner does.
	"local-path-storage",
	SystemNamespace,
}

// imageProvenanceRego is the ConstraintTemplate body for the provenance rule.
//
// It uses the classic constraint-template dialect (partial-set rules with a
// `[{"msg": msg}]` head): Gatekeeper's template compiler rejects the newer
// `contains ... if` spelling, which is what gator reports as a parse error at
// the head of the rule. The registry host comes from the constraint parameters
// rather than being hard-coded, so the template carries no org value.
const imageProvenanceRego = `package careenage.imageprovenance

registry_host := input.parameters.registryHost

violation[{"msg": msg}] {
	container := all_containers[_]
	not from_registry(container.image)
	msg := sprintf("careenage-image-provenance: container %s image %q is not from %s", [container.name, container.image, registry_host])
}

violation[{"msg": msg}] {
	container := all_containers[_]
	from_registry(container.image)
	not image_pinned(container.image)
	msg := sprintf("careenage-image-provenance: container %s image %q is not pinned to an immutable tag or digest", [container.name, container.image])
}

all_containers[c] {
	c := input.review.object.spec.containers[_]
}

all_containers[c] {
	c := input.review.object.spec.initContainers[_]
}

from_registry(image) {
	startswith(image, sprintf("%s/", [registry_host]))
}

# A digest is the strongest pin.
image_pinned(image) {
	contains(image, "@sha256:")
}

# Otherwise the pin is the tag of the final path segment. The tag is what follows
# the last colon AFTER the last slash, so a registry port (registry:5000/app) is
# not mistaken for a tag. An image with no tag resolves to :latest, which is
# mutable, so it is not pinned.
image_pinned(image) {
	segments := split(image, "/")
	last := segments[count(segments) - 1]
	parts := split(last, ":")
	count(parts) > 1
	tag := parts[count(parts) - 1]
	tag != ""
	tag != "latest"
}
`

// workloadHardeningRego is the ConstraintTemplate body for the hardening rule.
const workloadHardeningRego = `package careenage.workloadhardening

violation[{"msg": msg}] {
	container := all_containers[_]
	container.securityContext.privileged == true
	msg := sprintf("careenage-workload-hardening: container %s is privileged", [container.name])
}

violation[{"msg": msg}] {
	input.review.object.spec.hostNetwork == true
	msg := "careenage-workload-hardening: pod uses hostNetwork"
}

violation[{"msg": msg}] {
	volume := input.review.object.spec.volumes[_]
	volume.hostPath
	msg := sprintf("careenage-workload-hardening: volume %s uses hostPath", [volume.name])
}

all_containers[c] {
	c := input.review.object.spec.containers[_]
}

all_containers[c] {
	c := input.review.object.spec.initContainers[_]
}
`

// gatekeeperKind is the constraint kind a rule compiles to:
// careenage-image-provenance -> CareenageImageProvenance.
func gatekeeperKind(ruleName string) string {
	var b strings.Builder
	for _, part := range strings.Split(ruleName, "-") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]))
		b.WriteString(part[1:])
	}
	return b.String()
}

// constraintTemplates renders one ConstraintTemplate per rule the Gatekeeper
// engine carries.
func constraintTemplates(rules []Rule, p Params) ([]Object, error) {
	var out []Object
	for _, r := range rules {
		if !carriedBy(r, Gatekeeper) {
			continue
		}
		// A rule with no org parameter still needs a schema, so the constraint
		// body stays a valid object.
		props := map[string]any{}
		if r.Param != "" {
			props[r.Param] = map[string]any{"type": "string"}
		}
		ct := constraintTemplate{
			APIVersion: "templates.gatekeeper.sh/v1",
			Kind:       "ConstraintTemplate",
			Metadata:   objectMeta{Name: strings.ReplaceAll(r.Name, "-", "")},
			Spec: constraintTemplateSpec{
				CRD: ctCRD{Spec: ctCRDSpec{
					Names: ctNames{Kind: gatekeeperKind(r.Name)},
					Validation: ctValidation{OpenAPIV3Schema: map[string]any{
						"type":       "object",
						"properties": props,
					}},
				}},
				Targets: []ctTarget{{Target: "admission.k8s.gatekeeper.sh", Rego: r.Rego}},
			},
		}
		raw, err := marshalYAML(ct)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: ct.Metadata.Name, Kind: "ConstraintTemplate", YAML: raw})
	}
	return out, nil
}

// constraints renders one Constraint per rule, carrying the org's registry host
// as a parameter.
func constraints(rules []Rule, p Params) ([]Object, error) {
	var out []Object
	for _, r := range rules {
		if !carriedBy(r, Gatekeeper) {
			continue
		}
		c := constraint{
			APIVersion: "constraints.gatekeeper.sh/v1beta1",
			Kind:       gatekeeperKind(r.Name),
			Metadata:   objectMeta{Name: r.Name},
			Spec: constraintSpec{
				EnforcementAction: "deny",
				Match: constraintMatch{
					Kinds:              []constraintKind{{APIGroups: []string{""}, Kinds: []string{"Pod"}}},
					ExcludedNamespaces: ExemptNamespaces,
				},
				Parameters: constraintParams(r, p),
			},
		}
		raw, err := marshalYAML(c)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: r.Name, Kind: gatekeeperKind(r.Name), YAML: raw})
	}
	return out, nil
}

// GatekeeperObjects renders everything the Gatekeeper engine needs: one
// ConstraintTemplate per rule, then the Constraints that instantiate them.
func GatekeeperObjects(rules []Rule, p Params) ([]Object, error) {
	cts, err := constraintTemplates(rules, p)
	if err != nil {
		return nil, err
	}
	cs, err := constraints(rules, p)
	if err != nil {
		return nil, err
	}
	return append(cts, cs...), nil
}

// GatorSuite renders the offline gator suite for the Gatekeeper engine.
//
// The suite's expectations come from the grid, which is hand-written, so this
// compares the compiled rego against the reference expectations rather than
// against the Go implementation of the same rule. One test per rule, one case
// per grid workload.
func GatorSuite(rules []Rule, p Params) (Files, error) {
	files := Files{}
	cts, err := constraintTemplates(rules, p)
	if err != nil {
		return nil, err
	}
	cs, err := constraints(rules, p)
	if err != nil {
		return nil, err
	}
	if len(cts) == 0 {
		return nil, fmt.Errorf("no rule is carried by gatekeeper, so there is nothing to test")
	}
	byName := map[string]Object{}
	for _, o := range append(append([]Object{}, cts...), cs...) {
		byName[o.Kind+"/"+o.Name] = o
	}

	suite := gatorSuite{APIVersion: "test.gatekeeper.sh/v1alpha1", Kind: "Suite"}
	for _, r := range rules {
		if !carriedBy(r, Gatekeeper) {
			continue
		}
		ct, ok := byName["ConstraintTemplate/"+strings.ReplaceAll(r.Name, "-", "")]
		if !ok {
			return nil, fmt.Errorf("no constraint template rendered for %s", r.Name)
		}
		c, ok := byName[gatekeeperKind(r.Name)+"/"+r.Name]
		if !ok {
			return nil, fmt.Errorf("no constraint rendered for %s", r.Name)
		}
		ctPath := "templates/" + r.Name + ".yaml"
		cPath := "constraints/" + r.Name + ".yaml"
		files[ctPath] = ct.YAML
		files[cPath] = c.YAML

		test := gatorTest{Name: r.Name, Template: ctPath, Constraint: cPath}
		for _, grid := range Grid() {
			// The object is the same Pod the reference evaluates; only the
			// workload's own violations are asserted, so each rule's test is
			// scoped to the rule it compiles.
			podPath := "objects/" + r.Name + "/" + grid.Name + ".yaml"
			podYAML, err := marshalYAML(PodManifest(grid))
			if err != nil {
				return nil, err
			}
			files[podPath] = podYAML
			want := wantFor(r, grid)
			assertions := []gatorAssertion{}
			if len(want) == 0 {
				assertions = append(assertions, gatorAssertion{Violations: "no"})
			} else {
				assertions = append(assertions, gatorAssertion{Violations: len(want)})
				for _, w := range want {
					assertions = append(assertions, gatorAssertion{
						Violations: 1,
						Message:    regexp.QuoteMeta(w),
					})
				}
			}
			test.Cases = append(test.Cases, gatorCase{Name: grid.Name, Object: podPath, Assertions: assertions})
		}
		suite.Tests = append(suite.Tests, test)
	}
	raw, err := marshalYAML(suite)
	if err != nil {
		return nil, err
	}
	files["suite.yaml"] = raw
	return files, nil
}

// wantFor returns the violations a single rule must report for a grid case: the
// subset of the case's expectations that this rule produces.
func wantFor(r Rule, c Case) []string {
	var out []string
	for _, w := range c.Want {
		if strings.HasPrefix(w, r.Name+": ") {
			out = append(out, w)
		}
	}
	return out
}

// constraintParams is the constraint's parameters: the org values the rule
// reads, or nothing at all when the rule needs none.
func constraintParams(r Rule, p Params) map[string]any {
	if r.Param == "" {
		return nil
	}
	if r.Param == "registryHost" {
		return map[string]any{r.Param: p.RegistryHost}
	}
	return nil
}

func carriedBy(r Rule, e Engine) bool {
	for _, got := range r.Engines {
		if got == e {
			return true
		}
	}
	return false
}

// RuleNames lists the rules carried by an engine, in evaluation order.
func RuleNames(rules []Rule, e Engine) []string {
	var out []string
	for _, r := range rules {
		if carriedBy(r, e) {
			out = append(out, r.Name)
		}
	}
	sort.Strings(out)
	return out
}

// marshalYAML renders an object as YAML.
func marshalYAML(v any) ([]byte, error) {
	raw, err := yaml.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("render yaml: %w", err)
	}
	return raw, nil
}

// Object is one rendered Kubernetes object: the YAML a bed applies, plus the
// name and kind so a failure can say which object it was.
type Object struct {
	Name string
	Kind string
	YAML []byte
}

// Files is a set of files to write into a directory, keyed by relative path.
type Files map[string][]byte

// gator suite types: the shape gator verify expects.
type gatorSuite struct {
	APIVersion string      `yaml:"apiVersion"`
	Kind       string      `yaml:"kind"`
	Tests      []gatorTest `yaml:"tests"`
}

type gatorTest struct {
	Name       string      `yaml:"name"`
	Template   string      `yaml:"template"`
	Constraint string      `yaml:"constraint"`
	Cases      []gatorCase `yaml:"cases"`
}

type gatorCase struct {
	Name       string           `yaml:"name"`
	Object     string           `yaml:"object"`
	Assertions []gatorAssertion `yaml:"assertions"`
}

type gatorAssertion struct {
	Violations any    `yaml:"violations"`
	Message    string `yaml:"message,omitempty"`
}

// Gatekeeper object shapes. They are structs rather than maps so a typo is a
// compile error instead of an object Gatekeeper silently ignores.
type objectMeta struct {
	Name string `yaml:"name"`
}

type constraintTemplate struct {
	APIVersion string                 `yaml:"apiVersion"`
	Kind       string                 `yaml:"kind"`
	Metadata   objectMeta             `yaml:"metadata"`
	Spec       constraintTemplateSpec `yaml:"spec"`
}

type constraintTemplateSpec struct {
	CRD     ctCRD      `yaml:"crd"`
	Targets []ctTarget `yaml:"targets"`
}

type ctCRD struct {
	Spec ctCRDSpec `yaml:"spec"`
}

type ctCRDSpec struct {
	Names      ctNames      `yaml:"names"`
	Validation ctValidation `yaml:"validation"`
}

type ctNames struct {
	Kind string `yaml:"kind"`
}

type ctValidation struct {
	OpenAPIV3Schema map[string]any `yaml:"openAPIV3Schema"`
}

type ctTarget struct {
	Target string `yaml:"target"`
	Rego   string `yaml:"rego"`
}

type constraint struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   objectMeta     `yaml:"metadata"`
	Spec       constraintSpec `yaml:"spec"`
}

type constraintSpec struct {
	EnforcementAction string          `yaml:"enforcementAction"`
	Match             constraintMatch `yaml:"match"`
	Parameters        map[string]any  `yaml:"parameters,omitempty"`
}

type constraintMatch struct {
	Kinds              []constraintKind `yaml:"kinds"`
	ExcludedNamespaces []string         `yaml:"excludedNamespaces"`
}

type constraintKind struct {
	APIGroups []string `yaml:"apiGroups"`
	Kinds     []string `yaml:"kinds"`
}
