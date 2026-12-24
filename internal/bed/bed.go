// Package bed owns the lifecycle of a bed: one local replica of the platform,
// made of a kind cluster plus the emulator, carrying a run identity that ties
// the local process to exactly this cluster.
//
// The lifecycle is the only place that writes the run ID into the cluster and
// the only place that saves the local copy. Guards live in package guard; this
// package just wires them up.
package bed

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/forrestthomas/careenage/internal/addons"
	"github.com/forrestthomas/careenage/internal/emulator"
	"github.com/forrestthomas/careenage/internal/emulator/floci"
	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/guard"
	"github.com/forrestthomas/careenage/internal/policy"
	"github.com/forrestthomas/careenage/internal/substrate"
)

// SystemNamespace is the careenage-owned namespace the run ID is written into,
// and where controllers, policy objects and the backstop live.
const SystemNamespace = policy.SystemNamespace

// WorkloadNamespace is the run-owned namespace policy test workloads land in. It
// is a second owned namespace, which is also what shows the ownership guard
// works for more than one.
const WorkloadNamespace = policy.WorkloadNamespace

// Config describes the bed to bring up.
type Config struct {
	// Name is the bed name; it is also the cluster name.
	Name string
	// Spec is the neutral cluster description.
	Spec substrate.Spec
	// LabelDomain is the org label domain, e.g. "platform.acme.example".
	LabelDomain string
	// AccountID and Region configure the emulator.
	AccountID string
	Region    string
	// EmulatorImage is the emulator image, pinned by digest. Empty means the
	// emulator's own default.
	EmulatorImage string
	// IAMUsers are the scoped identities to provision in the emulator. Each
	// gets a policy attached and an access key, which is written into the
	// cluster as a Secret a controller can mount.
	IAMUsers []ScopedUser
	// Addons are the add-ons to install after the cluster and emulator are up.
	Addons []Addon
	// Policy is the admission-policy layer to install. Nil means the bed has no
	// policy layer.
	Policy *Policy
	// SourceDir is careenage's own source tree. It is required when the policy
	// layer includes the backstop engine, whose image is built from it.
	SourceDir string
	// StateDir is the 0700 directory the run identity is stored under. It must
	// live outside any git repo.
	StateDir string
	// AllowedHosts lists non-loopback API server hosts a run may use (a CI host).
	AllowedHosts []string
}

// Bed is a running bed.
type Bed struct {
	Name     string
	Identity *guard.Identity
	Emulator emulator.Seam
	Guard    *execx.Guard

	substrate      substrate.Substrate
	kubeconfigPath string
	clientset      *kubernetes.Clientset
	identityPath   string
	allowedHosts   []string
	// live is the four-point check the guard re-runs before every command it
	// issues. Verify runs the same check explicitly.
	live identityCheck
	// backstopImageID is the digest of the fail-closed webhook's image, empty
	// when the bed installs no backstop.
	backstopImageID string
}

// NewSubstrate is the substrate factory. It is a variable so tests can swap it.
var NewSubstrate = func(kubeconfigDir string) substrate.Substrate {
	return kindSubstrate(kubeconfigDir)
}

