// Command careenage is the single binary that owns bed lifecycle, the guarded
// paths and the exit-code contract. Its exit codes are the contract CI depends
// on; see package exitcode.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/forrestthomas/careenage/internal/addons"
	"github.com/forrestthomas/careenage/internal/bed"
	"github.com/forrestthomas/careenage/internal/bedspec"
	"github.com/forrestthomas/careenage/internal/ci"
	"github.com/forrestthomas/careenage/internal/config"
	"github.com/forrestthomas/careenage/internal/emulator"
	"github.com/forrestthomas/careenage/internal/execx"
	"github.com/forrestthomas/careenage/internal/exitcode"
	"github.com/forrestthomas/careenage/internal/fidelity"
	"github.com/forrestthomas/careenage/internal/infra"
	"github.com/forrestthomas/careenage/internal/policy"
	"github.com/forrestthomas/careenage/internal/replay"
	"github.com/forrestthomas/careenage/internal/snapshot"
	"github.com/forrestthomas/careenage/internal/substrate/kind"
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
	case "registry":
		err = runRegistry(ctx, args[1:])
	case "cache":
		err = runCache(ctx, args[1:])
	case "snapshot":
		err = runSnapshot(ctx, args[1:])
	case "replay":
		err = runReplay(ctx, args[1:])
	case "ci":
		err = runCI(args[1:])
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

// runRegistry inspects and lints the fidelity registry.
//
// `lint` is the CI entry point: it validates the registry against its schema,
// applies the rules a schema cannot express, and - when a bed is named -
// recomputes every calibration hash from that bed. A stale calibration is a
// failure, because a claim calibrated against something else is not a claim
// about this bed.
func runRegistry(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("registry needs a subcommand: lint, show or calibrate")
	}
	sub := args[0]
	fs := flag.NewFlagSet("registry "+sub, flag.ContinueOnError)
	name := fs.String("name", "", "bed to calibrate against (lint, calibrate)")
	stateDir := fs.String("state-dir", defaultStateDir(), "state directory")
	registryPath := fs.String("registry", filepath.Join("fidelity", "registry.yaml"), "path to the fidelity registry")
	schemaPath := fs.String("schema", filepath.Join("fidelity", "schema.json"), "path to the registry schema")
	write := fs.Bool("write", false, "update the registry's calibration blocks in place (calibrate)")
	force := fs.Bool("force", false, "override the write gates: a canonical-bed mismatch and a dropped pin (calibrate --write)")
	root := fs.String("root", ".", "the repo root the registry's evidence paths are relative to (lint, calibrate --write)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	reg, err := fidelity.Load(*registryPath, *schemaPath)
	if err != nil {
		return err
	}
	switch sub {
	case "show":
		fmt.Print(fidelity.Summarise(reg))
		return nil
	case "lint":
		findings := fidelity.Lint(reg, *root)
		for _, f := range findings {
			fmt.Fprintf(os.Stderr, "%s: %s\n", f.ID, f.Problem)
		}
		if len(findings) > 0 {
			return fmt.Errorf("registry lint: %d findings", len(findings))
		}
		fmt.Printf("registry: %d checks satisfy the schema and the lint\n", len(reg.Checks))
		if *name == "" {
			fmt.Println("note: no --name given, so the calibration was not checked against a live bed")
			return nil
		}
		src, err := registrySource(ctx, *name, *stateDir)
		if err != nil {
			return err
		}
		drifts, err := fidelity.CheckCalibration(ctx, reg, src)
		if err != nil {
			return err
		}
		for _, d := range drifts {
			fmt.Fprintln(os.Stderr, d.String())
		}
		if len(drifts) > 0 {
			return fmt.Errorf("registry lint: %d calibration values no longer match bed %s", len(drifts), *name)
		}
		fmt.Printf("calibration: every recorded hash matches bed %s\n", *name)
		return nil
	case "calibrate":
		if *name == "" {
			return exitcode.Refusedf("--name is required")
		}
		src, err := registrySource(ctx, *name, *stateDir)
		if err != nil {
			return err
		}
		if err := fidelity.Recalibrate(ctx, reg, src); err != nil {
			return err
		}
		if *write {
			// The numbers are machine-written, so the gates around them are too.
			// Reload the file rather than copying in memory: Recalibrate mutates
			// the calibration maps in place, so a shallow copy would compare the
			// registry against itself.
			before, err := fidelity.Load(*registryPath, *schemaPath)
			if err != nil {
				return err
			}
			refusals := fidelity.CalibrationWriteRefusals(before, reg, *name, *root)
			if len(refusals) > 0 {
				// Say what is wrong either way: with --force it is the record of
				// what was overridden, and the commit message is the only place
				// that record can live.
				fmt.Fprintf(os.Stderr, "careenage: %d reason(s) not to write %s from bed %s:\n", len(refusals), *registryPath, *name)
				for _, r := range refusals {
					fmt.Fprintln(os.Stderr, "  "+r)
				}
				if !*force {
					return exitcode.Refusedf("refusing to overwrite %s; re-run with --force if the change is intended", *registryPath)
				}
				fmt.Fprintln(os.Stderr, "careenage: --force given, writing anyway")
			}
			if err := fidelity.WriteCalibration(*registryPath, reg); err != nil {
				return err
			}
			fmt.Printf("calibration: updated %s from bed %s\n", *registryPath, *name)
			return nil
		}
		raw, err := fidelity.Marshal(reg)
		if err != nil {
			return err
		}
		// Refreshing the numbers is mechanical; whether a claim is still
		// verified stays a human decision, and no tag is touched here.
		_, _ = os.Stdout.Write(raw)
		return nil
	default:
		return exitcode.Refusedf("unknown registry subcommand %q", sub)
	}
}

