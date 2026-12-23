// Package policy is the bed's admission-policy layer: one rule set, expressed
// once, compiled to each enforcement engine the bed declares, and proven with
// positive and negative cases.
//
// The rule set lives in the core because beds are data: a bed declares which
// rules and which engines it wants, never what the rules say. A rule's
// org-specific parameters come from the org config, so no org value appears in
// this source.
//
// Three things keep the translations honest:
//
//   - A reference evaluator (this file) is the rule written once in Go. It is
//     what the fail-closed backstop runs, and it is what the grid's hand-written
//     expectations are checked against.
//   - The grid (Grid) is a value grid of workloads with hand-written expected
//     violations, covering the boundaries each rule turns on. Every engine is
//     driven through the same grid, so a translation that disagrees with the
//     reference fails rather than passing on a single happy-path manifest.
//   - The offline testers (gator for the rego, the Kyverno CLI for the Kyverno
//     policy) assert the grid's expectations against the compiled artifact, and
//     the in-cluster proof drives the same grid through the API server.
package policy

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Engine is one place a rule is enforced.
type Engine string

const (
	// VAP is a ValidatingAdmissionPolicy. It runs inside the API server, so it
	// cannot fail open, and it is the strongest layer for the invariants CEL
	// expresses without out-of-band data.
	VAP Engine = "vap"
	// Gatekeeper is the main policy webhook, the policy-as-data engine. Its
	// validating webhook fails open by default (failurePolicy: Ignore), which is
	// exactly the misconfiguration the backstop exists to cover.
	Gatekeeper Engine = "gatekeeper"
	// Backstop is careenage's own webhook, registered with failurePolicy: Fail:
	// it denies when it cannot decide, so a rule cannot be lost to a fail-open
	// webhook.
	Backstop Engine = "backstop"
)

// Engines is the set of engines a bed can install.
var Engines = []Engine{VAP, Gatekeeper, Backstop}

// ValidEngine reports whether name is an engine this version can install.
func ValidEngine(name string) bool {
	for _, e := range Engines {
		if string(e) == name {
			return true
		}
	}
	return false
}

// Params are the org-specific values a rule needs. They are resolved from the
// org config, so a rule never hard-codes an adopter's registry host.
type Params struct {
	// RegistryHost is the registry every workload image must come from.
	RegistryHost string
}

// Workload is the part of a Pod the rules look at. It is the one vocabulary the
// rules share, which is what lets the same value grid be driven through the
// reference evaluator, the compiled rego, the Kyverno policy and the API
// server's own CEL.
type Workload struct {
	Namespace      string
	Containers     []Container
	InitContainers []Container
	HostNetwork    bool
	Volumes        []Volume
}

// Container is one container's rule-relevant fields.
type Container struct {
	Name       string
	Image      string
	Privileged bool
}

// Volume is one volume's rule-relevant fields.
type Volume struct {
	Name     string
	HostPath bool
}

// Violation is one rule failure. Message() is the text an engine emits, so a
// denial can be attributed to the rule that produced it rather than merely
// observed.
type Violation struct {
	Rule   string
	Detail string
}

// Message is the violation as an engine reports it.
func (v Violation) Message() string { return v.Rule + ": " + v.Detail }

// Rule names. They are the prefix of every message an engine emits, so a denial
// can be credited to a specific rule.
const (
	RuleImageProvenance   = "careenage-image-provenance"
	RuleWorkloadHardening = "careenage-workload-hardening"
)

// CELPolicy is one CEL validation: the expression that must hold for an object to
// be admitted, and the message an engine reports when it does not.
//
// A validation expression DENIES when it evaluates to false, so every expression
// here is written as "the object is compliant".
type CELPolicy struct {
	Expression string
	Message    string
}

// Rule is one admission rule, compiled for every engine that can enforce it.
type Rule struct {
	// Name prefixes every violation message this rule produces.
	Name string
	// Description is what the rule requires, in one line.
	Description string
	// Engines are the enforcement points that carry this rule in a bed.
	//
	// The split is deliberate: a rule whose parameters are org data (the
	// registry host) is enforced by the webhook engines, which carry parameters
	// as policy data. A rule that is a pure object-shape invariant is also
	// enforced by the in-process VAP, which cannot fail open.
	Engines []Engine
	// Evaluate is the reference implementation.
	Evaluate func(p Params, w Workload) []Violation
	// Param is the name of the org-config parameter this rule reads, empty when
	// it reads none. It is how a rule that depends on an adopter's values stays
	// parameterised instead of hard-coding them.
	Param string
	// Rego is the ConstraintTemplate body for the Gatekeeper constraint.
	Rego string
	// Kyverno renders the rule as a Kyverno ValidatingPolicy validation, nil
	// when Kyverno does not carry the rule.
	Kyverno func(p Params) CELPolicy
	// VAP renders the rule as a ValidatingAdmissionPolicy validation, nil when
	// the VAP does not carry the rule.
	VAP func(p Params) CELPolicy
}

// Rules is the rule set this version ships, in evaluation order.
func Rules() []Rule {
	return []Rule{imageProvenanceRule(), workloadHardeningRule()}
}

