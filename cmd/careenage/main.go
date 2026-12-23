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

	"github.com/forrestthomas/careenage/internal/bed"
	"github.com/forrestthomas/careenage/internal/bedspec"
	"github.com/forrestthomas/careenage/internal/config"
	"github.com/forrestthomas/careenage/internal/emulator"
	"github.com/forrestthomas/careenage/internal/exitcode"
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
		b, err := bed.Up(ctx, r.bedConfig(spec, name))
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
func (r *resolved) bedConfig(spec *bedspec.Spec, name string) bed.Config {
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
	return bed.Config{
		Name:          name,
		Spec:          expanded,
		LabelDomain:   r.cfg.LabelDomain,
		AccountID:     r.cfg.AccountID,
		Region:        r.cfg.Region,
		EmulatorImage: spec.Emulator.Image,
		IAMUsers:      users,
		Addons:        adns,
		StateDir:      r.state,
	}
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
  careenage bed up   --config ORG.yaml --bed BED.yaml [--name NAME]
  careenage bed down --config ORG.yaml --name NAME
  careenage verify   --config ORG.yaml --name NAME
  careenage kubectl  --config ORG.yaml --name NAME [kubectl args...]
  careenage tools    install|list [TOOL...]

Exit codes: 0 pass, 1 fail, 2 baseline, 3 transient, 4 refused.
`)
}
