package policy

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// TestBackstopHandlerDeniesWhatTheGridDenies: the fail-closed webhook is the
// same rule set, evaluated in Go. It must agree with the grid for every case,
// because it is the last line when the main policy webhook fails open.
func TestBackstopHandlerDeniesWhatTheGridDenies(t *testing.T) {
	h := BackstopHandler{Rules: Rules(), Params: testParams()}
	for _, c := range Grid() {
		raw, err := json.Marshal(PodManifest(c))
		if err != nil {
			t.Fatalf("%s: marshal pod: %v", c.Name, err)
		}
		allowed, message := h.Decide(&admissionv1.AdmissionRequest{
			Kind:   metav1.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"},
			Object: runtime.RawExtension{Raw: raw},
		})
		if allowed != (len(c.Want) == 0) {
			t.Errorf("%s: backstop allowed=%v, the grid says admitted=%v", c.Name, allowed, len(c.Want) == 0)
		}
		if !allowed {
			// A denial must name the rule it is credited to, or the proof
			// cannot tell a rule denial from a broken webhook.
			for _, want := range c.Want {
				rule := RuleFor(want)
				if rule == "" {
					t.Fatalf("%s: grid expectation %q names no rule", c.Name, want)
				}
				if !Denied(message, rule) {
					t.Errorf("%s: denial %q does not name %s", c.Name, message, rule)
				}
			}
		}
	}
}

// TestBackstopFailsClosedOnWhatItCannotRead: an object the webhook cannot parse
// is not an object it can clear. Allowing it would make the backstop a
// pass-through exactly when it is least able to judge.
func TestBackstopFailsClosedOnWhatItCannotRead(t *testing.T) {
	h := BackstopHandler{Rules: Rules(), Params: testParams()}
	allowed, message := h.Decide(&admissionv1.AdmissionRequest{
		Kind:   metav1.GroupVersionKind{Kind: "Pod"},
		Object: runtime.RawExtension{Raw: []byte("{not json")},
	})
	if allowed {
		t.Error("backstop allowed an object it could not read")
	}
	if message == "" {
		t.Error("backstop denied without saying why")
	}
}

// TestBackstopAllowsADelete: a DELETE carries no object, and a policy that
// cannot see what is being removed must not block its removal.
func TestBackstopAllowsADelete(t *testing.T) {
	h := BackstopHandler{Rules: Rules(), Params: testParams()}
	if allowed, msg := h.Decide(&admissionv1.AdmissionRequest{Kind: metav1.GroupVersionKind{Kind: "Pod"}}); !allowed {
		t.Errorf("backstop refused a request with no object (a delete): %s", msg)
	}
}