// registrySource builds a calibration source from a live bed.
func registrySource(ctx context.Context, name, stateDir string) (fidelity.LiveSource, error) {
	b, err := bed.Load(ctx, bed.Config{Name: name, StateDir: stateDir})
	if err != nil {
		return fidelity.LiveSource{}, err
	}
	minor, err := b.Minor(ctx)
	if err != nil {
		return fidelity.LiveSource{}, err
	}
	pins := map[string]string{
		"gatekeeper_chart": addons.GatekeeperChartVersion,
		"kwok_chart":       addons.KWOKChartVersion,
	}
	for _, tool := range tools.Names() {
		pin, err := tools.PinFor(tool)
		if err != nil {
			return fidelity.LiveSource{}, err
		}
		pins[tool] = pin.Version
	}
	// The backstop's image is built per bed, so its digest is the calibration
	// for careenage's own webhook code. A bed without a policy layer has none,
	// and then the pin is simply absent - which the lint reports as drift for
	// any check that recorded one.
	if id, err := fidelity.ImageDigest(ctx, policy.BackstopImageTag(name)); err == nil {
		pins["backstop_image"] = id
	} else {
		fmt.Fprintf(os.Stderr, "note: no %s image, so the backstop pin is not part of this calibration\n",
			policy.BackstopImageTag(name))
	}
	return fidelity.LiveSource{
		Guard:         b.Guard,
		MinorVersion:  minor,
		EmulatorImage: b.Emulator.ImageDigest(),
		PinSet:        pins,
	}, nil
}

