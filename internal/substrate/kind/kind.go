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
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"sigs.k8s.io/kind/pkg/apis/config/defaults"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// createReadyTimeout bounds kind's own wait-for-ready. kind accepts 0 as "wait
// forever", which would break the rule that every wait is bounded: a provision
// that never becomes ready must fail, not block. Ten minutes is far above a cold
// `kind create` on a CI runner.
const createReadyTimeout = 10 * time.Minute

// kindNetwork is the docker network kind attaches nodes to. A local registry
// attached to it is reachable from the nodes by container name.
const kindNetwork = "kind"

// Substrate is a kind-backed substrate.
type Substrate struct {
	provider *cluster.Provider
	// kubeconfigDir is where each bed's private kubeconfig is written. The bed
	// lifecycle chooses it; it must never be ~/.kube.
	kubeconfigDir string
	// cacheDir holds the image cache's config and storage. Deliberately NOT
	// derived from kubeconfigDir: a bed's state directory is a throwaway temp
	// directory in the proofs, so a cache placed beside it would be empty on
	// every run - a cache that looks like one and caches nothing. See cacheDirFor.
	cacheDir string
}

// New returns a kind substrate that writes per-bed kubeconfigs under dir.
func New(kubeconfigDir string) *Substrate {
	return &Substrate{
		provider:      cluster.NewProvider(),
		kubeconfigDir: kubeconfigDir,
		cacheDir:      cacheDirFor(),
	}
}

// cacheDirFor resolves where the cache keeps its config and storage.
//
// It follows the tools directory's shape and for the same reason: the cache must
// outlive BOTH the bed and the run, so it cannot live under a state directory that
// is created per run. careenage's own proofs set CAREENAGE_HOME to a fresh mktemp
// directory, so anything derived from it is gone by the next run - which for a
// cache means starting cold forever while still reporting that it started.
//
// CAREENAGE_CACHE overrides it, for a caller that wants a cache of its own.
func cacheDirFor() string {
	if v := os.Getenv("CAREENAGE_CACHE"); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".careenage", "cache")
	}
	return filepath.Join(os.TempDir(), "careenage-cache")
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

	cacheNode := ""
	if spec.RegistryMirror != nil && spec.RegistryMirror.Host != "" {
		var err error
		cacheNode, _, err = s.startCache(ctx)
		if err != nil {
			return substrate.Identity{}, err
		}
	}

	kcPath, err := s.KubeconfigPath(ctx, spec.Name)
	if err != nil {
		return substrate.Identity{}, err
	}
	cfg := buildConfig(spec, image, cacheNode)
	err = s.provider.Create(spec.Name,
		cluster.CreateWithV1Alpha4Config(cfg),
		cluster.CreateWithNodeImage(image),
		cluster.CreateWithKubeconfigPath(kcPath),
		cluster.CreateWithWaitForReady(createReadyTimeout),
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
	// Best effort: a legacy per-bed registry is a side container, not part of
	// the cluster. The image CACHE is deliberately not removed here: it is
	// scoped to the HOST and shared by every bed, so destroying one bed must not
	// empty what the others pull from.
	_, _ = execx.Command(ctx, "docker", "rm", "-f", name+"-registry")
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
		return fmt.Errorf("kind load docker-image %s into %s: %w%s", image, name, err, kindVersionSkew(ctx))
	}
	return nil
}

// kindVersionSkew explains, when it can, why a `kind load` failed: the binary on
// PATH is not the version careenage built against.
//
// The asymmetry that makes this worth saying out loud: the cluster is created
// through the kind LIBRARY (Go builds that dependency in), while the image is
// loaded by whatever `kind` binary is on PATH. When the binary is older than the
// node image the library chose, the load fails with the unhelpful "unknown
// containerd config version: 4 (supported versions: 2 and 3)" - which says
// nothing about the actual cause, a version mismatch between two installations of
// the same tool.
func kindVersionSkew(ctx context.Context) string {
	hint := versionSkewHint(binaryKindVersion(ctx), moduleKindVersion())
	if hint == "" {
		return ""
	}
	return " (" + hint + ")"
}

// versionSkewHint is the pure part of kindVersionSkew, so the wording can be
// tested without a kind binary on PATH.
func versionSkewHint(binaryVersion, moduleVersion string) string {
	binaryVersion = strings.TrimSpace(binaryVersion)
	moduleVersion = strings.TrimSpace(moduleVersion)
	if binaryVersion == "" || moduleVersion == "" || binaryVersion == moduleVersion {
		return ""
	}
	return fmt.Sprintf("the kind on PATH is %s but careenage was built against %s; "+
		"`kind load` inspects the node's containerd, so an older binary cannot load "+
		"into a node image a newer one created", binaryVersion, moduleVersion)
}