// Up brings the bed up: create the cluster, write the run ID into it, save the
// local identity (0600), then start the emulator.
func Up(ctx context.Context, cfg Config) (b *Bed, retErr error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("bed has no name")
	}
	if cfg.LabelDomain == "" {
		return nil, fmt.Errorf("bed has no label domain")
	}
	kubeconfigDir := filepath.Join(cfg.StateDir, "kubeconfigs")
	if err := os.MkdirAll(kubeconfigDir, 0o700); err != nil {
		return nil, fmt.Errorf("create kubeconfig dir: %w", err)
	}
	sub := NewSubstrate(kubeconfigDir)

	spec := cfg.Spec
	spec.Name = cfg.Name
	id, err := sub.Create(ctx, spec)
	if err != nil {
		return nil, err
	}
	// A bed is all-or-nothing: if anything after the cluster exists fails, the
	// cluster AND the emulator are torn down so no half-built bed is left behind.
	// A clean start is always destroy-and-recreate, never a repair.
	//
	// The emulator is tracked separately because it is started after the cluster:
	// leaving its container behind makes the next run fail on a name conflict,
	// which looks like a floci problem and is not one.
	var startedEmulator emulator.Seam
	defer func() {
		if retErr == nil {
			return
		}
		if startedEmulator != nil {
			_ = startedEmulator.Stop(ctx)
		}
		_ = sub.Destroy(ctx, cfg.Name)
		// The identity may already be on disk if a later step failed, so a
		// failed `up` must clear it too: leaving it behind would make the bed
		// read as STALE state (identity present, cluster gone) instead of
		// absent, which is the confusing case Load now refuses to hide.
		_ = os.RemoveAll(filepath.Dir(IdentityPath(cfg.StateDir, cfg.Name)))
	}()

	identity, err := guard.New(cfg.Name, id.Minor, cfg.LabelDomain+"/run-id", id.Nodes)
	if err != nil {
		return nil, err
	}
	kcPath, err := sub.KubeconfigPath(ctx, cfg.Name)
	if err != nil {
		return nil, err
	}
	cs, err := clientsetFromKubeconfig(kcPath)
	if err != nil {
		return nil, err
	}
	if err := writeRunID(ctx, cs, cfg.LabelDomain, identity); err != nil {
		return nil, err
	}

	identityPath := IdentityPath(cfg.StateDir, cfg.Name)
	if err := identity.Save(identityPath); err != nil {
		return nil, err
	}

	port, err := freePort()
	if err != nil {
		return nil, err
	}
	em := floci.New(cfg.Name, port, cfg.AccountID, cfg.Region, cfg.EmulatorImage)
	if err := em.Start(ctx); err != nil {
		return nil, err
	}
	startedEmulator = em

	// The deployer principal is the emulator's own admin identity; give it a
	// Secret too, so an add-on that declares no scoped user has something to
	// mount.
	if err := writeCredsSecret(ctx, cs, deployerUser, em.Credentials()); err != nil {
		return nil, err
	}
	for _, su := range cfg.IAMUsers {
		creds, err := em.EnsureUser(ctx, su.User, su.Policy)
		if err != nil {
			return nil, fmt.Errorf("provision IAM user %s: %w", su.User.Name, err)
		}
		if err := writeCredsSecret(ctx, cs, su.User.Name, creds); err != nil {
			return nil, err
		}
	}

	live := newIdentityCheck(sub, cs, identity, cfg.Name, cfg.AllowedHosts)
	guard := execx.New(kcPath, "kind-"+cfg.Name).
		WithOwnership(namespaceOwnership{cs: cs, labelKey: identity.LabelKey, runID: identity.RunID}).
		WithLiveCheck(live)
	// The add-ons to install, plus the simulated-node controller when the bed
	// declares simulated nodes. The controller is not something the author
	// lists: without it the declared topology would never come up, so the
	// lifecycle adds it (deduped, so listing it too is harmless).
	install := append([]Addon(nil), cfg.Addons...)
	kwokNodes := cfg.Spec.NodesByRole(substrate.RoleKWOK)
	if len(kwokNodes) > 0 && !hasAddon(install, addons.KWOK) {
		install = append(install, Addon{Name: addons.KWOK})
	}
	for _, a := range install {
		inst, err := addons.For(a.Name)
		if err != nil {
			return nil, err
		}
		if err := inst.Install(ctx, addons.Env{
			BedName:           cfg.Name,
			Endpoint:          em.Endpoint(),
			Region:            cfg.Region,
			CredentialsSecret: addonSecretName(a.Credentials),
			Namespace:         SystemNamespace,
			Helm:              guard,
		}); err != nil {
			return nil, err
		}
	}

	// Materialise the declared simulated topology. The controller is up by now,
	// so the Node objects this creates become Ready. Only once they exist is the
	// bed's node set final, so the identity is re-read from the live API server
	// and re-saved: the guard compares against the exact set, simulated nodes
	// included.
	if len(kwokNodes) > 0 {
		if err := sub.AddNodes(ctx, cfg.Name, kwokNodes); err != nil {
			return nil, err
		}
		final, err := sub.Identity(ctx, cfg.Name)
		if err != nil {
			return nil, err
		}
		identity.Nodes = final.Nodes
		identity.Minor = final.Minor
		if err := identity.Save(identityPath); err != nil {
			return nil, err
		}
	}

	bed := &Bed{
		Name:           cfg.Name,
		Identity:       identity,
		Emulator:       em,
		Guard:          guard,
		substrate:      sub,
		kubeconfigPath: kcPath,
		clientset:      cs,
		identityPath:   identityPath,
		allowedHosts:   cfg.AllowedHosts,
		live:           live,
	}
	if err := installPolicy(ctx, cfg, bed); err != nil {
		return nil, err
	}
	return bed, nil
}

