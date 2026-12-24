// Command careenage is the single binary that owns bed lifecycle, the guarded
// paths and the exit-code contract. Its exit codes are the contract CI depends
// on; see package exitcode.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/forrestthomas/careenage/internal/bed"
	"github.com/forrestthomas/careenage/internal/bedspec"
	"github.com/forrestthomas/careenage/internal/config"
	"github.com/forrestthomas/careenage/internal/emulator"
	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/policy"
	"github.com/forrestthomas/careenage/internal/tools"
)

func main() {
	os.Exit(int(run(os.Args[1:])))
}

func run(args []string) exitcode.Code {
	if len(args) == 0 {
		usage()
		return exitcode.Refused
	}
	ctx := context.Background()
	var err error
	switch args[0] {
	case "bed":
		err = runBed(ctx, args[1:])
	case "verify":
		err = runVerify(ctx, args[1:])
	case "kubectl":
		err = runKubectl(ctx, args[1:])
	case "tools":
		err = runTools(ctx, args[1:])
	case "policy":
		err = runPolicy(ctx, args[1:])
	case "-h", "--help", "help":
		usage()
		return exitcode.Pass
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return exitcode.Refused
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return exitcode.CodeOf(err)
}

func runBed(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("bed needs a subcommand: up or down")
	}
	sub := args[0]
	fs := flag.NewFlagSet("bed "+sub, flag.ContinueOnError)
	common := registerCommon(fs)
	bedPath := fs.String("bed", "", "path to the declarative bed spec (required for up)")
	sourceDir := fs.String("source-dir", ".", "careenage's own source tree, used to build the fail-closed backstop webhook")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}

	switch sub {
	case "up":
		r, err := common.load()
		if err != nil {
			return err
		}
		spec, err := bedspec.Load(*bedPath)
		if err != nil {
			return err
		}
		name := r.name
		if name == "" {
			name = spec.Name
		}
		cfg, err := r.bedConfig(spec, name, *sourceDir)
		if err != nil {
			return err
		}
		b, err := bed.Up(ctx, cfg)
		if err != nil {
			return err
		}
		fmt.Printf("bed %s up: %d nodes, run id %s\n", b.Name, len(b.Identity.Nodes), b.Identity.RunID)
		return nil
	case "down":
		r, err := common.load()
		if err != nil {
			return err
		}
		b, err := bed.Load(ctx, bed.Config{Name: r.name, StateDir: r.state})
		if err != nil {
			return err
		}
		if err := b.Down(ctx); err != nil {
			return err
		}
		fmt.Printf("bed %s down\n", b.Name)
		return nil
	default:
		return exitcode.Refusedf("unknown bed subcommand %q", sub)
	}
}

func runVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	common := registerCommon(fs)
	if err := fs.Parse(args); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	r, err := common.load()
	if err != nil {
		return err
	}
	b, err := bed.Load(ctx, bed.Config{Name: r.name, StateDir: r.state})
	if err != nil {
		return err
	}
	if err := b.Verify(ctx); err != nil {
		return err
	}
	fmt.Printf("verified: bed %s carries the expected run id\n", b.Name)
	return nil
}

// runKubectl routes a kubectl invocation through the guarded path. It is the
// only way a caller reaches the cluster, so the guards (target refusal, verb
// allowlist, ownership) cannot be bypassed.
func runKubectl(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("kubectl", flag.ContinueOnError)
	common := registerCommon(fs)
	if err := fs.Parse(args); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	r, err := common.load()
	if err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return exitcode.Refusedf("kubectl needs arguments, e.g. get nodes")
	}
	b, err := bed.Load(ctx, bed.Config{Name: r.name, StateDir: r.state})
	if err != nil {
		return err
	}
	out, err := b.Guard.Kubectl(ctx, rest...)
	if err != nil {
		return err
	}
	_, _ = os.Stdout.Write(out)
	return nil
}