// runCache inspects and fills the image cache.
//
// The cache belongs to the HOST, not to a bed, so this command needs no bed: it
// brings the cache up if it is not running and then reports or extends it.
func runCache(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("cache needs a subcommand: status or mirror-chart")
	}
	sub := args[0]
	fs := flag.NewFlagSet("cache "+sub, flag.ContinueOnError)
	from := fs.String("from", "", "Helm repository URL holding the chart (mirror-chart)")
	chart := fs.String("chart", "", "chart name in that repository (mirror-chart)")
	version := fs.String("version", "", "chart version (mirror-chart; default: whatever the repository calls latest)")
	to := fs.String("to", "careenage/charts", "path inside the cache to store the chart under (mirror-chart, verify-chart)")
	digest := fs.String("digest", "", "the chart digest to require (verify-chart)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	// Validate before doing anything else: a refused command must not leave a cache
	// running behind it.
	switch sub {
	case "mirror-chart":
		if *from == "" || *chart == "" {
			return exitcode.Refusedf("mirror-chart needs --from and --chart")
		}
	case "verify-chart":
		if *to == "" || *chart == "" || *version == "" || *digest == "" {
			return exitcode.Refusedf("verify-chart needs --to, --chart, --version and --digest")
		}
	case "status":
	default:
		return exitcode.Refusedf("unknown cache subcommand %q: status, mirror-chart or verify-chart", sub)
	}
	node, host, err := kind.EnsureCache(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "status":
		return cacheStatus(ctx, node, host)
	case "mirror-chart":
		return mirrorChart(ctx, *from, *chart, *version, *to, host)
	case "verify-chart":
		return verifyChart(ctx, *to, *chart, *version, *digest, host)
	default:
		return exitcode.Refusedf("unknown cache subcommand %q: status, mirror-chart or verify-chart", sub)
	}
}

// cacheStatus says where the cache is, where its storage lives, and what it holds.
func cacheStatus(ctx context.Context, node, host string) error {
	repos, err := cacheRepositories(ctx, host)
	if err != nil {
		return err
	}
	fmt.Printf("cache: nodes %s, host %s\n", node, host)
	fmt.Printf("storage: %s\n", kind.CacheDir())
	fmt.Printf("holding %d repositories:\n", len(repos))
	for _, r := range repos {
		fmt.Printf("  %s\n", r)
	}
	return nil
}

// cacheRepositories reads the cache's catalog.
func cacheRepositories(ctx context.Context, host string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/v2/_catalog", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cache catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cache catalog: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Repositories []string `json:"repositories"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("cache catalog: %w", err)
	}
	return out.Repositories, nil
}