// Load attaches to an existing bed using its saved identity.
//
// A bed that is not there is a REFUSAL (exit 4), not a failure, and the two
// ways a bed can be absent are told apart because the remedy differs:
//
//   - no local state at all means the caller named a bed that does not exist
//     ("no such bed");
//   - local state whose cluster is gone means the bed was lost without being
//     torn down — its docker was pruned, the daemon restarted, or it was never
//     fully created — so the state is STALE and the fix is to remove it, not to
//     retry.
//
// The distinction matters because a stale kubeconfig used to surface as
// client-go's "no configuration has been provided" (exit 1), which reads as a
// failure of whatever the caller was doing rather than as a bed that is absent.
func Load(ctx context.Context, cfg Config) (*Bed, error) {
	identityPath := IdentityPath(cfg.StateDir, cfg.Name)
	identity, err := guard.Load(identityPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, exitcode.Refusedf("no such bed %q: no local state at %s", cfg.Name, identityPath)
		}
		return nil, exitcode.Refusedf("bed %q has unreadable local state: %v", cfg.Name, err)
	}
	kubeconfigDir := filepath.Join(cfg.StateDir, "kubeconfigs")
	sub := NewSubstrate(kubeconfigDir)
	// The substrate, not the local state, is the authority on whether the bed
	// exists: an identity file survives a cluster that has been lost.
	exists, err := sub.Exists(ctx, cfg.Name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, exitcode.Refusedf("bed %q is gone: local state remains at %s but its cluster no longer exists; remove the state directory and bring the bed up again",
			cfg.Name, filepath.Dir(identityPath))
	}
	kcPath, err := sub.KubeconfigPath(ctx, cfg.Name)
	if err != nil {
		return nil, err
	}
	cs, err := clientsetFromKubeconfig(kcPath)
	if err != nil {
		return nil, exitcode.Refusedf("bed %q exists but its kubeconfig at %s is unusable: %v", cfg.Name, kcPath, err)
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	live := newIdentityCheck(sub, cs, identity, cfg.Name, cfg.AllowedHosts)
	return &Bed{
		Name:     cfg.Name,
		Identity: identity,
		Emulator: floci.New(cfg.Name, port, cfg.AccountID, cfg.Region, cfg.EmulatorImage),
		Guard: execx.New(kcPath, "kind-"+cfg.Name).
			WithOwnership(namespaceOwnership{cs: cs, labelKey: identity.LabelKey, runID: identity.RunID}).
			WithLiveCheck(live),
		substrate:      sub,
		kubeconfigPath: kcPath,
		clientset:      cs,
		identityPath:   identityPath,
		allowedHosts:   cfg.AllowedHosts,
		live:           live,
	}, nil
}

// namespaceOwnership reports whether a namespace is owned by this run: it
// carries the run-id label with the run's value.
type namespaceOwnership struct {
	cs       *kubernetes.Clientset
	labelKey string
	runID    string
}

func (o namespaceOwnership) Owns(ctx context.Context, namespace string) (bool, error) {
	ns, err := o.cs.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read namespace %s: %w", namespace, err)
	}
	return ns.Labels[o.labelKey] == o.runID, nil
}

// identityCheck re-asserts the four-point guard against the live cluster. The
// guard runs it before every kubectl and helm invocation, so a run that has been
// repointed, or whose bed was replaced by a same-named cluster, is refused when
// the command is issued rather than only when `verify` happens to run.
//
// The four facts come from two places: the substrate knows the server URL, the
// node set and the server minor; the API server itself holds the run ID.
type identityCheck struct {
	sub          substrate.Substrate
	identity     *guard.Identity
	bedName      string
	allowedHosts []string
	// runID reads the run ID back from the live cluster. It is a field rather
	// than a call so a test can stand in for the API server.
	runID func(ctx context.Context) (string, error)
}

// newIdentityCheck wires the live four-point check for a bed.
func newIdentityCheck(sub substrate.Substrate, cs *kubernetes.Clientset, identity *guard.Identity, bedName string, allowedHosts []string) identityCheck {
	return identityCheck{
		sub:          sub,
		identity:     identity,
		bedName:      bedName,
		allowedHosts: allowedHosts,
		runID: func(ctx context.Context) (string, error) {
			return readRunID(ctx, cs, identity.LabelKey)
		},
	}
}

// Check gathers the live facts and runs the four-point check.
func (c identityCheck) Check(ctx context.Context) error {
	id, err := c.sub.Identity(ctx, c.bedName)
	if err != nil {
		return err
	}
	runID, err := c.runID(ctx)
	if err != nil {
		return err
	}
	return c.identity.Verify(guard.Facts{
		ServerURL: id.ServerURL,
		Nodes:     id.Nodes,
		Minor:     id.Minor,
		RunID:     runID,
	}, c.allowedHosts)
}

// Verify runs the four-point guard against the live cluster and returns a
// Refused error (exit 4) if any check fails.
//
// The guard runs the identical check before every command it issues; this
// command remains because a named step in CI is worth having, and because its
// output is what a caller reads when the identity is in question.
func (b *Bed) Verify(ctx context.Context) error {
	return b.live.Check(ctx)
}