// runPolicy runs the admission-policy layer without a cluster.
//
// `test` drives the value grid through the reference evaluator, the compiled
// rego (gator) and the compiled Kyverno policy (the Kyverno CLI): three
// translations of one rule set, one set of hand-written expectations. `grid`
// writes the grid as manifests so a caller that is not Go can drive the SAME
// cases through a live API server.
func runPolicy(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("policy needs a subcommand: test or grid")
	}
	sub := args[0]
	fs := flag.NewFlagSet("policy "+sub, flag.ContinueOnError)
	configPath := fs.String("config", "", "path to the org config file")
	dir := fs.String("dir", "", "directory to write the grid into (grid)")
	name := fs.String("name", "", "bed name (verify)")
	stateDir := fs.String("state-dir", defaultStateDir(), "state directory (verify)")
	testDir := fs.String("test-dir", "test/chainsaw/policy", "directory of Chainsaw suites (verify)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	switch sub {
	case "verify":
		if *name == "" {
			return exitcode.Refusedf("--name is required")
		}
		b, err := bed.Load(ctx, bed.Config{Name: *name, StateDir: *stateDir})
		if err != nil {
			return err
		}
		chainsawBin, err := tools.Ensure(ctx, "chainsaw")
		if err != nil {
			return err
		}
		return policy.VerifyInCluster(ctx, policy.VerifyConfig{
			Guard:       b.Guard,
			Namespace:   bed.WorkloadNamespace,
			ChainsawBin: chainsawBin,
			Kubeconfig:  b.Guard.Kubeconfig(),
			Context:     "kind-" + *name,
			TestDir:     *testDir,
		})
	case "test":
		if *configPath == "" {
			return exitcode.Refusedf("--config is required")
		}
		cfg, err := config.Load(*configPath)
		if err != nil {
			return err
		}
		params := policy.Params{RegistryHost: cfg.RegistryHost}
		gatorBin, err := tools.Ensure(ctx, "gator")
		if err != nil {
			return err
		}
		kyvernoBin, err := tools.Ensure(ctx, "kyverno")
		if err != nil {
			return err
		}
		results, err := policy.RunOffline(ctx, policy.OfflineConfig{GatorBin: gatorBin, KyvernoBin: kyvernoBin}, policy.Rules(), params)
		if err != nil {
			return err
		}
		failed, invalid := false, false
		for _, r := range results {
			fmt.Println(r.Summary())
			if len(r.Failures) > 0 {
				failed = true
				fmt.Fprintln(os.Stderr, r.Evidence)
			}
			if r.Cases == 0 {
				invalid = true
			}
		}
		if failed {
			return fmt.Errorf("policy test: at least one engine disagreed with the grid")
		}
		if invalid {
			return exitcode.Invalidf("policy test: an engine produced no verdict for any case")
		}
		return nil
	case "grid":
		path := *dir
		if path == "" {
			var err error
			path, err = os.MkdirTemp("", "careenage-grid-")
			if err != nil {
				return fmt.Errorf("create grid dir: %w", err)
			}
		}
		cases, err := policy.WriteGrid(path)
		if err != nil {
			return err
		}
		fmt.Printf("%d cases written to %s\n", len(cases), path)
		for _, c := range cases {
			verdict := "admitted"
			if !c.Admitted {
				verdict = "denied by " + strings.Join(c.Rules, ", ")
			}
			fmt.Printf("  %-26s %s\n", c.Name, verdict)
		}
		return nil
	default:
		return exitcode.Refusedf("unknown policy subcommand %q", sub)
	}
}

// runTools installs the pinned external binaries careenage runs: gator and the
// Kyverno CLI (offline policy tests) and Chainsaw (declarative assertions).
// Each is verified against its SHA-256 pin before it is kept, and cached outside
// the repo, so no tool ever runs from an artifact nobody checked.
func runTools(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("tools needs a subcommand: install or list")
	}
	sub := args[0]
	fs := flag.NewFlagSet("tools "+sub, flag.ContinueOnError)
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	switch sub {
	case "install":
		names := fs.Args()
		if len(names) == 0 {
			names = tools.Names()
		}
		for _, n := range names {
			path, err := tools.Ensure(ctx, n)
			if err != nil {
				return err
			}
			fmt.Printf("%s\n", path)
		}
		return nil
	case "list":
		for _, n := range tools.Names() {
			pin, err := tools.PinFor(n)
			if err != nil {
				return err
			}
			ok, err := tools.Status(n)
			if err != nil {
				return err
			}
			state := "missing"
			if ok {
				state = "verified"
			}
			fmt.Printf("%-9s %-8s %-9s %s\n", pin.Name, pin.Version, state, tools.Path(pin.Name, pin.Version))
		}
		return nil
	default:
		return exitcode.Refusedf("unknown tools subcommand %q", sub)
	}
}