// mirrorChart pulls a chart from a Helm HTTP repository once and stores it in the
// cache as an OCI artifact, then prints the reference and digest to pin.
//
// A Helm HTTP repository cannot be cached by a registry proxy: the proxy speaks
// the OCI distribution API, and a chart repository speaks an index file plus
// tarballs. Mirroring the chart in once is what makes a replay independent of that
// repository, and the digest is what makes the mirror an assertion rather than a
// hope - a tag in a cache can be replaced, a digest cannot.
func mirrorChart(ctx context.Context, from, chart, version, to, host string) error {
	work, err := os.MkdirTemp("", "careenage-chart-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	pull := []string{"pull", chart, "--repo", from, "-d", work}
	if version != "" {
		pull = append(pull, "--version", version)
	}
	if _, err := execx.Command(ctx, "helm", pull...); err != nil {
		return fmt.Errorf("helm pull %s from %s: %w", chart, from, err)
	}
	tarballs, err := filepath.Glob(filepath.Join(work, "*.tgz"))
	if err != nil {
		return err
	}
	if len(tarballs) != 1 {
		return fmt.Errorf("helm pull produced %d charts, want 1", len(tarballs))
	}

	repo := strings.Trim(to, "/")
	ref := "oci://" + host + "/" + repo
	out, err := execx.Command(ctx, "helm", "push", tarballs[0], ref, "--plain-http")
	if err != nil {
		return fmt.Errorf("helm push to %s: %w", ref, err)
	}
	artifact := helmDigest(string(out))
	// The pin is the CHART's own digest, not the OCI artifact's. helm push stamps a
	// timestamp into the artifact's config blob, so the artifact digest changes on
	// every push of a byte-identical chart - the same trap as an image ID, and the
	// reason fidelity.ImageDigest hashes layers instead. The artifact's LAYER is the
	// chart tarball, so the tarball's sha256 is both stable across mirrors and
	// verifiable from the cache.
	sum, err := fileSHA256(tarballs[0])
	if err != nil {
		return err
	}
	fmt.Printf("mirrored %s into %s\n\n", filepath.Base(tarballs[0]), ref)
	fmt.Printf("pin it with the CHART's digest (the same chart mirrors to the same digest):\n")
	fmt.Printf("  chart:\n    cache: %s/%s\n    version: %s\n    digest: %s\n",
		repo, chart, chartVersion(tarballs[0]), sum)
	if artifact != "" && artifact != sum {
		fmt.Printf("\n(the OCI artifact digest %s is NOT pinnable: helm stamps a timestamp into\nits config, so it differs on every push. Its layer digest is the one above.)\n", artifact)
	}
	return nil
}

// fileSHA256 hashes a file's content, the way a registry addresses a layer.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// verifyChart asserts that the chart the cache serves is the chart that was
// pinned: it reads the artifact's manifest and requires one of its LAYER digests
// to match, because the layer is the chart tarball.
//
// The artifact's own digest cannot be the pin - helm stamps a timestamp into its
// config, so it changes on every push - which is why this compares layers, and why
// mirror-chart will not print the artifact digest as something to pin.
func verifyChart(ctx context.Context, repo, chart, version, want, host string) error {
	layers, err := chartLayerDigests(ctx, host, repo, chart, version)
	if err != nil {
		return err
	}
	for _, got := range layers {
		if got == want {
			fmt.Printf("ok: %s/%s:%s carries the pinned chart digest %s\n", strings.Trim(repo, "/"), chart, version, want)
			return nil
		}
	}
	return fmt.Errorf("%s/%s:%s does not carry the pinned digest %s (its layers are %s)",
		strings.Trim(repo, "/"), chart, version, want, strings.Join(layers, ", "))
}

// chartLayerDigests reads a chart artifact's layer digests out of the cache.
func chartLayerDigests(ctx context.Context, host, repo, chart, version string) ([]string, error) {
	url := fmt.Sprintf("http://%s/v2/%s/%s/manifests/%s", host, strings.Trim(repo, "/"), chart, version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cache manifest: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cache manifest: HTTP %d for %s", resp.StatusCode, url)
	}
	var m struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("cache manifest: %w", err)
	}
	var out []string
	for _, l := range m.Layers {
		out = append(out, l.Digest)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cache manifest for %s has no layers", url)
	}
	return out, nil
}

// helmDigest pulls the digest out of helm push's report.
func helmDigest(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if _, after, ok := strings.Cut(line, "Digest:"); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// chartVersion reads the version helm recorded in the chart's filename,
// <name>-<version>.tgz.
func chartVersion(tarball string) string {
	base := strings.TrimSuffix(filepath.Base(tarball), ".tgz")
	if i := strings.LastIndex(base, "-"); i >= 0 {
		return base[i+1:]
	}
	return ""
}

// runSnapshot captures a manifest of a REAL environment and checks a bed
// against one for drift.
//
// `capture` is the ONLY command that touches a real kubeconfig context. It is
// gated by the org config's readOnlyContexts allowlist (an empty list refuses
// every context), it reads through a read-only guard (reads only, and never
// Secrets, pod specs or logs), and the manifest it writes is schema-validated
// and meant to be committed.
//
// `drift` compares a bed's served CRDs against a committed manifest - never
// against a live environment - and fails the run for any difference not covered
// by an allowlist entry that carries a reason.
func runSnapshot(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("snapshot needs a subcommand: capture or drift")
	}
	sub := args[0]
	fs := flag.NewFlagSet("snapshot "+sub, flag.ContinueOnError)
	common := registerCommon(fs)
	contextName := fs.String("context", "", "the real kubeconfig context to read; must be on readOnlyContexts (capture)")
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig holding the context (capture; default $KUBECONFIG or ~/.kube/config)")
	out := fs.String("out", "", "write the manifest here (capture; default stdout)")
	manifestPath := fs.String("manifest", "", "the manifest to compare against (drift; required)")
	schemaPath := fs.String("schema", filepath.Join("snapshot", "schema.json"), "the manifest schema (capture validates before writing, drift before reading)")
	allowPath := fs.String("allowlist", filepath.Join("snapshot", "drift-allowlist.yaml"), "the drift allowlist (drift)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	switch sub {
	case "capture":
		return runSnapshotCapture(ctx, common, *contextName, *kubeconfig, *out, *schemaPath)
	case "drift":
		return runSnapshotDrift(ctx, common, *manifestPath, *schemaPath, *allowPath)
	default:
		return exitcode.Refusedf("unknown snapshot subcommand %q", sub)
	}
}

