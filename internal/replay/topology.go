package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// Topology is the topology replay: a rollout that DEPENDS on the cluster's node
// topology - a Deployment spread one pod per zone, which only completes when the
// bed reproduces the declared zones. It is the check milestone 6 exists to
// prove: it passes only WITH the simulated (KWOK) topology and fails without it.
//
// It reuses the replay harness rather than adding a second one: the same hooks
// (baseline at the from-ref, apply to the to-ref, assertions), the same probes
// through the apply, the same RUN INVALID for a run that saw nothing. The
// topology it depends on is not declared here - it is read from the LIVE cluster,
// so the check answers to the system under test, not to a value it was handed.
type Topology struct{}

// Name implements Plugin.
func (Topology) Name() string { return "topology" }

// TopologyConfigPath is where a ref declares its topology rollout. It is read
// from each ref's materialised tree.
const TopologyConfigPath = "replay/topology.yaml"

// topologyConfig is the replay's declaration, read from the infra repo at each
// ref.
type topologyConfig struct {
	// Workload describes the Deployment the rollout manages.
	Workload topologyWorkload `yaml:"workload"`
	// Zones is how many eligible zones the rollout REQUIRES (minDomains). It is
	// a fixed part of the pod template, not derived from the replica count, so
	// a scale-up reuses the same ReplicaSet: the rollout is a scale, not a
	// template change, and its completion depends only on the topology.
	Zones int `yaml:"zones"`
	// ReplicasFrom is the replica count at the from-ref (the baseline).
	ReplicasFrom int `yaml:"replicasFrom"`
	// ReplicasTo is the replica count at the to-ref. With Zones equal to it, the
	// rollout spreads one pod per zone and completes only if the cluster has
	// that many zones.
	ReplicasTo int `yaml:"replicasTo"`
}

type topologyWorkload struct {
	// Name is the Deployment name.
	Name string `yaml:"name"`
	// Image is the container image. It is never pulled on a simulated node.
	Image string `yaml:"image"`
}

// Baseline implements Plugin: apply the from-ref rollout.
func (Topology) Baseline(ctx context.Context, env Env) error {
	cfg, err := loadTopologyConfig(env.FromDir)
	if err != nil {
		return fmt.Errorf("baseline config: %w", err)
	}
	return applyTopology(ctx, env, cfg, cfg.ReplicasFrom)
}

// Apply implements Plugin: scale the rollout to the to-ref over the same state.
func (Topology) Apply(ctx context.Context, env Env) error {
	cfg, err := loadTopologyConfig(env.ToDir)
	if err != nil {
		return fmt.Errorf("apply config: %w", err)
	}
	return applyTopology(ctx, env, cfg, cfg.ReplicasTo)
}

// Assertions implements Plugin: the rollout must have completed, spread one pod
// per zone, with at least one pod on a simulated node. This is where the
// topology is read from the cluster and judged.
func (Topology) Assertions(ctx context.Context, env Env) error {
	cfg, err := loadTopologyConfig(env.ToDir)
	if err != nil {
		return err
	}
	if env.Guard == nil {
		return fmt.Errorf("no guarded path for the topology check")
	}
	if err := waitRollout(ctx, env, cfg, 2*time.Minute); err != nil {
		return err
	}
	return checkSpread(ctx, env, cfg)
}

