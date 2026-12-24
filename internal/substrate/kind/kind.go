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
	"os"
	"strconv"
	"strings"

	"sigs.k8s.io/kind/pkg/apis/config/defaults"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// kindNetwork is the docker network kind attaches nodes to. A local registry
// attached to it is reachable from the nodes by container name.
const kindNetwork = "kind"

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

// Create builds the cluster and returns its live identity. If the spec asks for
// a registry mirror, a local registry is started first and every node's
// containerd is pointed at it for the production host.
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

	mirrorEndpoint := ""
	if spec.RegistryMirror != nil && spec.RegistryMirror.Host != "" {
		var err error
		mirrorEndpoint, err = s.startRegistry(ctx, spec.Name)
		if err != nil {
			return substrate.Identity{}, err
		}
	}

	kcPath, err := s.KubeconfigPath(ctx, spec.Name)
	if err != nil {
		return substrate.Identity{}, err
	}
	cfg := buildConfig(spec, image, mirrorEndpoint)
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

// Destroy removes the cluster, its private kubeconfig, and any registry mirror.
func (s *Substrate) Destroy(ctx context.Context, name string) error {
	kcPath, _ := s.KubeconfigPath(ctx, name)
	if err := s.provider.Delete(name, kcPath); err != nil {
		return fmt.Errorf("kind delete %s: %w", name, err)
	}
	// kind removes the cluster from the kubeconfig by REWRITING the file, not by
	// deleting it, so a kubeconfig whose only entry was this bed is left behind
	// as a husk ("apiVersion: v1\nkind: Config") that a later read surfaces as
	// client-go's "no configuration has been provided". The bed is gone, so its
	// private kubeconfig should be too.
	if err := os.Remove(kcPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove kubeconfig %s: %w", kcPath, err)
	}
	// Best effort: the registry is a side container, not part of the cluster.
	_, _ = execx.Command(ctx, "docker", "rm", "-f", registryContainer(name))
	return nil
}

// LoadImage loads a locally built image into the cluster's nodes.
//
// The image is not in any registry: it is built from careenage's own source for
// the bed, so kind loads it directly into each node's containerd. A Pod that
// uses it must set imagePullPolicy: Never, or the kubelet would look for it in a
// registry that does not have it.
func (s *Substrate) LoadImage(ctx context.Context, name, image string) error {
	if _, err := execx.Command(ctx, "kind", "load", "docker-image", "--name", name, image); err != nil {
		return fmt.Errorf("kind load docker-image %s into %s: %w", image, name, err)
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

// startRegistry runs a local registry on the kind network and returns the
// endpoint nodes should use for the production host.
func (s *Substrate) startRegistry(ctx context.Context, bedName string) (string, error) {
	container := registryContainer(bedName)
	if _, err := execx.Command(ctx, "docker", "run", "-d", "--rm",
		"--name", container,
		"--network", kindNetwork,
		"registry:2"); err != nil {
		return "", fmt.Errorf("start registry mirror: %w", err)
	}
	return container + ":5000", nil
}

func registryContainer(bedName string) string { return bedName + "-registry" }

// buildConfig translates a neutral bed spec into a kind cluster config.
func buildConfig(spec substrate.Spec, image, mirrorEndpoint string) *v1alpha4.Cluster {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{
			Kind:       "Cluster",
			APIVersion: "kind.x-k8s.io/v1alpha4",
		},
	}
	for _, n := range spec.Nodes {
		kn := v1alpha4.Node{Image: image}
		switch n.Role {
		case substrate.RoleControlPlane:
			kn.Role = v1alpha4.ControlPlaneRole
			if n.Schedulable {
				// Remove the control-plane NoSchedule taint.
				kn.KubeadmConfigPatches = append(kn.KubeadmConfigPatches,
					"kind: InitConfiguration\nnodeRegistration:\n  taints: []\n")
			} else if len(n.Taints) > 0 {
				kn.KubeadmConfigPatches = append(kn.KubeadmConfigPatches, taintsPatch("InitConfiguration", n.Taints))
			}
		case substrate.RoleWorker:
			kn.Role = v1alpha4.WorkerRole
			if len(n.Taints) > 0 {
				kn.KubeadmConfigPatches = append(kn.KubeadmConfigPatches, taintsPatch("JoinConfiguration", n.Taints))
			}
		}
		if n.Zone != "" {
			kn.Labels = map[string]string{"topology.kubernetes.io/zone": n.Zone}
		}
		cfg.Nodes = append(cfg.Nodes, kn)
	}
	if mirrorEndpoint != "" && spec.RegistryMirror != nil {
		cfg.ContainerdConfigPatches = append(cfg.ContainerdConfigPatches,
			containerdMirrorPatch(spec.RegistryMirror.Host, mirrorEndpoint))
	}
	return cfg
}

// taintsPatch builds a kubeadm config patch that applies taints to a node.
func taintsPatch(kind string, taints []substrate.Taint) string {
	var b strings.Builder
	fmt.Fprintf(&b, "kind: %s\nnodeRegistration:\n  taints:\n", kind)
	for _, t := range taints {
		fmt.Fprintf(&b, "    - key: %s\n      value: %s\n      effect: %s\n", t.Key, t.Value, t.Effect)
	}
	return b.String()
}

// containerdMirrorPatch points containerd at a local registry for the production
// host, so values files naming that host apply unchanged.
func containerdMirrorPatch(host, endpoint string) string {
	return fmt.Sprintf(
		"[plugins.\"io.containerd.grpc.v1.cri\".registry.mirrors.%q]\n  endpoint = [%q]\n",
		host, "http://"+endpoint)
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