// Minor reads the live API server's minor, which is what a calibration records:
// the bed spec's minor is a prediction, the server's is the system under test.
func (b *Bed) Minor(ctx context.Context) (string, error) {
	id, err := b.substrate.Identity(ctx, b.Name)
	if err != nil {
		return "", err
	}
	return id.Minor, nil
}

// Down stops the emulator and destroys the cluster. There is no deleting inside
// the cluster: the whole bed goes away and is recreated for a clean start.
//
// It also removes the bed's local state (the identity file), because once the
// cluster is gone that state is meaningless: leaving it behind would make a
// later command read the bed as STALE rather than absent. The private
// kubeconfig is removed by the substrate's Destroy.
func (b *Bed) Down(ctx context.Context) error {
	emErr := b.Emulator.Stop(ctx)
	subErr := b.substrate.Destroy(ctx, b.Name)
	if emErr != nil {
		return emErr
	}
	if subErr != nil {
		return subErr
	}
	if err := os.RemoveAll(filepath.Dir(b.identityPath)); err != nil {
		return fmt.Errorf("remove bed state %s: %w", filepath.Dir(b.identityPath), err)
	}
	return nil
}

// ScopedUser is one scoped emulator identity: a user and the single policy
// attached to it.
type ScopedUser struct {
	User   emulator.IAMUser
	Policy emulator.IAMPolicy
}

// Addon is one add-on to install, and the scoped user it runs as.
type Addon struct {
	Name string
	// Credentials is the scoped user name; empty means the deployer principal.
	Credentials string
}

// deployerUser is the emulator's own admin identity, used by add-ons that
// declare no scoped user.
const deployerUser = "deployer"

// addonSecretName is the Secret name an add-on mounts for its credentials.
func addonSecretName(credentials string) string {
	if credentials == "" {
		credentials = deployerUser
	}
	return "careenage-iam-" + credentials
}

// hasAddon reports whether an add-on name is already in the list.
func hasAddon(list []Addon, name string) bool {
	for _, a := range list {
		if a.Name == name {
			return true
		}
	}
	return false
}

// writeCredsSecret writes a scoped user's access key into the cluster as a
// Secret, in two shapes: a shared-credentials file under "credentials" (what an
// ACK controller mounts), and the raw key pair (what a test reads to prove the
// user is denied outside its grant). The credentials are the emulator's dummy
// pair, not real secrets.
func writeCredsSecret(ctx context.Context, cs *kubernetes.Clientset, userName string, creds emulator.Credentials) error {
	ini := fmt.Sprintf("[default]\naws_access_key_id = %s\naws_secret_access_key = %s\n",
		creds.AccessKeyID, creds.SecretAccessKey)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "careenage-iam-" + userName,
			Namespace: SystemNamespace,
			Labels:    map[string]string{"careenage/scoped-user": userName},
		},
		StringData: map[string]string{
			"credentials":       ini,
			"access-key-id":     creds.AccessKeyID,
			"secret-access-key": creds.SecretAccessKey,
		},
	}
	_, err := cs.CoreV1().Secrets(SystemNamespace).Create(ctx, secret, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("write credentials secret for %s: %w", userName, err)
	}
	return nil
}

// IdentityPath is where a bed's run identity is stored (mode 0600).
func IdentityPath(stateDir, name string) string {
	return filepath.Join(stateDir, "beds", name, "identity.json")
}

// writeRunID writes the run ID into the cluster as labelled namespaces and a
// ConfigMap. A real cluster cannot hold this ID, which is what makes the guard
// work.
func writeRunID(ctx context.Context, cs *kubernetes.Clientset, labelDomain string, id *guard.Identity) error {
	label := labelDomain + "/run-id"
	for _, ns := range []string{SystemNamespace, WorkloadNamespace} {
		_, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   ns,
				Labels: map[string]string{label: id.RunID},
			},
		}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create %s namespace: %w", ns, err)
		}
	}
	_, err := cs.CoreV1().ConfigMaps(SystemNamespace).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "careenage-run-identity",
			Labels: map[string]string{label: id.RunID},
		},
		Data: map[string]string{"runID": id.RunID, "bed": id.BedName},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create run identity configmap: %w", err)
	}
	return nil
}

// readRunID reads the run ID back from the cluster. An absent namespace or label
// yields "" (which the guard treats as a mismatch, never a pass).
func readRunID(ctx context.Context, cs *kubernetes.Clientset, labelKey string) (string, error) {
	ns, err := cs.CoreV1().Namespaces().Get(ctx, SystemNamespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s namespace: %w", SystemNamespace, err)
	}
	return ns.Labels[labelKey], nil
}

func clientsetFromKubeconfig(path string) (*kubernetes.Clientset, error) {
	restCfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig %s: %w", path, err)
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build clientset: %w", err)
	}
	return cs, nil
}

// freePort asks the OS for an unused loopback port.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("allocate port: %w", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