// applyTopology renders and applies the rollout Deployment at the given replica
// count. It is idempotent, so baseline and apply are the same call with a
// different count.
func applyTopology(ctx context.Context, env Env, cfg topologyConfig, replicas int) error {
	if env.Guard == nil {
		return fmt.Errorf("no guarded path to apply the rollout")
	}
	if cfg.Workload.Name == "" || cfg.Workload.Image == "" {
		return exitcode.Refusedf("topology config needs a workload name and image")
	}
	if cfg.Zones < 1 {
		return exitcode.Refusedf("topology config declares %d zones", cfg.Zones)
	}
	if replicas < 1 {
		return exitcode.Refusedf("topology config declares %d replicas", replicas)
	}
	manifest, err := renderDeployment(cfg.Workload, cfg.Zones, env.Namespace, replicas)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "careenage-topology-*.yaml")
	if err != nil {
		return fmt.Errorf("write rollout manifest: %w", err)
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(manifest); err != nil {
		f.Close()
		return fmt.Errorf("write rollout manifest: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write rollout manifest: %w", err)
	}
	env.logf("  apply rollout %s (replicas=%d)", cfg.Workload.Name, replicas)
	if _, err := env.Guard.Kubectl(ctx, "apply", "-n", env.Namespace, "-f", f.Name()); err != nil {
		return err
	}
	return nil
}

// deploymentTmpl spreads the workload one pod per zone with DoNotSchedule, so
// the rollout CANNOT complete unless the cluster has enough zones - this is what
// makes the check depend on the topology. It also requires a zone label, so an
// unzoned control plane is never counted as a zone.
const deploymentTmpl = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .Name }}
  namespace: {{ .Namespace }}
spec:
  replicas: {{ .Replicas }}
  selector:
    matchLabels:
      app: {{ .Name }}
  template:
    metadata:
      labels:
        app: {{ .Name }}
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions:
                  - key: {{ .ZoneLabel }}
                    operator: Exists
      topologySpreadConstraints:
        - maxSkew: 1
          topologyKey: {{ .ZoneLabel }}
          # minDomains is what makes the check depend on the topology: with
          # fewer eligible zones than the replica count, the global minimum is
          # treated as 0 and no zone may hold more than maxSkew pods - so the
          # last replica cannot be placed and the rollout never completes.
          minDomains: {{ .Zones }}
          whenUnsatisfiable: DoNotSchedule
          labelSelector:
            matchLabels:
              app: {{ .Name }}
      containers:
        - name: app
          image: {{ .Image }}
`

func renderDeployment(w topologyWorkload, zones int, namespace string, replicas int) ([]byte, error) {
	tmpl, err := template.New("deployment").Parse(deploymentTmpl)
	if err != nil {
		return nil, fmt.Errorf("parse deployment template: %w", err)
	}
	data := struct {
		Name      string
		Namespace string
		Image     string
		Replicas  int
		Zones     int
		ZoneLabel string
	}{w.Name, namespace, w.Image, replicas, zones, substrate.LabelZone}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("render deployment: %w", err)
	}
	return buf.Bytes(), nil
}

// waitRollout polls, bounded, until the Deployment reports the desired replica
// count ready. A rollout that never completes is the failure this check exists
// to catch (a pod stuck Pending because there is no zone to spread to).
func waitRollout(ctx context.Context, env Env, cfg topologyConfig, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last string
	for {
		ready, err := deploymentReady(ctx, env, cfg)
		if err != nil {
			return err
		}
		if ready == cfg.ReplicasTo {
			return nil
		}
		last = fmt.Sprintf("%d/%d replicas ready", ready, cfg.ReplicasTo)
		select {
		case <-ctx.Done():
			return fmt.Errorf("rollout %s did not complete within %s (%s): the cluster does not have the topology it needs",
				cfg.Workload.Name, timeout, last)
		case <-time.After(3 * time.Second):
		}
	}
}

func deploymentReady(ctx context.Context, env Env, cfg topologyConfig) (int, error) {
	out, err := env.Guard.Kubectl(ctx, "get", "deploy", cfg.Workload.Name,
		"-n", env.Namespace, "-o", "json")
	if err != nil {
		return 0, fmt.Errorf("read rollout %s: %w", cfg.Workload.Name, err)
	}
	var dep struct {
		Status struct {
			ReadyReplicas int `json:"readyReplicas"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &dep); err != nil {
		return 0, fmt.Errorf("parse rollout: %w", err)
	}
	return dep.Status.ReadyReplicas, nil
}