// RuleByName returns one rule, or an error naming the rules that exist.
func RuleByName(name string) (Rule, error) {
	for _, r := range Rules() {
		if r.Name == name {
			return r, nil
		}
	}
	names := make([]string, 0, len(Rules()))
	for _, r := range Rules() {
		names = append(names, r.Name)
	}
	return Rule{}, fmt.Errorf("unknown rule %q (this version ships %s)", name, strings.Join(names, ", "))
}

// Evaluate applies every rule in the set to a workload and returns the
// violations, sorted so a caller can compare verdicts without depending on
// evaluation order.
func Evaluate(rules []Rule, p Params, w Workload) []Violation {
	var out []Violation
	for _, r := range rules {
		out = append(out, r.Evaluate(p, w)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		return out[i].Detail < out[j].Detail
	})
	return out
}

// Admitted reports whether a workload passes every rule.
func Admitted(rules []Rule, p Params, w Workload) bool {
	return len(Evaluate(rules, p, w)) == 0
}

// WorkloadFromPod projects a Pod onto the fields the rules read.
func WorkloadFromPod(pod *corev1.Pod) Workload {
	w := Workload{Namespace: pod.Namespace, HostNetwork: pod.Spec.HostNetwork}
	for _, c := range pod.Spec.Containers {
		w.Containers = append(w.Containers, containerOf(c))
	}
	for _, c := range pod.Spec.InitContainers {
		w.InitContainers = append(w.InitContainers, containerOf(c))
	}
	for _, v := range pod.Spec.Volumes {
		w.Volumes = append(w.Volumes, Volume{Name: v.Name, HostPath: v.HostPath != nil})
	}
	return w
}

func containerOf(c corev1.Container) Container {
	out := Container{Name: c.Name, Image: c.Image}
	if c.SecurityContext != nil && c.SecurityContext.Privileged != nil {
		out.Privileged = *c.SecurityContext.Privileged
	}
	return out
}

// allContainers returns every container a rule must look at, in a stable order.
func allContainers(w Workload) []Container {
	return append(append([]Container{}, w.Containers...), w.InitContainers...)
}

// imageProvenanceRule requires every container image to come from the org's
// registry host and to be pinned.
//
// Why not the VAP: the rule needs the registry host as a parameter. The webhook
// engines carry parameters as policy data (a Gatekeeper constraint parameter,
// the backstop's own config), while a VAP parameter is a separate object with
// its own failure mode.
func imageProvenanceRule() Rule {
	return Rule{
		Name:        RuleImageProvenance,
		Description: "every container image comes from the org registry and is pinned to an immutable tag or digest",
		Engines:     []Engine{Gatekeeper, Backstop},
		Evaluate: func(p Params, w Workload) []Violation {
			var out []Violation
			for _, c := range allContainers(w) {
				if !strings.HasPrefix(c.Image, p.RegistryHost+"/") {
					out = append(out, Violation{Rule: RuleImageProvenance, Detail: fmt.Sprintf(
						"container %s image %q is not from %s", c.Name, c.Image, p.RegistryHost)})
					continue
				}
				if !imagePinned(c.Image) {
					out = append(out, Violation{Rule: RuleImageProvenance, Detail: fmt.Sprintf(
						"container %s image %q is not pinned to an immutable tag or digest", c.Name, c.Image)})
				}
			}
			return out
		},
		Rego:    imageProvenanceRego,
		Kyverno: imageProvenanceKyverno,
		Param:   "registryHost",
	}
}

// workloadHardeningRule requires no privileged container, no host network and no
// hostPath volume: the invariants that decide whether a workload can reach past
// its own namespace and onto the node.
func workloadHardeningRule() Rule {
	return Rule{
		Name:        RuleWorkloadHardening,
		Description: "no privileged container, no host network, no hostPath volume",
		Engines:     []Engine{VAP, Gatekeeper, Backstop},
		Evaluate: func(_ Params, w Workload) []Violation {
			var out []Violation
			for _, c := range allContainers(w) {
				if c.Privileged {
					out = append(out, Violation{Rule: RuleWorkloadHardening, Detail: fmt.Sprintf(
						"container %s is privileged", c.Name)})
				}
			}
			if w.HostNetwork {
				out = append(out, Violation{Rule: RuleWorkloadHardening, Detail: "pod uses hostNetwork"})
			}
			for _, v := range w.Volumes {
				if v.HostPath {
					out = append(out, Violation{Rule: RuleWorkloadHardening, Detail: fmt.Sprintf(
						"volume %s uses hostPath", v.Name)})
				}
			}
			return out
		},
		Rego:    workloadHardeningRego,
		Kyverno: workloadHardeningKyverno,
		VAP:     workloadHardeningVAP,
	}
}

// imagePinned reports whether an image is pinned: it carries a digest, or an
// explicit tag that is not "latest".
//
// An image with no tag is NOT pinned: Kubernetes resolves it to :latest, which
// is mutable, so an untagged image is the same failure as an explicit :latest.
// The tag is what follows the last colon after the last slash, so a registry
// port (registry:5000/app) is not mistaken for a tag.
func imagePinned(image string) bool {
	if strings.Contains(image, "@sha256:") {
		return true
	}
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon <= slash {
		return false
	}
	tag := image[colon+1:]
	return tag != "" && tag != "latest"
}