// commonFlags are shared by every subcommand.
type commonFlags struct {
	configPath string
	name       string
	stateDir   string
}

func registerCommon(fs *flag.FlagSet) *commonFlags {
	c := &commonFlags{}
	fs.StringVar(&c.configPath, "config", "", "path to the org config file")
	fs.StringVar(&c.name, "name", "", "bed name (overrides the bed spec's name)")
	fs.StringVar(&c.stateDir, "state-dir", defaultStateDir(), "state directory (0700, outside any git repo)")
	return c
}

// resolved is a loaded org config plus flags.
type resolved struct {
	cfg   *config.Config
	name  string
	state string
}

func (c *commonFlags) load() (*resolved, error) {
	if c.configPath == "" {
		return nil, exitcode.Refusedf("--config is required")
	}
	if c.name == "" {
		return nil, exitcode.Refusedf("--name is required")
	}
	cfg, err := config.Load(c.configPath)
	if err != nil {
		return nil, err
	}
	return &resolved{cfg: cfg, name: c.name, state: c.stateDir}, nil
}

// bedConfig combines the org config with the declarative bed spec. The spec
// describes topology; every org-specific value comes from the org config.
func (r *resolved) bedConfig(spec *bedspec.Spec, name, sourceDir string) (bed.Config, error) {
	expanded := spec.Expand(r.cfg.RegistryHost)
	expanded.Name = name
	var users []bed.ScopedUser
	for _, u := range spec.Emulator.IAM.Users {
		users = append(users, bed.ScopedUser{
			User:   emulator.IAMUser{Name: u.Name, PolicyName: u.Policy.Name},
			Policy: emulator.IAMPolicy{Name: u.Policy.Name, Document: u.Policy.Document},
		})
	}
	var adns []bed.Addon
	for _, a := range spec.Addons {
		adns = append(adns, bed.Addon{Name: a.Name, Credentials: a.Credentials})
	}
	pol, err := policyConfig(spec, r.cfg.RegistryHost)
	if err != nil {
		return bed.Config{}, err
	}
	return bed.Config{
		Name:          name,
		Spec:          expanded,
		LabelDomain:   r.cfg.LabelDomain,
		AccountID:     r.cfg.AccountID,
		Region:        r.cfg.Region,
		EmulatorImage: spec.Emulator.Image,
		IAMUsers:      users,
		Addons:        adns,
		Policy:        pol,
		SourceDir:     sourceDir,
		StateDir:      r.state,
	}, nil
}

// policyConfig resolves the bed's declared policy layer against the core rule
// set.
//
// A rule or engine that cannot be resolved is an error, never a skipped
// entry: a policy layer that silently installs fewer rules than the bed asked
// for is worse than one that refuses to install at all.
func policyConfig(spec *bedspec.Spec, registryHost string) (*bed.Policy, error) {
	if spec.Policy == nil {
		return nil, nil
	}
	out := &bed.Policy{Params: policy.Params{RegistryHost: registryHost}}
	for _, name := range spec.Policy.Rules {
		rule, err := policy.RuleByName(name)
		if err != nil {
			return nil, err
		}
		out.Rules = append(out.Rules, rule)
	}
	for _, name := range spec.Policy.Engines {
		out.Engines = append(out.Engines, policy.Engine(name))
	}
	return out, nil
}

func defaultStateDir() string {
	if v := os.Getenv("CAREENAGE_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".careenage")
	}
	return filepath.Join(home, ".careenage")
}

func usage() {
	fmt.Fprint(os.Stderr, `careenage - local replica of a production platform

Usage:
  careenage bed up   --config ORG.yaml --bed BED.yaml [--name NAME] [--source-dir DIR]
  careenage bed down --config ORG.yaml --name NAME
  careenage verify   --config ORG.yaml --name NAME
  careenage kubectl  --config ORG.yaml --name NAME [kubectl args...]
  careenage tools    install|list [TOOL...]
  careenage policy   test --config ORG.yaml
  careenage policy   grid [--dir DIR]
  careenage policy   verify --config ORG.yaml --name NAME [--test-dir DIR]

Exit codes: 0 pass, 1 fail, 2 baseline, 3 transient, 4 refused.
`)
}
