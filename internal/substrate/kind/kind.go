// Package kind implements substrate.Substrate on top of kind (Kubernetes IN
// Docker). It is the only v1 substrate.
//
// It never reads or writes the shared ~/.kube/config: every bed's kubeconfig is
// written to a private path chosen by the bed lifecycle, and the shared current
// context is never switched.
package kind

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"sigs.k8s.io/kind/pkg/apis/config/defaults"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/forrestthomas/drydock/internal/substrate"
)

// Substrate is a kind-backed substrate.
type Substrate struct {
	provider *cluster.Provider
	// kubeconfigDir is where each bed's private kubeconfig is written. The bed
	// lifecycle chooses it; it must never be ~/.kube.
	kubeconfigDir string
}

// New returns a kind substrate that writes per-bed kubeconfigs under dir.
func New(kubeconfigDir string) *Substrate {
	return &Substrate{
		provider:      cluster.NewProvider(),
		kubeconfigDir: kubeconfigDir,
	}
}

// KubeconfigPath returns the private kubeconfig path for a bed.
func (s *Substrate) KubeconfigPath(_ context.Context, name string) (string, error) {
	return s.kubeconfigDir + "/" + name + ".kubeconfig", nil
}

// Exists reports whether a cluster with this name is present.
func (s *Substrate) Exists(_ context.Context, name string) (bool, error) {
	clusters, err := s.provider.List()
	if err != nil {
		return false, fmt.Errorf("list kind clusters: %w", err)
	}
	for _, c := range clusters {
		if c == name {
			return true, nil
		}
	}
	return false, nil
}

// Create builds the cluster and returns its live identity.
func (s *Substrate) Create(ctx context.Context, spec substrate.Spec) (substrate.Identity, error) {
	if spec.Name == "" {
		return substrate.Identity{}, fmt.Errorf("bed spec has no name")
	}
	image := spec.NodeImage
	if image == "" {
		image = defaults.Image
	}
	if want := minorOfImage(image); want != "" && spec.Minor != "" && want != spec.Minor {
		return substrate.Identity{}, fmt.Errorf("node image %q is minor %s, bed declares %s", image, want, spec.Minor)
	}
	kcPath, err := s.KubeconfigPath(ctx, spec.Name)
	if err != nil {
		return substrate.Identity{}, err
	}
	cfg := buildConfig(spec, image)
	err = s.provider.Create(spec.Name,
		cluster.CreateWithV1Alpha4Config(cfg),
		cluster.CreateWithNodeImage(image),
		cluster.CreateWithKubeconfigPath(kcPath),
		cluster.CreateWithWaitForReady(0), // wait until ready with no timeout cap
	)
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("kind create %s: %w", spec.Name, err)
	}
	return s.Identity(ctx, spec.Name)
}

// Destroy removes the cluster and its private kubeconfig.
func (s *Substrate) Destroy(ctx context.Context, name string) error {
	kcPath, _ := s.KubeconfigPath(ctx, name)
	if err := s.provider.Delete(name, kcPath); err != nil {
		return fmt.Errorf("kind delete %s: %w", name, err)
	}
	return nil
}

// Identity reads the live identity of the cluster: the API server URL from its
// kubeconfig, the node names from kind, and the server minor from the API
// server itself (never predicted from the image tag).
func (s *Substrate) Identity(ctx context.Context, name string) (substrate.Identity, error) {
	kcPath, err := s.KubeconfigPath(ctx, name)
	if err != nil {
		return substrate.Identity{}, err
	}
	restCfg, err := clientcmd.BuildConfigFromFlags("", kcPath)
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("load kubeconfig %s: %w", kcPath, err)
	}
	nodes, err := s.nodeNames(name)
	if err != nil {
		return substrate.Identity{}, err
	}
	dc, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("discovery client: %w", err)
	}
	ver, err := dc.ServerVersion()
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("read server version: %w", err)
	}
	return substrate.Identity{
		Name:      name,
		ServerURL: restCfg.Host,
		Nodes:     nodes,
		Minor:     ver.Major + "." + ver.Minor,
	}, nil
}

func (s *Substrate) nodeNames(name string) ([]string, error) {
	nodes, err := s.provider.ListNodes(name)
	if err != nil {
		return nil, fmt.Errorf("list nodes for %s: %w", name, err)
	}
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.String())
	}
	return out, nil
}

// buildConfig translates a neutral bed spec into a kind cluster config.
func buildConfig(spec substrate.Spec, image string) *v1alpha4.Cluster {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{
			Kind:       "Cluster",
			APIVersion: "kind.x-k8s.io/v1alpha4",
		},
	}
	cp := v1alpha4.Node{Role: v1alpha4.ControlPlaneRole, Image: image}
	if spec.ControlPlaneSchedulable {
		// Remove the control-plane NoSchedule taint so workloads can land there.
		cp.KubeadmConfigPatches = append(cp.KubeadmConfigPatches,
			"kind: InitConfiguration\nnodeRegistration:\n  taints: []\n")
	}
	cfg.Nodes = append(cfg.Nodes, cp)

	for i := 0; i < spec.Workers; i++ {
		w := v1alpha4.Node{Role: v1alpha4.WorkerRole, Image: image}
		if len(spec.Zones) > 0 {
			w.Labels = map[string]string{
				"topology.kubernetes.io/zone": spec.Zones[i%len(spec.Zones)],
			}
		}
		cfg.Nodes = append(cfg.Nodes, w)
	}
	return cfg
}

// minorOfImage extracts "1.37" from "kindest/node:v1.37.0@sha256:...".
func minorOfImage(image string) string {
	tag := image
	if i := strings.Index(tag, "@"); i >= 0 {
		tag = tag[:i]
	}
	if i := strings.LastIndex(tag, ":"); i >= 0 {
		tag = tag[i+1:]
	}
	tag = strings.TrimPrefix(tag, "v")
	parts := strings.Split(tag, ".")
	if len(parts) < 2 {
		return ""
	}
	if _, err := strconv.Atoi(parts[0]); err != nil {
		return ""
	}
	if _, err := strconv.Atoi(parts[1]); err != nil {
		return ""
	}
	return parts[0] + "." + parts[1]
}