func runSnapshotCapture(ctx context.Context, common *commonFlags, contextName, kubeconfig, out, schemaPath string) error {
	if common.configPath == "" {
		return exitcode.Refusedf("--config is required")
	}
	if contextName == "" {
		return exitcode.Refusedf("--context is required")
	}
	cfg, err := config.Load(common.configPath)
	if err != nil {
		return err
	}
	// The allowlist is the gate: an empty readOnlyContexts refuses every real
	// context, so careenage cannot reach a real cluster until an adopter says
	// which contexts are safe to read.
	if !cfg.ContextAllowed(contextName) {
		return exitcode.Refusedf("context %q is not on readOnlyContexts; a real context must be allowlisted before it can be read", contextName)
	}
	kcPath, err := resolveKubeconfig(kubeconfig)
	if err != nil {
		return err
	}
	guard := execx.New(kcPath, contextName).ReadOnly()
	m, err := snapshot.Capture(ctx, snapshot.LiveSource{Guard: guard, ContextName: contextName})
	if err != nil {
		return err
	}
	raw, err := snapshot.Marshal(m)
	if err != nil {
		return err
	}
	// Validate before writing, so a manifest that could never be read back is
	// never produced.
	if _, err := snapshot.Load(writeTemp(raw), schemaPath); err != nil {
		return fmt.Errorf("captured manifest does not satisfy the schema: %w", err)
	}
	if out == "" {
		_, _ = os.Stdout.Write(raw)
	} else if err := os.WriteFile(out, raw, 0o644); err != nil {
		return fmt.Errorf("write manifest %s: %w", out, err)
	}
	fmt.Fprintf(os.Stderr, "snapshot: context %s, %d CRDs, %d controllers, minor %s\n",
		m.Context, len(m.CRDs), len(m.Controllers), m.KubernetesMinor)
	return nil
}

func runSnapshotDrift(ctx context.Context, common *commonFlags, manifestPath, schemaPath, allowPath string) error {
	if manifestPath == "" {
		return exitcode.Refusedf("--manifest is required")
	}
	r, err := common.load()
	if err != nil {
		return err
	}
	manifest, err := snapshot.Load(manifestPath, schemaPath)
	if err != nil {
		return err
	}
	allow, err := snapshot.LoadAllowlist(allowPath)
	if err != nil {
		return err
	}
	b, err := bed.Load(ctx, bed.Config{Name: r.name, StateDir: r.state})
	if err != nil {
		return err
	}
	src := snapshot.LiveSource{Guard: b.Guard.ReadOnly(), ContextName: "kind-" + r.name}
	drifts, err := snapshot.Check(ctx, manifest, src, allow)
	if err != nil {
		return err
	}
	for _, d := range drifts {
		fmt.Fprintln(os.Stderr, d.String())
	}
	if unallowed := snapshot.Unallowed(drifts); len(unallowed) > 0 {
		return fmt.Errorf("drift: bed %s differs from %s in %d place(s) that are not allowlisted", r.name, manifestPath, len(unallowed))
	}
	if len(drifts) == 0 {
		fmt.Printf("drift: bed %s matches %s (%d CRDs)\n", r.name, manifestPath, len(manifest.CRDs))
	} else {
		fmt.Printf("drift: bed %s matches %s apart from %d allowlisted difference(s)\n", r.name, manifestPath, len(drifts))
	}
	return nil
}