// TestBackstopObjectsSatisfyRestrictedPodSecurity pins the profile the webhook's
// own pod must meet.
//
// Gatekeeper's chart labels the namespace it is installed into with the
// restricted Pod Security labels, so a backstop pod that omits these fields is
// refused by the API server and the bed never comes up - which is a five-minute
// round trip to discover in a cluster. A missing field is a unit-test failure
// instead.
func TestBackstopObjectsSatisfyRestrictedPodSecurity(t *testing.T) {
	objs, err := BackstopObjects(BackstopConfig{
		BedName:     "bed1",
		Namespace:   SystemNamespace,
		LabelDomain: "platform.acme.example",
		Image:       "careenage/backstop:bed1",
		Rules:       Rules(),
		Params:      testParams(),
		CertPEM:     []byte("cert"),
		KeyPEM:      []byte("key"),
		CAPEM:       []byte("ca"),
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(objs) != 4 {
		t.Fatalf("rendered %d objects, want 4 (secret, deployment, service, webhook)", len(objs))
	}
	var podSpec map[string]any
	var webhook map[string]any
	for _, o := range objs {
		var doc map[string]any
		if err := yaml.Unmarshal(o.YAML, &doc); err != nil {
			t.Fatalf("%s: rendered yaml does not parse: %v", o.Name, err)
		}
		switch o.Kind {
		case "Deployment":
			spec := doc["spec"].(map[string]any)
			tmpl := spec["template"].(map[string]any)
			podSpec = tmpl["spec"].(map[string]any)
		case "ValidatingWebhookConfiguration":
			webhooks := doc["webhooks"].([]any)
			webhook = webhooks[0].(map[string]any)
		}
	}
	if podSpec == nil || webhook == nil {
		t.Fatal("deployment or webhook config did not render")
	}
	podSC := podSpec["securityContext"].(map[string]any)
	if podSC["runAsNonRoot"] != true {
		t.Error("pod securityContext.runAsNonRoot is not true: the restricted profile refuses the pod")
	}
	if seccomp := podSC["seccompProfile"].(map[string]any)["type"]; seccomp != "RuntimeDefault" {
		t.Errorf("pod seccompProfile.type is %v, want RuntimeDefault", seccomp)
	}
	containers := podSpec["containers"].([]any)
	csc := containers[0].(map[string]any)["securityContext"].(map[string]any)
	if csc["allowPrivilegeEscalation"] != false {
		t.Error("container allowPrivilegeEscalation is not false")
	}
	drops := csc["capabilities"].(map[string]any)["drop"].([]any)
	if len(drops) != 1 || drops[0] != "ALL" {
		t.Errorf("container capabilities.drop is %v, want [ALL]", drops)
	}
	if csc["readOnlyRootFilesystem"] != true {
		t.Error("container readOnlyRootFilesystem is not true")
	}

	// The registration itself: fail closed, and never matching careenage's own
	// namespaces, or the webhook could refuse the pods that answer it.
	if webhook["failurePolicy"] != "Fail" {
		t.Errorf("webhook failurePolicy is %v, want Fail: this is the fail-closed backstop", webhook["failurePolicy"])
	}
	sel := webhook["namespaceSelector"].(map[string]any)["matchExpressions"].([]any)
	values := sel[0].(map[string]any)["values"].([]any)
	for _, exempt := range ExemptNamespaces {
		if !containsAny(values, exempt) {
			t.Errorf("webhook does not exempt %s, so the backstop could refuse the pods that serve it", exempt)
		}
	}
}

func containsAny(values []any, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// TestPodManifestCarriesOnlyWhatTheCaseSets: the testers reject an object with a
// status block, and a marshalled corev1.Pod carries every zero-valued field.
func TestPodManifestCarriesOnlyWhatTheCaseSets(t *testing.T) {
	for _, c := range Grid() {
		raw, err := yaml.Marshal(PodManifest(c))
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if _, ok := doc["status"]; ok {
			t.Errorf("%s: manifest carries a status block", c.Name)
		}
		spec := doc["spec"].(map[string]any)
		if _, ok := spec["containers"]; !ok {
			t.Errorf("%s: manifest has no containers", c.Name)
		}
		if _, ok := spec["dnsPolicy"]; ok {
			t.Errorf("%s: manifest carries a defaulted field (dnsPolicy) the case never set", c.Name)
		}
	}
}

// TestGridCoversThePodFieldsTheRulesRead guards the grid against silently losing
// coverage: if no case sets hostNetwork, the hardening rule's hostNetwork branch
// is untested everywhere.
func TestGridCoversThePodFieldsTheRulesRead(t *testing.T) {
	var hostNetwork, privileged, hostPath, initContainers, digest bool
	for _, c := range Grid() {
		w := WorkloadFromPod(c.Pod)
		if w.HostNetwork {
			hostNetwork = true
		}
		if len(w.InitContainers) > 0 {
			initContainers = true
		}
		for _, container := range w.Containers {
			if container.Privileged {
				privileged = true
			}
			if imagePinned(container.Image) && len(c.Want) == 0 {
				digest = true
			}
		}
		for _, v := range w.Volumes {
			if v.HostPath {
				hostPath = true
			}
		}
	}
	for name, seen := range map[string]bool{
		"hostNetwork": hostNetwork, "privileged container": privileged,
		"hostPath volume": hostPath, "init containers": initContainers, "a pinned image": digest,
	} {
		if !seen {
			t.Errorf("no grid case exercises %s", name)
		}
	}
}
