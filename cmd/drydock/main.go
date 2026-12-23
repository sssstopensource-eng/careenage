// Command drydock is the single binary that owns bed lifecycle, the guarded
// paths and the exit-code contract. Its exit codes are the contract CI depends
// on; see package exitcode.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/forrestthomas/drydock/internal/bed"
	"github.com/forrestthomas/drydock/internal/config"
	"github.com/forrestthomas/drydock/internal/exitcode"
	"github.com/forrestthomas/drydock/internal/substrate"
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
	workers := fs.Int("workers", 1, "number of worker nodes")
	minor := fs.String("minor", "1.37", "Kubernetes minor")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	cfg, err := common.load()
	if err != nil {
		return err
	}

	switch sub {
	case "up":
		b, err := bed.Up(ctx, cfg.bed(substrate.Spec{
			Minor:   *minor,
			Workers: *workers,
		}))
		if err != nil {
			return err
		}
		fmt.Printf("bed %s up: %d nodes, run id %s\n", b.Name, len(b.Identity.Nodes), b.Identity.RunID)
		return nil
	case "down":
		b, err := bed.Load(ctx, cfg.bed(substrate.Spec{}))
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
	cfg, err := common.load()
	if err != nil {
		return err
	}
	b, err := bed.Load(ctx, cfg.bed(substrate.Spec{}))
	if err != nil {
		return err
	}
	if err := b.Verify(ctx); err != nil {
		return err
	}
	fmt.Printf("verified: bed %s carries the expected run id\n", b.Name)
	return nil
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
	fs.StringVar(&c.name, "name", "", "bed name")
	fs.StringVar(&c.stateDir, "state-dir", defaultStateDir(), "state directory (0700, outside any git repo)")
	return c
}

// resolved is a loaded config plus flags.
type resolved struct {
	cfg    *config.Config
	name   string
	state  string
	common *commonFlags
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
	return &resolved{cfg: cfg, name: c.name, state: c.stateDir, common: c}, nil
}

func (r *resolved) bed(spec substrate.Spec) bed.Config {
	return bed.Config{
		Name:        r.name,
		Spec:        spec,
		LabelDomain: r.cfg.LabelDomain,
		AccountID:   r.cfg.AccountID,
		Region:      r.cfg.Region,
		StateDir:    r.state,
	}
}

func defaultStateDir() string {
	if v := os.Getenv("DRYDOCK_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".drydock")
	}
	return filepath.Join(home, ".drydock")
}

func usage() {
	fmt.Fprint(os.Stderr, `drydock - local replica of a production platform

Usage:
  drydock bed up   --config FILE --name NAME [--workers N] [--minor X.Y]
  drydock bed down --config FILE --name NAME
  drydock verify   --config FILE --name NAME

Exit codes: 0 pass, 1 fail, 2 baseline, 3 transient, 4 refused.
`)
}

// ensure errors.As is used (kept for future typed handling).
var _ = errors.As
