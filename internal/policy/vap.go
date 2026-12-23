package policy

import (
	"fmt"
	"strings"
)

// workloadHardeningCEL is the ValidatingAdmissionPolicy expression for the
// hardening rule.
//
// Two details are load-bearing:
//
//   - A validation expression DENIES when it evaluates to false, so the
//     expression is written as "the object is compliant".
//   - `has()` is only legal on an OPTIONAL field. A guard on a field the API
//     server always defaults (or that the schema marks required) is a CEL type
//     error, and under failurePolicy: Fail a type error denies everything. The
//     in-cluster proof therefore reads status.typeChecking.expressionWarnings and
//     requires it to be empty; a clean apply is not evidence.
const workloadHardeningCEL = `object == null || (
  (!has(object.spec.hostNetwork) || object.spec.hostNetwork == false) &&
  (!has(object.spec.volumes) || object.spec.volumes.all(v, !has(v.hostPath))) &&
  object.spec.containers.all(c,
    !has(c.securityContext) || !has(c.securityContext.privileged) || c.securityContext.privileged == false) &&
  (!has(object.spec.initContainers) || object.spec.initContainers.all(c,
    !has(c.securityContext) || !has(c.securityContext.privileged) || c.securityContext.privileged == false))
)`

// workloadHardeningMessage is the deny message, naming the rule so a denial can
// be credited to the rule that produced it.
const workloadHardeningMessage = RuleWorkloadHardening + ": no privileged container, no hostNetwork, no hostPath volume"

// workloadHardeningVAP renders the hardening rule as a ValidatingAdmissionPolicy
// validation.
func workloadHardeningVAP(_ Params) CELPolicy {
	return CELPolicy{Expression: workloadHardeningCEL, Message: workloadHardeningMessage}
}

// VAPObjects renders one ValidatingAdmissionPolicy and its Binding per rule the
// VAP carries.
//
// The VAP is the strongest layer: it runs inside the API server, so there is no
// webhook to be unavailable and it cannot fail open. It is deliberately scoped to
// the rules that are pure object-shape invariants, because a rule that needs an
// org value would have to take it from a parameter object with its own failure
// mode.
func VAPObjects(rules []Rule, p Params) ([]Object, error) {
	var out []Object
	for _, r := range rules {
		if !carriedBy(r, VAP) {
			continue
		}
		if r.VAP == nil {
			return nil, fmt.Errorf("rule %s is carried by vap but has no translation", r.Name)
		}
		cel := r.VAP(p)
		if cel.Expression == "" || cel.Message == "" {
			return nil, fmt.Errorf("rule %s has an incomplete vap translation", r.Name)
		}
		policy := vapPolicy{
			APIVersion: "admissionregistration.k8s.io/v1",
			Kind:       "ValidatingAdmissionPolicy",
			Metadata:   objectMeta{Name: r.Name},
			Spec: vapPolicySpec{
				FailurePolicy:    "Fail",
				MatchConstraints: matchConstraints{ResourceRules: []resourceRule{podResourceRule()}},
				Validations:      []celValidation{{Expression: cel.Expression, Message: cel.Message, Reason: "Invalid"}},
			},
		}
		raw, err := marshalYAML(policy)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: r.Name, Kind: "ValidatingAdmissionPolicy", YAML: raw})

		binding := vapBinding{
			APIVersion: "admissionregistration.k8s.io/v1",
			Kind:       "ValidatingAdmissionPolicyBinding",
			Metadata:   objectMeta{Name: r.Name},
			Spec: vapBindingSpec{
				PolicyName:        r.Name,
				ValidationActions: []string{"Deny"},
				MatchResources: vapMatchResources{
					NamespaceSelector: &vapNamespaceSelector{
						MatchExpressions: []vapMatchExpression{{
							Key:      "kubernetes.io/metadata.name",
							Operator: "NotIn",
							Values:   SystemNamespaces,
						}},
					},
				},
			},
		}
		raw, err = marshalYAML(binding)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: r.Name, Kind: "ValidatingAdmissionPolicyBinding", YAML: raw})
	}
	return out, nil
}

// VAPExpression returns a rule's CEL expression, so the in-cluster proof can
// report what it drove through the API server.
func VAPExpression(r Rule, p Params) (string, error) {
	if r.VAP == nil {
		return "", fmt.Errorf("rule %s is not carried by vap", r.Name)
	}
	return strings.TrimSpace(r.VAP(p).Expression), nil
}

// ValidatingAdmissionPolicy shapes. The match and validation shapes are shared
// with the Kyverno ValidatingPolicy, which mirrors them by design.
type vapPolicy struct {
	APIVersion string        `yaml:"apiVersion"`
	Kind       string        `yaml:"kind"`
	Metadata   objectMeta    `yaml:"metadata"`
	Spec       vapPolicySpec `yaml:"spec"`
}

type vapPolicySpec struct {
	FailurePolicy    string           `yaml:"failurePolicy"`
	MatchConstraints matchConstraints `yaml:"matchConstraints"`
	Validations      []celValidation  `yaml:"validations"`
}

type matchConstraints struct {
	ResourceRules []resourceRule `yaml:"resourceRules"`
}

type resourceRule struct {
	APIGroups   []string `yaml:"apiGroups"`
	APIVersions []string `yaml:"apiVersions"`
	Operations  []string `yaml:"operations"`
	Resources   []string `yaml:"resources"`
	Scope       string   `yaml:"scope"`
}

type celValidation struct {
	Expression string `yaml:"expression"`
	Message    string `yaml:"message"`
	Reason     string `yaml:"reason,omitempty"`
}

type vapBinding struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   objectMeta     `yaml:"metadata"`
	Spec       vapBindingSpec `yaml:"spec"`
}

type vapBindingSpec struct {
	PolicyName        string            `yaml:"policyName"`
	ValidationActions []string          `yaml:"validationActions"`
	MatchResources    vapMatchResources `yaml:"matchResources"`
}

type vapMatchResources struct {
	NamespaceSelector *vapNamespaceSelector `yaml:"namespaceSelector,omitempty"`
}

type vapNamespaceSelector struct {
	MatchExpressions []vapMatchExpression `yaml:"matchExpressions"`
}

type vapMatchExpression struct {
	Key      string   `yaml:"key"`
	Operator string   `yaml:"operator"`
	Values   []string `yaml:"values"`
}