// moduleKindVersion is the sigs.k8s.io/kind version careenage was built against,
// read from the build info rather than written down here, so it cannot drift from
// go.mod.
func moduleKindVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, dep := range info.Deps {
		if dep.Path == "sigs.k8s.io/kind" {
			return dep.Version
		}
	}
	return ""
}

// binaryKindVersion reads the version of the `kind` binary on PATH, or "" when it
// cannot be read (a missing binary is a different failure, reported by the
// command that needed it).
func binaryKindVersion(ctx context.Context) string {
	out, err := execx.Command(ctx, "kind", "version")
	if err != nil {
		return ""
	}
	// "kind v0.33.0 go1.27.0 darwin/amd64"
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}

// AddNodes materialises simulated (KWOK) nodes inside an existing cluster.
//
// A KWOK node is a Node OBJECT, not a container: it is created with the
// annotation the KWOK controller watches, and the controller keeps it Ready and
// maintains its heartbeat. That is what makes a production-sized topology cheap
// enough to reproduce on a laptop. The controller must already be installed
// (the bed installs it as an add-on before calling this); the nodes are created
// and then this waits, bounded, for them to become Ready.
//
// It is idempotent: a node that already exists has its labels and taints
// reconciled to the declaration.
func (s *Substrate) AddNodes(ctx context.Context, name string, nodes []substrate.Node) error {
	if len(nodes) == 0 {
		return nil
	}
	kcPath, err := s.KubeconfigPath(ctx, name)
	if err != nil {
		return err
	}
	restCfg, err := clientcmd.BuildConfigFromFlags("", kcPath)
	if err != nil {
		return fmt.Errorf("load kubeconfig %s: %w", kcPath, err)
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("build clientset: %w", err)
	}
	var want []string
	for i, n := range nodes {
		if n.Role != substrate.RoleKWOK {
			return fmt.Errorf("AddNodes materialises simulated nodes only, got role %q", n.Role)
		}
		nodeName := fmt.Sprintf("%s-kwok-%d", name, i+1)
		want = append(want, nodeName)
		if err := applySimulatedNode(ctx, cs, nodeName, n); err != nil {
			return err
		}
	}
	return waitNodesReady(ctx, cs, want)
}

// applySimulatedNode creates or reconciles one simulated Node object. It carries
// the KWOK annotation so the controller manages it, the standard kubelet labels
// the scheduler reads, the node-type label a workload selects on, and the
// declared zone and taints.
func applySimulatedNode(ctx context.Context, cs kubernetes.Interface, nodeName string, n substrate.Node) error {
	labels := map[string]string{
		"kubernetes.io/hostname": nodeName,
		"kubernetes.io/os":       "linux",
		substrate.LabelNodeType:  substrate.LabelNodeTypeValue,
	}
	if n.Zone != "" {
		labels[substrate.LabelZone] = n.Zone
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: nodeName,
			Annotations: map[string]string{
				// The controller manages a node with this annotation; without it
				// the node would sit NotReady forever.
				"kwok.x-k8s.io/node": "fake",
				// Disable the node's TTL, so it is not reaped as a stale phantom.
				"node.alpha.kubernetes.io/ttl": "0",
			},
			Labels: labels,
		},
		Spec: corev1.NodeSpec{Taints: podTaints(n.Taints)},
	}
	existing, err := cs.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := cs.CoreV1().Nodes().Create(ctx, node, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create simulated node %s: %w", nodeName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read simulated node %s: %w", nodeName, err)
	}
	existing.Labels = labels
	existing.Annotations = node.Annotations
	existing.Spec.Taints = node.Spec.Taints
	if _, err := cs.CoreV1().Nodes().Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update simulated node %s: %w", nodeName, err)
	}
	return nil
}

func podTaints(taints []substrate.Taint) []corev1.Taint {
	out := make([]corev1.Taint, 0, len(taints))
	for _, t := range taints {
		out = append(out, corev1.Taint{Key: t.Key, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)})
	}
	return out
}

// waitNodesReady polls, bounded, until every named node reports a Ready
// condition of True. A timeout is an error, never a silent pass: a bed whose
// simulated topology never came up is a broken bed.
func waitNodesReady(ctx context.Context, cs kubernetes.Interface, names []string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		ready := 0
		for _, n := range names {
			node, err := cs.CoreV1().Nodes().Get(ctx, n, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read simulated node %s: %w", n, err)
			}
			if nodeReady(node) {
				ready++
			}
		}
		if ready == len(names) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("simulated nodes %v did not become Ready within 2m (%d/%d ready); is the KWOK controller installed?", names, ready, len(names))
		case <-time.After(2 * time.Second):
		}
	}
}

