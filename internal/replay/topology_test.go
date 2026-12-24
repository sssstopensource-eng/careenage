package replay

import (
	"strings"
	"testing"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/substrate"
)

func nodesJSON(nodes ...struct{ Name, Zone, Type string }) []byte {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i, n := range nodes {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"metadata":{"name":"` + n.Name + `","labels":{"` + substrate.LabelZone + `":"` + n.Zone + `"`)
		if n.Type != "" {
			b.WriteString(`,"` + substrate.LabelNodeType + `":"` + n.Type + `"`)
		}
		b.WriteString(`}}}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func podsJSON(pods ...struct{ Node, Phase string }) []byte {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i, p := range pods {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"spec":{"nodeName":"` + p.Node + `"},"status":{"phase":"` + p.Phase + `"}}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

type node struct{ Name, Zone, Type string }
type pod struct{ Node, Phase string }

func cfgTo(n int) topologyConfig {
	return topologyConfig{Workload: topologyWorkload{Name: "app", Image: "registry.k8s.io/pause:3.9"}, ReplicasTo: n}
}

// Three pods, one per zone, one on a simulated node: the rollout proves the
// topology took a real workload.
func TestJudgeSpreadPassesWithSimulatedNode(t *testing.T) {
	nodes := nodesJSON(
		node{Name: "w1", Zone: "a"}, node{Name: "w2", Zone: "b"},
		node{Name: "k1", Zone: "c", Type: substrate.LabelNodeTypeValue},
	)
	pods := podsJSON(pod{"w1", "Running"}, pod{"w2", "Running"}, pod{"k1", "Running"})
	if err := judgeSpread(Env{}, cfgTo(3), pods, nodes); err != nil {
		t.Fatalf("a spread rollout on a simulated node must pass: %v", err)
	}
}

// One pod per zone, but none on a simulated node: the declared simulated
// topology took no workload, so the check must fail.
func TestJudgeSpreadFailsWithoutSimulatedNode(t *testing.T) {
	nodes := nodesJSON(node{Name: "w1", Zone: "a"}, node{Name: "w2", Zone: "b"}, node{Name: "w3", Zone: "c"})
	pods := podsJSON(pod{"w1", "Running"}, pod{"w2", "Running"}, pod{"w3", "Running"})
	if err := judgeSpread(Env{}, cfgTo(3), pods, nodes); err == nil {
		t.Fatal("a rollout that never reached a simulated node must fail")
	}
}

// The rollout could only place two of three replicas, so the third pod is stuck:
// the spread is short, which is exactly what "no topology" looks like.
func TestJudgeSpreadFailsWhenShort(t *testing.T) {
	nodes := nodesJSON(node{Name: "w1", Zone: "a"}, node{Name: "w2", Zone: "b"})
	pods := podsJSON(pod{"w1", "Running"}, pod{"w2", "Running"}, pod{"", "Pending"})
	if err := judgeSpread(Env{}, cfgTo(3), pods, nodes); err == nil {
		t.Fatal("a rollout that only reached 2 zones must fail")
	}
}

// Two pods in the same zone is not a spread, even with the right replica count.
func TestJudgeSpreadFailsOnDuplicateZone(t *testing.T) {
	nodes := nodesJSON(
		node{Name: "w1", Zone: "a"}, node{Name: "w2", Zone: "a"},
		node{Name: "k1", Zone: "c", Type: substrate.LabelNodeTypeValue},
	)
	pods := podsJSON(pod{"w1", "Running"}, pod{"w2", "Running"}, pod{"k1", "Running"})
	if err := judgeSpread(Env{}, cfgTo(3), pods, nodes); err == nil {
		t.Fatal("two pods in one zone must fail the spread check")
	}
}

// A surplus Pending pod (e.g. a rolling update's extra replica) must not be
// mistaken for a pod placed on a zoneless node.
func TestJudgeSpreadIgnoresPendingPods(t *testing.T) {
	nodes := nodesJSON(
		node{Name: "w1", Zone: "a"}, node{Name: "w2", Zone: "b"},
		node{Name: "k1", Zone: "c", Type: substrate.LabelNodeTypeValue},
	)
	pods := podsJSON(pod{"w1", "Running"}, pod{"w2", "Running"}, pod{"k1", "Running"}, pod{"", "Pending"})
	if err := judgeSpread(Env{}, cfgTo(3), pods, nodes); err != nil {
		t.Fatalf("a surplus Pending pod must not fail the spread check: %v", err)
	}
}

// No running pod at all is RUN INVALID (exit 2), never a pass.
func TestJudgeSpreadInvalidWhenNoPods(t *testing.T) {
	nodes := nodesJSON(node{Name: "w1", Zone: "a"})
	pods := podsJSON(pod{"w1", "Pending"})
	err := judgeSpread(Env{}, cfgTo(1), pods, nodes)
	if err == nil {
		t.Fatal("no running pod must not pass")
	}
	if got := exitcode.CodeOf(err); got != exitcode.Baseline {
		t.Fatalf("exit code = %v, want Baseline(2) RUN INVALID: %v", got, err)
	}
}

// The rendered rollout needs no topology declared in it: it spreads on the zone
// label, and the replica count is what it is applied with.
func TestRenderDeployment(t *testing.T) {
	raw, err := renderDeployment(topologyWorkload{Name: "app", Image: "img"}, 3, "work", 3)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"replicas: 3", "topology.kubernetes.io/zone", "whenUnsatisfiable: DoNotSchedule",
		"minDomains: 3", "name: app", "namespace: work", "image: img",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered deployment is missing %q:\n%s", want, got)
		}
	}
}