// checkSpread reads the running pods and the nodes they landed on and judges
// them with judgeSpread. Reading the system under test, not predicting it: the
// zones come from the live node labels, and the verdict from the live pod
// placement.
func checkSpread(ctx context.Context, env Env, cfg topologyConfig) error {
	podsOut, err := env.Guard.Kubectl(ctx, "get", "pods", "-n", env.Namespace,
		"-l", "app="+cfg.Workload.Name, "-o", "json")
	if err != nil {
		return fmt.Errorf("read rollout pods: %w", err)
	}
	nodesOut, err := env.Guard.Kubectl(ctx, "get", "nodes", "-o", "json")
	if err != nil {
		return fmt.Errorf("read nodes: %w", err)
	}
	return judgeSpread(env, cfg, podsOut, nodesOut)
}

// judgeSpread is the pure verdict: given the pods and nodes the API server
// returned, decide whether the rollout is spread one pod per zone and whether it
// reached a simulated node. It is separate from reading the cluster so the
// judgement can be tested without one.
func judgeSpread(env Env, cfg topologyConfig, podsOut, nodesOut []byte) error {
	var pods struct {
		Items []struct {
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(podsOut, &pods); err != nil {
		return fmt.Errorf("parse rollout pods: %w", err)
	}

	var nodes struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(nodesOut, &nodes); err != nil {
		return fmt.Errorf("parse nodes: %w", err)
	}
	zoneOf := map[string]string{}
	simulated := map[string]bool{}
	for _, n := range nodes.Items {
		zoneOf[n.Metadata.Name] = n.Metadata.Labels[substrate.LabelZone]
		simulated[n.Metadata.Name] = n.Metadata.Labels[substrate.LabelNodeType] == substrate.LabelNodeTypeValue
	}

	zones := map[string]int{}
	onSimulated := 0
	running := 0
	zoneless := false
	for _, p := range pods.Items {
		if p.Status.Phase != "Running" {
			continue
		}
		running++
		z := zoneOf[p.Spec.NodeName]
		if z == "" {
			zoneless = true
		}
		zones[z]++
		if simulated[p.Spec.NodeName] {
			onSimulated++
		}
	}

	// A run that saw no pod is RUN INVALID: there is nothing to judge.
	if running == 0 {
		return exitcode.Invalidf("topology check: no pod of %s is running, so the rollout was never placed", cfg.Workload.Name)
	}
	// The rollout must span one zone per replica; a duplicate zone (or an empty
	// one) means the spread did not happen.
	if len(zones) != cfg.ReplicasTo {
		return fmt.Errorf("rollout %s is spread across %d zone(s) %v, want %d (one pod per zone)",
			cfg.Workload.Name, len(zones), sortedZones(zones), cfg.ReplicasTo)
	}
	if zoneless {
		return fmt.Errorf("rollout %s placed a running pod on a node with no zone label - the spread is not across zones", cfg.Workload.Name)
	}
	// The point of the milestone: a real scheduled workload landed on a
	// simulated (KWOK) node. Without the topology this is impossible.
	if onSimulated == 0 {
		return fmt.Errorf("rollout %s placed no pod on a simulated node; the declared KWOK topology took no workload", cfg.Workload.Name)
	}
	env.logf("  rollout %s: %d pods across zones %v, %d on simulated nodes", cfg.Workload.Name, running, sortedZones(zones), onSimulated)
	return nil
}

func sortedZones(zones map[string]int) []string {
	out := make([]string, 0, len(zones))
	for z := range zones {
		out = append(out, z)
	}
	sort.Strings(out)
	return out
}

func loadTopologyConfig(refDir string) (topologyConfig, error) {
	path := filepath.Join(refDir, TopologyConfigPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return topologyConfig{}, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg topologyConfig
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return topologyConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return cfg, nil
}