// resolveKubeconfig finds the kubeconfig a real context lives in: the explicit
// path, else the first $KUBECONFIG entry, else ~/.kube/config.
func resolveKubeconfig(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if v := os.Getenv("KUBECONFIG"); v != "" {
		if parts := filepath.SplitList(v); len(parts) > 0 && parts[0] != "" {
			return parts[0], nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve kubeconfig: %w", err)
	}
	return filepath.Join(home, ".kube", "config"), nil
}

// writeTemp writes raw to a temporary file and returns its path. It is used to
// validate a captured manifest against the schema before it is written anywhere
// the caller chose.
func writeTemp(raw []byte) string {
	f, err := os.CreateTemp("", "careenage-manifest-*.yaml")
	if err != nil {
		return ""
	}
	_, _ = f.Write(raw)
	_ = f.Close()
	return f.Name()
}

// runReplay runs a platform change from ref A to ref B over the same state and
// reports whether anything broke or was recreated.
//
// `list` prints the replays this build ships. `run` materialises the two infra
// refs read-only, then drives the replay plugin's fixed hooks
// (baseline/apply/assertions) with probes through the apply and a bounded settle.
// A break or recreation is exit 1; a run that saw nothing is RUN INVALID (2); an
// unsafe Terraform ref is a refusal (4).
func runReplay(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("replay needs a subcommand: run or list")
	}
	sub := args[0]
	fs := flag.NewFlagSet("replay "+sub, flag.ContinueOnError)
	common := registerCommon(fs)
	pluginName := fs.String("replay", "helm", "the replay plugin: helm, terraform or topology")
	infraRepo := fs.String("infra", "", "path to the infra git repo (required for run)")
	fromRef := fs.String("from", "", "the from-ref (the last deployed revision)")
	toRef := fs.String("to", "", "the to-ref (the proposed revision)")
	interval := fs.Duration("interval", 2*time.Second, "how often probes sample the state")
	settle := fs.Duration("settle", 15*time.Second, "how long the state must be stable to be done")
	timeout := fs.Duration("timeout", 5*time.Minute, "bound on the apply and the settle")
	evidencePath := fs.String("evidence", "", "write the run's machine-readable evidence bundle here (run)")
	proof := fs.String("proof", "", "the proof this run is evidence for, e.g. test/integration/milestone5.sh; fills the bundle's claims (run)")
	registryPath := fs.String("registry", filepath.Join("fidelity", "registry.yaml"), "the fidelity registry to snapshot into the bundle (run)")
	schemaPath := fs.String("registry-schema", filepath.Join("fidelity", "schema.json"), "the registry's schema (run)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}

	switch sub {
	case "list":
		for _, n := range replay.Names() {
			fmt.Println(n)
		}
		return nil
	case "run":
		return runReplayRun(ctx, common, replayRunArgs{
			plugin: *pluginName, infraRepo: *infraRepo, fromRef: *fromRef, toRef: *toRef,
			interval: *interval, settle: *settle, timeout: *timeout,
			evidencePath: *evidencePath, proof: *proof,
			registryPath: *registryPath, schemaPath: *schemaPath,
		})
	default:
		return exitcode.Refusedf("unknown replay subcommand %q", sub)
	}
}

// replayRunArgs is what `replay run` was asked to do. It is a struct rather than
// a long argument list so the call site stays readable as the run grows.
type replayRunArgs struct {
	plugin       string
	infraRepo    string
	fromRef      string
	toRef        string
	interval     time.Duration
	settle       time.Duration
	timeout      time.Duration
	evidencePath string
	proof        string
	registryPath string
	schemaPath   string
}

func runReplayRun(ctx context.Context, common *commonFlags, a replayRunArgs) error {
	if a.infraRepo == "" {
		return exitcode.Refusedf("--infra is required")
	}
	if a.fromRef == "" || a.toRef == "" {
		return exitcode.Refusedf("--from and --to are required")
	}
	r, err := common.load()
	if err != nil {
		return err
	}
	plugin, err := replay.For(a.plugin)
	if err != nil {
		return exitcode.Refusedf("%v", err)
	}
	b, err := bed.Load(ctx, bed.Config{Name: r.name, StateDir: r.state})
	if err != nil {
		return err
	}

	// Materialise both refs read-only; the caller's working tree is untouched.
	fromDir, err := os.MkdirTemp("", "careenage-from-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(fromDir)
	toDir, err := os.MkdirTemp("", "careenage-to-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(toDir)
	if err := infra.Materialize(ctx, a.infraRepo, a.fromRef, filepath.Join(fromDir, "src")); err != nil {
		return err
	}
	if err := infra.Materialize(ctx, a.infraRepo, a.toRef, filepath.Join(toDir, "src")); err != nil {
		return err
	}

	// The run's own progress goes to the console AND to the bundle: an evidence
	// file that cannot explain itself is only half the artifact.
	log := &lineWriter{}
	out := io.MultiWriter(os.Stdout, log)
	env := replay.Env{
		Guard:     b.Guard,
		FromRef:   a.fromRef,
		ToRef:     a.toRef,
		FromDir:   filepath.Join(fromDir, "src"),
		ToDir:     filepath.Join(toDir, "src"),
		Namespace: bed.WorkloadNamespace,
		Context:   "kind-" + r.name,
		Log:       out,
	}
	obs := replay.KubectlObserver{Guard: b.Guard, Namespace: bed.WorkloadNamespace}
	started := time.Now().UTC()
	res, runErr := replay.Run(ctx, plugin, env, replay.Options{
		Observer: obs, Interval: a.interval, Settle: a.settle, Timeout: a.timeout, Log: out,
	})
	finished := time.Now().UTC()
	if res != nil {
		for _, d := range res.Diffs {
			fmt.Println("  " + d.String())
		}
		if len(res.Diffs) == 0 {
			fmt.Printf("replay %s: %s -> %s, no object changed (samples=%d)\n", plugin.Name(), a.fromRef, a.toRef, res.Samples)
		}
	}
	if a.evidencePath != "" {
		if err := writeEvidence(a, r.name, plugin.Name(), log.lines, res, runErr, started, finished); err != nil {
			// Losing the bundle does not change the verdict, so it is reported
			// and the run's own exit code is returned unchanged.
			fmt.Fprintf(os.Stderr, "careenage: could not write the evidence bundle: %v\n", err)
		} else {
			fmt.Printf("evidence: %s\n", a.evidencePath)
		}
	}
	return runErr
}

// lineWriter keeps a run's own progress lines so they can be embedded in the
// evidence bundle.
type lineWriter struct{ lines []string }

func (w *lineWriter) Write(p []byte) (int, error) {
	s := string(p)
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			w.lines = append(w.lines, s)
			break
		}
		w.lines = append(w.lines, s[:i])
		s = s[i+1:]
	}
	return len(p), nil
}

// writeEvidence renders the run's machine-readable bundle. It is written
// whatever the verdict: a run that failed is exactly the run whose evidence
// someone wants later, and a bundle that only exists on success is no use for
// auditing a red job.
func writeEvidence(a replayRunArgs, bedName, pluginName string, log []string, res *replay.Result, runErr error, started, finished time.Time) error {
	ev := replay.Evidence{
		Version:    replay.EvidenceVersion,
		Kind:       "replay",
		Bed:        bedName,
		Plugin:     pluginName,
		FromRef:    a.fromRef,
		ToRef:      a.toRef,
		Namespace:  bed.WorkloadNamespace,
		StartedAt:  started,
		FinishedAt: finished,
		Verdict:    replay.VerdictFor(runErr),
		Log:        log,
		Claims:     []replay.EvidenceClaim{},
		Registry:   replay.EvidenceRegistry{Checks: []replay.EvidenceCheck{}},
	}
	if res != nil {
		ev.Samples = res.Samples
		ev.Settled = res.Settled
		for _, d := range res.Diffs {
			ev.Diffs = append(ev.Diffs, replay.EvidenceDiff{Kind: string(d.Kind), Key: d.Key, Detail: d.Detail})
		}
	}
	// The registry snapshot is the numbers the run was measured against. A
	// registry that cannot be read is not a reason to lose the run's own
	// evidence, so it is recorded as absent rather than failing the run.
	if version, sources, err := evidenceSources(a.registryPath, a.schemaPath); err != nil {
		fmt.Fprintf(os.Stderr, "careenage: could not snapshot the registry for the bundle: %v\n", err)
	} else {
		ev.Registry, ev.Claims = replay.SnapshotRegistry(version, sources, a.proof)
	}
	return replay.WriteEvidence(a.evidencePath, ev)
}

// evidenceSources loads the fidelity registry and reduces each check to what the
// bundle records, so the replay package stays free of the registry's schema.
func evidenceSources(registryPath, schemaPath string) (int, []replay.EvidenceSource, error) {
	reg, err := fidelity.Load(registryPath, schemaPath)
	if err != nil {
		return 0, nil, err
	}
	out := make([]replay.EvidenceSource, 0, len(reg.Checks))
	for _, c := range reg.Checks {
		out = append(out, replay.EvidenceSource{
			ID:              c.ID,
			Tag:             string(c.Tag),
			Evidence:        c.Evidence,
			KubernetesMinor: c.CalibratedAgainst.KubernetesMinor,
			Emulator:        c.CalibratedAgainst.Emulator,
			Pins:            c.CalibratedAgainst.Pins,
			CRDs:            c.CalibratedAgainst.CRDs,
		})
	}
	return reg.Version, out, nil
}

// runCI runs the CI adapter conformance check.
//
// careenage ships two CI adapters - a GitHub Action and a GitLab CI component.
// They are not two implementations: they declare the same inputs and both invoke
// the one shared body (ci/adapter.sh), so a careenage command means the same
// thing on either runner. `conform` checks the real files against that contract,
// so an adapter that grew logic of its own, dropped an input or stopped
// delegating fails instead of drifting quietly.
func runCI(args []string) error {
	if len(args) == 0 {
		return exitcode.Refusedf("ci needs a subcommand: conform")
	}
	sub := args[0]
	fs := flag.NewFlagSet("ci "+sub, flag.ContinueOnError)
	dir := fs.String("dir", ".", "the repo root holding the adapters")
	if err := fs.Parse(args[1:]); err != nil {
		return exitcode.Refusedf("%v", err)
	}
	switch sub {
	case "conform":
		findings, err := ci.Conform(*dir)
		if err != nil {
			return err
		}
		for _, f := range findings {
			fmt.Fprintln(os.Stderr, f.String())
		}
		if len(findings) > 0 {
			return fmt.Errorf("ci conform: %d finding(s)", len(findings))
		}
		fmt.Printf("ci: the adapters conform (one shared body %s, %d shared inputs)\n",
			ci.Entrypoint, len(ci.SharedInputs))
		return nil
	default:
		return exitcode.Refusedf("unknown ci subcommand %q", sub)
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
  careenage registry lint [--name NAME] | show | calibrate --name NAME
  careenage snapshot capture --config ORG --context CTX [--kubeconfig KC] [--out FILE]
  careenage snapshot drift   --config ORG --name NAME --manifest FILE [--allowlist FILE]
  careenage replay list
  careenage replay run --config ORG --name NAME --infra REPO --from REF --to REF [--replay helm|terraform|topology]
  careenage ci         conform [--dir DIR]

Exit codes: 0 pass, 1 fail, 2 baseline, 3 transient, 4 refused.
`)
}
