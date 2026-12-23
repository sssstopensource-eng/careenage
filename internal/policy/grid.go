package policy

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Case is one workload in the value grid, with the violations the rule set must
// report for it.
//
// The expectations are hand-written, not derived from Evaluate: a test whose
// expectations come from the code under test proves only that the code agrees
// with itself. Every engine is driven through this same grid, so a translation
// that disagrees with the reference fails on the boundary cases rather than
// passing on a single happy-path manifest.
type Case struct {
	// Name is the case name, used as the object name and in test output.
	Name string
	// Why is the boundary this case pins down.
	Why string
	// Pod is the workload, built as a typed Pod so it is the same object every
	// engine sees: the reference evaluator, the gator suite, the Kyverno policy
	// and the API server's own admission.
	Pod *corev1.Pod
	// Want is the exact set of violations the rules must report, as
	// "<rule>: <detail>" messages. Empty means the object must be admitted.
	Want []string
}

// Grid is the value grid for the shipped rule set. It covers both sides of every
// boundary the rules turn on, including the two that are easy to get wrong: an
// untagged image (which Kubernetes resolves to the mutable :latest) and a
// registry host that is a prefix of another host.
func Grid() []Case {
	host := "registry.acme.example"
	return []Case{
		{
			Name: "clean-pod",
			Why:  "the positive control: everything the rules require is present, including an init container and a digest-pinned image",
			Pod: withInit(
				pod("clean-pod",
					container("app", host+"/team/app:1.2.3"),
					container("sidecar", host+"/team/sidecar:v2")),
				container("setup", host+"/team/setup@sha256:5d4e8f6a7b8c9d0e1f2a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f80"),
			),
			Want: nil,
		},
		{
			Name: "image-from-public-registry",
			Why:  "an image from anywhere other than the org registry is refused, even when it is pinned",
			Pod: pod("image-from-public-registry",
				container("app", "docker.io/library/nginx:1.27.3")),
			Want: []string{msg(RuleImageProvenance, `container app image "docker.io/library/nginx:1.27.3" is not from `+host)},
		},
		{
			Name: "image-latest-tag",
			Why:  "an explicit :latest tag is mutable, so the same manifest can deploy different bytes tomorrow",
			Pod: pod("image-latest-tag",
				container("app", host+"/team/app:latest")),
			Want: []string{msg(RuleImageProvenance, `container app image "`+host+`/team/app:latest" is not pinned to an immutable tag or digest`)},
		},
		{
			Name: "image-untagged",
			Why:  "an image with no tag is NOT pinned: Kubernetes resolves it to :latest, so it is the same failure as an explicit tag",
			Pod: pod("image-untagged",
				container("app", host+"/team/app")),
			Want: []string{msg(RuleImageProvenance, `container app image "`+host+`/team/app" is not pinned to an immutable tag or digest`)},
		},
		{
			Name: "image-lookalike-host",
			Why:  "a host that merely starts with the org registry's name is a different registry, so the prefix must end at a path separator",
			Pod: pod("image-lookalike-host",
				container("app", host+".evil.example/team/app:1.0")),
			Want: []string{msg(RuleImageProvenance, `container app image "`+host+`.evil.example/team/app:1.0" is not from `+host)},
		},
		{
			Name: "image-digest-pinned",
			Why:  "a digest is the strongest pin and must be accepted",
			Pod: pod("image-digest-pinned",
				container("app", host+"/team/app@sha256:0000000000000000000000000000000000000000000000000000000000000000")),
			Want: nil,
		},
		{
			Name: "init-container-bad-image",
			Why:  "an init container is a container: a bad image there is a violation, not an oversight",
			Pod: withInit(
				pod("init-container-bad-image", container("app", host+"/team/app:1.0")),
				container("setup", "quay.io/someone/setup:2"),
			),
			Want: []string{msg(RuleImageProvenance, `container setup image "quay.io/someone/setup:2" is not from `+host)},
		},
		{
			Name: "privileged-container",
			Why:  "a privileged container can reach the node; the image rules must not be the only thing standing here",
			Pod: pod("privileged-container",
				privilegedContainer("app", host+"/team/app:1.0")),
			Want: []string{msg(RuleWorkloadHardening, "container app is privileged")},
		},
		{
			Name: "privileged-explicitly-false",
			Why:  "an explicit privileged: false is compliant; absence and false must both be accepted",
			Pod: pod("privileged-explicitly-false",
				containerWithSecurity("app", host+"/team/app:1.0", boolPtr(false))),
			Want: nil,
		},
		{
			Name: "host-network",
			Why:  "hostNetwork puts the pod on the node's network namespace",
			Pod: func() *corev1.Pod {
				p := pod("host-network", container("app", host+"/team/app:1.0"))
				p.Spec.HostNetwork = true
				return p
			}(),
			Want: []string{msg(RuleWorkloadHardening, "pod uses hostNetwork")},
		},
		{
			Name: "hostpath-volume",
			Why:  "a hostPath volume reaches the node's filesystem",
			Pod: func() *corev1.Pod {
				p := pod("hostpath-volume", container("app", host+"/team/app:1.0"))
				p.Spec.Volumes = []corev1.Volume{{
					Name:         "nodedata",
					VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/var/lib/nodedata"}},
				}}
				return p
			}(),
			Want: []string{msg(RuleWorkloadHardening, "volume nodedata uses hostPath")},
		},
		{
			Name: "empty-dir-volume",
			Why:  "an ordinary volume must not be mistaken for a hostPath one",
			Pod: func() *corev1.Pod {
				p := pod("empty-dir-volume", container("app", host+"/team/app:1.0"))
				p.Spec.Volumes = []corev1.Volume{{
					Name:         "scratch",
					VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
				}}
				return p
			}(),
			Want: nil,
		},
		{
			Name: "every-rule-violated",
			Why:  "the stress case: four violations in one object, so an engine that reports only the first is caught",
			Pod: func() *corev1.Pod {
				p := pod("every-rule-violated",
					privilegedContainer("app", "docker.io/library/busybox:latest"),
					container("sidecar", host+"/team/sidecar"))
				p.Spec.HostNetwork = true
				p.Spec.Volumes = []corev1.Volume{{
					Name:         "nodedata",
					VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}},
				}}
				return p
			}(),
			Want: []string{
				msg(RuleImageProvenance, `container app image "docker.io/library/busybox:latest" is not from `+host),
				msg(RuleImageProvenance, `container sidecar image "`+host+`/team/sidecar" is not pinned to an immutable tag or digest`),
				msg(RuleWorkloadHardening, "container app is privileged"),
				msg(RuleWorkloadHardening, "pod uses hostNetwork"),
				msg(RuleWorkloadHardening, "volume nodedata uses hostPath"),
			},
		},
	}
}