func nodeReady(node *corev1.Node) bool {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// Identity reads the live identity of the cluster: the API server URL from its
// kubeconfig, the node names from the API SERVER (so simulated KWOK nodes are
// included), and the server minor from the API server itself (never predicted
// from the image tag).
func (s *Substrate) Identity(ctx context.Context, name string) (substrate.Identity, error) {
	kcPath, err := s.KubeconfigPath(ctx, name)
	if err != nil {
		return substrate.Identity{}, err
	}
	restCfg, err := clientcmd.BuildConfigFromFlags("", kcPath)
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("load kubeconfig %s: %w", kcPath, err)
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return substrate.Identity{}, fmt.Errorf("build clientset: %w", err)
	}
	nodes, err := nodeNames(ctx, cs)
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

// nodeNames reads every Node the API server serves, which is the set the guard
// compares against: it is what the cluster actually has, not what kind was asked
// for, so a simulated node that failed to materialise shows up as a mismatch
// rather than passing unnoticed.
func nodeNames(ctx context.Context, cs kubernetes.Interface) ([]string, error) {
	list, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	out := make([]string, 0, len(list.Items))
	for _, n := range list.Items {
		out = append(out, n.Name)
	}
	return out, nil
}

// ensureDockerNetwork creates a docker network unless it is already there.
//
// The ordering this preserves is load-bearing. kind creates its docker network
// when it creates a cluster, but the cache has to be running BEFORE the cluster:
// the node config points every containerd at it. On a host that has never run
// kind there is no such network yet, so `docker run --network kind` fails with
// "network kind not found" - which is what a fresh CI runner looks like, and why
// the same mistake went unnoticed for so long (every developer's machine has an
// earlier kind cluster's network lying around, so the proofs passed there and
// failed on the first run of the CI matrix).
//
// It creates a plain bridge network, which is what kind creates for its
// clusters, so a network made here is the one kind reuses rather than a second
// one beside it. Two beds coming up at once can race, so "already exists" is a
// success: the loser re-inspects and finds the winner's network.
func ensureDockerNetwork(ctx context.Context, name string) error {
	if _, err := execx.Command(ctx, "docker", "network", "inspect", name); err == nil {
		return nil
	}
	if _, err := execx.Command(ctx, "docker", "network", "create", name); err != nil {
		// A concurrent create is not a failure: whoever won the race, the
		// network is there, and that is all this function promises.
		if _, inspectErr := execx.Command(ctx, "docker", "network", "inspect", name); inspectErr == nil {
			return nil
		}
		return fmt.Errorf("create the %q docker network: %w", name, err)
	}
	return nil
}

// buildConfig translates a neutral bed spec into a kind cluster config.
func buildConfig(spec substrate.Spec, image, cacheNode string) *v1alpha4.Cluster {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{
			Kind:       "Cluster",
			APIVersion: "kind.x-k8s.io/v1alpha4",
		},
	}
	for _, n := range spec.Nodes {
		// KWOK nodes are not containers: they are simulated Node objects,
		// materialised by AddNodes once the cluster (and the controller that
		// keeps them Ready) exists. Declaring one in the kind config would ask
		// kind for a container it cannot make cheap.
		if n.Role == substrate.RoleKWOK {
			continue
		}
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
	if cacheNode != "" && spec.RegistryMirror != nil {
		cfg.ContainerdConfigPatches = append(cfg.ContainerdConfigPatches,
			containerdMirrorPatch(spec.RegistryMirror.Host, cacheNode))
		// The upstreams the cache holds are mirrored too, so a node's pull for
		// any of them is served from the cache instead of the third party. The
		// host rides in the path because the cache stores each upstream under
		// its own prefix.
		for _, u := range cacheUpstreams() {
			cfg.ContainerdConfigPatches = append(cfg.ContainerdConfigPatches,
				containerdMirrorPatch(u.Host, cacheNode+"/v2/"+u.Host))
		}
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

// containerdMirrorPatch points containerd at the cache for one registry host.
//
// The endpoint's path is load-bearing. containerd appends /v2 to an endpoint only
// when that path is empty, and the cache stores every upstream under a host-named
// prefix, so an upstream entry carries /v2/<host> while the org's own host (which
// the cache serves from its root) carries nothing. Passing a bare host:5000 for
// an upstream would ask the cache for a path it does not have. zot's own
// containerd documentation prescribes this same /v2/<prefix> form.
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