// msg renders a violation message the same way Violation.Message does, so a grid
// expectation and an engine's message can be compared directly.
func msg(rule, detail string) string { return Violation{Rule: rule, Detail: detail}.Message() }

// PodManifest renders a grid case's workload as the minimal Pod manifest every
// engine sees: only the fields the case sets.
//
// It is derived from the typed Pod, not hand-written per engine, so the
// reference evaluator, the rego, the CEL and the API server all receive the same
// object. A marshalled corev1.Pod would carry every zero-valued field, including
// a status block, which the testers reject.
func PodManifest(c Case) map[string]any {
	pod := c.Pod
	meta := map[string]any{"name": pod.Name}
	spec := map[string]any{}
	spec["containers"] = containerManifests(pod.Spec.Containers)
	if len(pod.Spec.InitContainers) > 0 {
		spec["initContainers"] = containerManifests(pod.Spec.InitContainers)
	}
	if pod.Spec.HostNetwork {
		spec["hostNetwork"] = true
	}
	if len(pod.Spec.Volumes) > 0 {
		var vols []any
		for _, v := range pod.Spec.Volumes {
			vol := map[string]any{"name": v.Name}
			if v.HostPath != nil {
				vol["hostPath"] = map[string]any{"path": v.HostPath.Path}
			} else if v.EmptyDir != nil {
				vol["emptyDir"] = map[string]any{}
			}
			vols = append(vols, vol)
		}
		spec["volumes"] = vols
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   meta,
		"spec":       spec,
	}
}

func containerManifests(containers []corev1.Container) []any {
	out := make([]any, 0, len(containers))
	for _, c := range containers {
		m := map[string]any{"name": c.Name, "image": c.Image}
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil {
			m["securityContext"] = map[string]any{"privileged": *c.SecurityContext.Privileged}
		}
		out = append(out, m)
	}
	return out
}

// pod builds a Pod with the containers given, in a namespace the policy tests
// own. The namespace is set by the caller when the object is applied; it is left
// empty here so the grid stays a pure description of the workload.
func pod(name string, containers ...corev1.Container) *corev1.Pod {
	return &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.PodSpec{Containers: containers},
	}
}

func container(name, image string) corev1.Container {
	return corev1.Container{Name: name, Image: image}
}

func privilegedContainer(name, image string) corev1.Container {
	return containerWithSecurity(name, image, boolPtr(true))
}

func containerWithSecurity(name, image string, privileged *bool) corev1.Container {
	return corev1.Container{
		Name:            name,
		Image:           image,
		SecurityContext: &corev1.SecurityContext{Privileged: privileged},
	}
}

// withInit moves containers into the pod's init list, so a grid case can declare
// an init container next to the ordinary ones and still produce a Pod whose spec
// separates them.
func withInit(p *corev1.Pod, init ...corev1.Container) *corev1.Pod {
	p.Spec.InitContainers = init
	return p
}

func boolPtr(b bool) *bool { return &b }

// String renders a case for logs.
func (c Case) String() string {
	return fmt.Sprintf("%s: %s", c.Name, c.Why)
}
