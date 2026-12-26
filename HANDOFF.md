# HANDOFF — careenage

Entry point for a new session. Read this first, then `goal.md` (the authoritative
spec). v1 is milestones 1-7, and all of them are done; see `## v1 is complete`.

## What this is

`careenage` is an open-source, high-fidelity **local replica of a production
Kubernetes + AWS platform**: kind clusters + KWOK fake nodes + the floci AWS
emulator, so platform guardrails can be proven locally and a platform change can
be replayed before it reaches a real environment.

- Repo root: `/Users/forrestthomas/Projects/careenage`
- Go module: `github.com/forrestthomas/careenage` (MIT)
- Spec: `goal.md` (milestones, principles, settled decisions — do not reopen
  settled decisions without the maintainer)
- Public repos:
  - https://github.com/sssstopensource-eng/careenage
  - https://gitlab.com/sssst.open.source/careenage

## Where things stand

Milestones **1, 2, 3, 4, 5, 6 and 7 are complete and proven green** (see
`## Proofs`), so **v1 is complete**. `main` on both remotes carries milestones
1-7. The post-v1 work — the adversarial review's tranches — is on
`adversarial-review-tranches-0-1` (see `## What the adversarial review added`).

Next work goes on a new branch off `main` and lands via PR.

## v1 is complete; what comes next

`goal.md`'s milestones 1-7 are all done. The work after v1 is the plugins the
goal names as post-v1, and it should reuse what exists rather than adding a
second mechanism:

- **Crossplane and Istio replays** - `internal/replay` already runs a platform
  change from ref A to ref B over the same state with probes and a bounded
  settle, so a new replay is a plugin (baseline / apply / assertions), not a new
  harness.
- **Further add-ons and engines** - `internal/addons` installs through the one
  guarded helm path and `internal/policy` compiles one rule set per engine, so a
  new add-on or engine follows an existing seam.
- **Nothing in v1 is left half-built.** If a post-v1 change needs code copied
  from another bed or replay, move that code into the core (goal.md's
  architecture rule).

The non-goals are still non-goals: careenage does not replace staging, does not
emulate AWS itself, and is not an interactive developer playground.

## What the adversarial review added (post-v1, on a branch)

`docs/ADVERSARIAL-REVIEW.md` is a full read of the core that found ten holes and
a set of research briefs. Eight needed no research and are fixed, in two
tranches, each with a test where a test applies:

- **F1** the four-point check is enforced in the guard's path, not in
  `bed.Load`: `execx.LiveCheck`/`WithLiveCheck` run before every guarded
  kubectl/helm invocation, reads included, and `bed.identityCheck` is the same
  check in `Up`, `Load` and `Verify`. `ReadOnly()` clears it (a real context has
  no run identity).
- **F2** the forbidden-flag list refuses every TLS-weakening or trust-anchor
  flag. **F4** scrub drops the other clouds' credential prefixes. **F5** kind's
  wait-for-ready is bounded. **F8** the adapter builds from source when `go.mod`
  is present (`CAREENAGE_USE_LOCAL_BIN=1` opts back into the fast loop).
  **F10** the README's status is current. **F11** a reachable vulnerability
  (`GO-2026-7051`, via `x/net`) was fixed and the module tidied.
- **F9** CI is three jobs: `verify` (gofmt, `go mod tidy -diff`, build, vet,
  tests, govulncheck, `ci conform`, `registry lint`), a 7-way `proofs` matrix on
  push and nightly with per-job timeouts and uploaded logs, and `adapters`
  (the shipped Action dogfooded via `uses: ./`). All action refs are SHA-pinned.
- **F3** `internal/policy` refuses a Chainsaw suite whose steps would delete,
  exec, run a command or a script: the guard owns the target and the verb
  allowlist, but Chainsaw's own steps do not, so the shipped suites are held to
  the guard's standard by `CheckChainsawSuites`. The `guard-refuses-delete`
  claim now states that scope instead of reading as unconditional.
- **F6** `replay run --evidence PATH` writes one machine-readable bundle per
  run: the refs, samples, settle result, diffs, the run's own log, the registry
  claims the run is evidence for (`--proof PATH` fills them) and a snapshot of
  the registry it was measured against. The bundle is written whatever the
  verdict, and the adapters expose the path as an `evidence` output so CI can
  upload it.
- **R6 and R9's mechanical recommendations** (see `docs/research/`):
  `.github/dependabot.yml` with grouped k8s.io/golang-x/aws and actions updates;
  a `staticcheck` step in the `verify` job; the `calibrate --write` gates (the
  canonical bed, a dropped pin, an introduced lint finding) over an atomic write;
  and an evidence-existence rule in the registry lint.

Still open: **F7** (real-environment dry-run agreement — needs a real cluster,
a policy question rather than a research one) and the remaining research briefs
(R1–R5, R8; R6, R7 and R9 are delivered under `docs/research/`).

## What milestone 7 added

- `ci/adapter.sh` - the ONE body both CI adapters invoke. It runs the CLI with
  the arguments it is given and passes the exit code through; the one rule it
  owns is the contract's own: Transient (3) is the only code CI may retry, so it
  is retried exactly once and every other code is final. It splices the common
  flags BEFORE a literal `--` (kubectl separates the CLI's flags from its own
  arguments with `--`), and writes its code to GitHub's `$GITHUB_OUTPUT` and/or
  GitLab's dotenv report.
- `action.yml` (repo root) - a reusable GitHub Action: one composite step, and
  nothing else.
- `templates/careenage.yml` - a GitLab CI component: one `script` entry, no
  `before_script`/`after_script`.
- `internal/ci` + `careenage ci conform` - the conformance check: both adapters
  must declare the same inputs and delegate to the one body, with no logic of
  their own (no extra step, no `&&`/`||`/`;`, no `before_script`).
- `test/integration/milestone7.sh` - the proof: the conformance check with its
  negative controls, the exit-code contract driven through a stub, the shared
  body run against a live fixture bed through both platforms' output paths, and
  the getting-started path timed.
- `.github/workflows/ci.yml` - careenage's own CI (on GitHub), thin: it runs the
  same CLI and uses this repo's Action for the bed-dependent steps.
- `docs/GETTING-STARTED.md` and `docs/CI.md` - the fresh-clone guide (under 15
  minutes, and the proof times it) and the adapter usage.
- Two new registry claims (30 -> 32).

## What milestone 6 added

- `internal/bedspec` — a bed may declare `role: kwok` nodes (zones and taints
  like any other node). They are no longer refused at load time. A bed that
  declares ONLY simulated nodes is still refused (no worker).
- `internal/substrate` — a third node role, `RoleKWOK`, plus the `AddNodes`
  method: a simulated node is a `Node` OBJECT, not a container, so the substrate
  materialises it inside the cluster (idempotently), labelled with the declared
  zone and `careenage.io/node-type: kwok`, and waits, bounded, for it to be
  Ready. `Identity` now reads the node list from the API SERVER (so simulated
  nodes are included in the guard's node set).
- `internal/addons` — a `kwok` installer (the controller chart + the
  `stage-fast` chart, both pinned at `KWOKChartVersion`, `hostNetwork=true` for
  kind). The controller alone does nothing without the stage policies.
- `internal/bed` — the lifecycle installs the KWOK controller automatically
  whenever a bed declares simulated nodes (deduped, so listing it as an add-on
  is harmless), materialises the nodes, then re-reads and re-saves the identity
  so the node set is final.
- `internal/replay` — a `topology` plugin: a rollout that spreads one pod per
  zone and REQUIRES that many eligible zones (`minDomains`), reading the zones
  and the pod placement from the live cluster in its assertions. The same
  rollout on a bed without the simulated zone cannot place its last replica.
- The replay framework: probes now take **one sample before the apply** (a fast
  apply is no longer "saw nothing"), and the settle's wait is bounded by the
  run's own timeout (a large `--interval` can no longer make a settle block past
  its deadline).
- `cmd/careenage` — `--replay topology`; the calibration pin set gained
  `kwok_chart`, and three new registry claims (27 → 30).
- `configs/kwok-bed.yaml` — the example mixed kind + KWOK bed.
- `test/replay/topology/` — the rollout declaration the topology replay reads.
- `test/integration/milestone6.sh` — the proof.

## What milestone 5 added

- `internal/infra` — reads the infra repo: `ExtractDir` parses every `*.tf` with
  `hashicorp/hcl` (never a regex) for `required_version`, the backend, provider
  version constraints and module sources; `Materialize` reads a ref out of a git
  repo with `git archive` (never touching the working tree); `RefuseRealCloud`
  refuses Terraform that could reach a real cloud (a non-local backend, or a cloud
  provider with no endpoint override).
- `internal/replay` — the framework: `Object`/`State`/`Compare` (by UID,
  generation, content hash), `ObjectHash` (strips volatile fields),
  `KubectlObserver`, `Probe`s through the apply, `Run` (baseline → apply → settle
  → assertions, with `RUN INVALID`), and the `Plugin` interface + registry.
- The replay plugins: `helm` (the reference replay; chart source/version/values
  come from the infra refs; optional Chainsaw assertions) and `terraform` (gated
  by `RefuseRealCloud`, applied through the guarded path).
- `cmd/careenage` — `replay list` and `replay run`.
- `test/replay/{fixture,tf-unsafe}` — the reference chart + its `replay/helm.yaml`,
  and an unsafe Terraform ref.
- `test/integration/milestone5.sh` — the proof.
- Four new registry claims (23 → 27).

## What milestone 4 added

- `internal/snapshot` — the environment snapshot and the drift check:
  - `Capture` reads a real environment through a read-only guard and refuses a
    capture that saw no CRDs or no nodes.
  - `Controllers` fingerprints each CRD's controller by its schema hash.
  - `Check` compares a bed against a manifest; `Allowlist` (loaded with a required
    reason per entry) turns an accepted difference green; `Unallowed` decides the
    exit.
  - `Load`/`Marshal` — a versioned, schema-validated manifest; an unknown version
    is refused, not parsed best-effort.
- `internal/fidelity` — `CRDSchemaHash` and `CRDInfosFromList`, the ONE definition
  of a CRD fingerprint, now shared by the registry's calibration and the snapshot.
  `ValidateAgainstSchema` is exported and reused for the manifest.
- `internal/execx` — `Guard.ReadOnly()`: a guard for a real context that admits
  reads only, drops the ownership checker (so no write can be proven), and refuses
  reads of Secrets, pods and PDBs whatever the verb.
- `cmd/careenage` — `snapshot capture` (gated by `readOnlyContexts`; an empty
  allowlist refuses every context) and `snapshot drift`.
- `snapshot/{schema.json,example-manifest.yaml,drift-allowlist.yaml}`.
- `test/integration/milestone4.sh` — the proof.
- Four new registry claims (19 → 23).

## What the stale-kubeconfig fix added (on `main`)

A command against a bed that no longer exists now refuses with exit 4 and tells
"no such bed" (no local state) from "stale state" (identity present, cluster
gone). Root cause: kind's `kubeconfig.RemoveKIND` removes the cluster from a
kubeconfig by **rewriting** the file, so a kubeconfig whose only entry was the bed
survived as a 28-byte husk that read as client-go's "no configuration has been
provided" (exit 1). `bed.Load` now checks the substrate's `Exists`; the kind
substrate removes the kubeconfig on destroy; `Down` and `Up`'s rollback clear the
bed's local state. Pinned by `internal/bed/load_test.go`.

## Layout

```
cmd/careenage             CLI + exit-code contract
cmd/careenage-webhook     the fail-closed admission webhook a bed runs in-cluster
internal/exitcode         the one exit-code contract (0/1/2/3/4)
internal/ci               the CI adapter contract + the conformance check
internal/config           org config (all org-specific values)
internal/bedspec          declarative bed spec (topology only)
internal/scrub            env scrubbing for every child process
internal/guard            run identity + four-point pre-write check
internal/execx            the one guarded kubectl/helm path (+ ReadOnly for real contexts)
internal/substrate        Substrate interface (+ kind implementation: KWOK nodes, the image cache)
internal/cache            our side of the cache: chart refs and the digest check
internal/emulator         emulator seam (+ floci implementation, IAM provisioning)
internal/addons           ACK + kro + Gatekeeper + KWOK installers
internal/policy           rule set, engine translations, value grid, backstop, verify
internal/fidelity         fidelity registry: schema, lint, calibration, CRD hashing
internal/snapshot         environment snapshot (read-only capture) + the drift check
internal/infra            read the infra repo (HCL) + refuse cloud-reaching Terraform
internal/replay           replay framework: state, probes, comparison, plugins, evidence bundle
internal/tools            pinned testers (gator, Kyverno CLI, Chainsaw)
internal/bed              bed lifecycle (incl. the policy layer install)
configs/example-org.yaml  example org config (fictional "acme")
configs/example-bed.yaml  example bed spec (milestones 1-2)
configs/policy-bed.yaml   bed with the admission-policy layer
configs/kwok-bed.yaml     a mixed kind + KWOK bed (declared node topology)
fidelity/schema.json      the registry's contract
fidelity/registry.yaml    what the replica claims, and what each claim is worth
snapshot/schema.json      the snapshot manifest's contract
snapshot/example-manifest.yaml  an example committed snapshot
snapshot/drift-allowlist.yaml   accepted drift, each entry with a reason
test/chainsaw/policy      declarative assertions run against a live bed
test/replay               the reference replay's chart, config and tf fixture
test/replay/topology      the topology rollout's declaration (milestone 6)
test/integration/*.sh     milestone proofs
test/integration/cache-verify.sh  the image cache's node-side check (see below)
test/integration/cache-chart-replay.sh  a replay installing a cached, pinned chart
ci/adapter.sh             the ONE body both CI adapters invoke
action.yml                the reusable GitHub Action (a thin wrapper)
templates/careenage.yml   the GitLab CI component (a thin wrapper)
.github/workflows/ci.yml  careenage's own CI (on GitHub)
.github/dependabot.yml   grouped dependency updates (read its header: the
                          kubernetes group is the one that invalidates calibration)
docs/ADVERSARIAL-REVIEW.md  the v1 review, its findings and the tranches
docs/research/            the research briefs the review set (R6, R7, R9 so far)
docs/GETTING-STARTED.md   from a fresh clone to a running bed
docs/CI.md                how to use the two adapters
docs/DESIGN.md            why each principle exists
docs/KNOWN-LIMITS.md      what the replica does not reproduce
```

## Verify from a cold start

Nothing above should be taken on trust: the whole point of this project is that a
pass has evidence behind it. From a clean checkout of the branch:

```sh
go build ./... && go vet ./... && go test ./...     # fast; no cluster needed
go build -o careenage ./cmd/careenage
./careenage ci conform                              # the adapters delegate to one body
./careenage registry lint                              # the registry satisfies its schema and lint

bash test/integration/milestone1.sh                 # ~4 min
bash test/integration/milestone2.sh                 # ~10 min
bash test/integration/milestone3.sh                 # ~12 min
bash test/integration/milestone4.sh                 # ~6 min
bash test/integration/milestone5.sh                 # ~10 min
bash test/integration/milestone6.sh                 # ~10 min
bash test/integration/milestone7.sh                 # ~4 min
```

Each prints `MILESTONE n PROOF: GREEN` and exits 0, and each ends by destroying
its bed. `go test` runs the policy differential against gator and the Kyverno CLI
when they are installed (`careenage tools install`), and skips those tests when
they are not.

## Build, test, run

```sh
./careenage bed up   --config configs/example-org.yaml --bed configs/example-bed.yaml --name bed1
./careenage verify   --config configs/example-org.yaml --name bed1
./careenage kubectl  --config configs/example-org.yaml --name bed1 -- get nodes
./careenage bed down --config configs/example-org.yaml --name bed1

# The policy layer (builds the backstop webhook's image per bed).
./careenage tools install
./careenage bed up        --config configs/example-org.yaml --bed configs/policy-bed.yaml --name bed3
./careenage policy test   --config configs/example-org.yaml
./careenage policy verify --config configs/example-org.yaml --name bed3
./careenage registry lint --name bed3
./careenage bed down      --config configs/example-org.yaml --name bed3

# The snapshot + drift. The snapshot is the ONLY command that touches a real
# context; it is gated by readOnlyContexts (empty = no real access at all).
./careenage snapshot capture --config configs/example-org.yaml --context acme-staging-admin --out snapshot/manifest.yaml
./careenage snapshot drift   --config configs/example-org.yaml --name bed4 --manifest snapshot/manifest.yaml

# The replay framework. It applies an infra repo's ref A then ref B over the same
# state and reports whether anything broke or was recreated. --evidence writes the
# machine-readable bundle (the refs, samples, diffs, the run's log, the registry
# snapshot and the claims the run backs); --proof names the proof the run is.
./careenage replay list
./careenage replay run --config configs/example-org.yaml --name bed5 \
  --infra /path/to/infra --from REF_A --to REF_B --replay helm \
  --evidence /tmp/evidence.json --proof test/integration/milestone5.sh

# The topology replay: a rollout that depends on the cluster's node topology. It
# reads the zones from the live cluster, so it passes only with the declared
# topology (see configs/kwok-bed.yaml) and fails without it.
./careenage bed up --config configs/example-org.yaml --bed configs/kwok-bed.yaml --name bed6
./careenage replay run --config configs/example-org.yaml --name bed6 \
  --infra /path/to/infra --from REF_A --to REF_B --replay topology

# The CI adapters. `ci conform` checks that the GitHub Action and the GitLab CI
# component still delegate to the one shared body with the same inputs.
./careenage ci conform
```

State (run identity, kubeconfigs, rendered objects) lives outside the repo,
default `~/.careenage`, override with `CAREENAGE_HOME`. Pinned testers live in
`$CAREENAGE_TOOLS` (default `~/.careenage/tools`) so they are cached across beds.

## The image cache

Every bed pulls images and charts from registries careenage does not control, and
that dependence has a receipt: a chart fetch from a public registry once came back
429 in CI, where it read as a proof failure rather than a third party being busy.
One zot instance per HOST answers it — not one per bed, because a cache that dies
with the bed caches nothing. `internal/substrate/kind/cache.go` runs it, and the
cluster config points every node's containerd at it (the `registries.mirror` flag).

- **Storage and config**: `<CAREENAGE_CACHE|~/.careenage/cache>`, deliberately NOT
  under the bed state. `CAREENAGE_HOME` is a fresh mktemp directory per proof run,
  so a cache derived from it would start empty every run and still report that it
  started — and a cache that caches nothing looks exactly like one with nothing to
  cache. The tools directory has the same shape, for the same reason.
- **It outlives what it serves.** `bed down` removes the bed and leaves the cache
  running; the check in `cache-verify.sh` leaves 124 MB of storage and the catalog
  in place for the next bed.
- **Inspect it**: `docker port careenage-cache 5000/tcp` for the loopback endpoint,
  `curl http://<endpoint>/v2/_catalog` for what it holds, `docker logs
  careenage-cache` for what it fetched, `du -sh ~/.careenage/cache` for the size.
- **Clear it**: `docker rm -f careenage-cache && rm -rf ~/.careenage/cache`. The
  next `bed up` recreates both.
- **It is a cache, not a gate.** containerd falls back to the upstream when a
  mirror miss returns 404, so a cold or stopped cache costs a pull rather than
  failing the bed.
- **On a CI runner it starts warm.** A fresh runner has an empty cache, so the
  `proofs` and `adapters` jobs restore `~/.careenage/cache` from the Actions cache
  before they run (`actions/cache`, keyed by run and milestone so every run saves
  a fresh entry and `restore-keys` read the previous one for that milestone). That
  turns "a repeat pull is free" into "the first pull is free too". An evicted or
  missing entry costs a pull and nothing else, because the cache stays a cache and
  never a gate. milestone 3 also caches its pinned testers (`~/.careenage/tools`)
  the same way: they are pinned, so a fresh download is pure cold-start cost.
- **HTTP-only charts are mirrored in once, then pinned by digest.** A chart
  repository cannot be cached by the registry proxy: the proxy speaks the OCI
  distribution API, and a chart repo speaks an index file plus tarballs. So
  `careenage cache mirror-chart --from <repo-url> --chart <name> [--version v]`
  pulls the chart once and pushes it into the cache as an OCI artifact, printing the
  digest to pin, and `careenage cache verify-chart --to <path> --chart <name>
  --version <v> --digest <sha256:…>` asserts that the cached artifact still carries
  it (exit 1 when it does not, so it is usable as a gate).
- **Pin the CHART's digest, never the OCI artifact's.** helm stamps a timestamp into
  the artifact's config blob, so the artifact digest differs on every push of a
  byte-identical chart — the same chart mirrored twice gave `395c035e…` then
  `f32cdec3…` — while the chart's own digest held at `bba8762b…`. The artifact's
  *layer* is the chart tarball byte for byte, which is what makes the chart digest
  both stable and checkable. It is the same distinction as `fidelity.ImageDigest`
  against an image ID, and it is why `mirror-chart` labels the artifact digest as
  not pinnable rather than printing it beside the one that is.
- **A replay installs a cached chart with `chart.cache`** (`internal/replay/helm.go`):

  ```yaml
  chart:
    cache: careenage/charts/crossplane   # exactly as `cache mirror-chart` printed it
    version: "2.5.0"
    digest: sha256:bba8762b…            # required: a tag in a store can be replaced
  ```

  The reference resolves to `oci://<cache endpoint>/<path>` and is installed with
  `--version` and `--plain-http`; the digest is asserted *before* the install, so a
  cache holding a different artifact fails the run instead of installing it. The
  endpoint reaches the plugin as `Env.CacheEndpoint`, filled in by the CLI, so the
  replay package never learns what runs the cache.

Traps, all of them found by running it rather than reading about it:

- **`http.compat: ["docker2s2"]` is required.** Without it zot rejects Docker
  schema-2 manifests — every image Docker Hub serves — and reports only `manifest
  invalid`, naming neither the format nor the fix.
- **Paths are host-prefixed** (`/<upstream host>/<repo>`), so two upstreams can hold
  the same repository path without one answering for the other, and one layout
  serves node pulls, host pulls and OCI charts.
- **An upstream's mirror endpoint carries the host**: `http://careenage-cache:5000/v2/<host>`.
  containerd appends `/v2` only to an endpoint whose path is empty, and the cache
  stores each upstream under its own prefix, so a bare `host:5000` would ask for a
  path the cache does not serve. zot's own containerd documentation uses this form.
- **It binds loopback only, on an ephemeral port**: it holds whatever the beds
  pulled, and a fixed port would collide with a developer's own registry.
- **It is pinned by digest** (`v2.1.24@sha256:9988964dc3f7…`), because it stands in
  the path of every byte a bed pulls.
- **A restored storage directory is a working cache, and a cold one starts where
  it left off.** The Actions cache step simply swaps the directory's contents and
  the container starts against them; verified by saving `~/.careenage/cache`,
  removing the container, restoring the directory and confirming a cold container
  still serves every repository it held. A cache key, though, is IMMUTABLE - a
  fixed key saves once and never refreshes - which is why the key carries the run
  id: each run writes a new entry and `restore-keys` read the previous one for that
  milestone, and the entries age out under GitHub's per-repo limit. **Both the key
  and the restore-key stay per-milestone.** An unprefixed fallback restore-key (a
  shared pool) was tried and removed: it restores the NEWEST entry of the pool, and
  the newest was a milestone whose bed pulls nothing (a 951-byte entry), so jobs
  holding a 119 MB cache of their own restored the empty one instead. A milestone
  whose bed pulls nothing just stays cold, which costs nothing because it pulls
  nothing. On a restored (large) directory zot spends a moment deduping blobs at
  startup before it answers (a few seconds for ~124 MB), which is a pre-existing
  window and well inside what `bed up` takes.
- **zot runs as ROOT, and an Actions cache runs as the runner user.** On a
  native-Docker runner the storage zot writes is root-owned `0700`/`0600` and the
  cache action cannot read it, so the SAVE fails with `permission denied` and
  leaves *no* cache entry while the step still reads as success - a green step
  that did nothing. Docker Desktop remaps the bind mount to the host user, so it
  never bites locally. The CI jobs hand the tree to the runner uid in an
  `if: always()` step (a normal step, because post actions run last and would be
  too late). Tell "saved" from "looked like it saved" with `gh cache list`.

## Proofs

All seven are shell scripts; each needs Docker running and `kind`, `kubectl`,
`helm`, `go` on PATH (milestones 1 and 2 also use `aws`; milestones 2, 4 and 6
also use `jq` and `ruby`; milestones 5 and 6 also use `git`). Most create real
clusters and are slow; milestone 7 creates one small cluster.
```sh
test/integration/milestone1.sh   # guarded bed: verify 0; foreign-namespace write,
                                 # delete, caller --context, foreign cluster -> 4
test/integration/milestone2.sh   # ACK s3/iam/sqs + kro reconcile against floci;
                                 # scoped SQS user allowed in-grant, denied outside
test/integration/milestone3.sh   # offline differential (gator + Kyverno CLI), the
                                 # policy bed, the grid through the API server,
                                 # Chainsaw, the fail-open/fail-closed scenario, and
                                 # the registry lint + its tampered-value control
test/integration/milestone4.sh   # a read-only capture from a stand-in context and
                                 # controller fingerprinting; drift green; a changed
                                 # schema and a phantom CRD -> red; an allowlisted
                                 # difference -> green; a non-allowlisted context -> 4;
                                 # a reasonless allowlist entry -> refused
test/integration/milestone5.sh   # a Helm replay from-ref -> to-ref over the same
                                 # state; a values-only change -> green; a rename
                                 # (which removes the old objects) -> red (exit 1);
                                 # an unsafe Terraform ref -> refused (exit 4)
test/integration/milestone6.sh   # a mixed kind+KWOK bed reproduces its declared
                                 # topology (4 nodes, zones a,b,c, a Ready
                                 # simulated node); a rollout that spreads one pod
                                 # per zone completes and reaches a simulated
                                 # node; the SAME rollout on a bed without the
                                 # simulated zone cannot place its last replica
                                 # -> red (exit 1)
test/integration/milestone7.sh   # both CI adapters conform to one shared body;
                                 # the shared body passes the exit code through
                                 # against a live bed in each platform's output
                                 # shape; Transient (3) is retried once and a
                                 # refusal (4) is not; a tampered adapter -> red
                                 # (exit 1); the getting-started path is timed
```

## Environment prerequisites

- **Docker Desktop running** (kind needs it). Its VM has a memory cap, and that
  cap is what limits concurrent beds: one bed is comfortable, two is not always.
- Tools: `go` (1.24+), `kind`, `kubectl`, `helm`, `aws`, `git`, `jq`, `ruby`,
  `gitleaks`, `glab`.
- **`kind` must be the version `go.mod` builds against** (`sigs.k8s.io/kind`,
  v0.33.0 at the time of writing). A bed's cluster is created through kind as a
  LIBRARY, while `kind load docker-image` runs the BINARY on PATH; an older binary
  cannot load an image into a node image a newer library created, and it fails
  with `unknown containerd config version: 4 (supported versions: 2 and 3)`. The
  error now names the version difference. CI pins the action to match; locally,
  `kind version` should.
- **The KWOK bed needs network access to pull two charts** (`kwok` and
  `stage-fast` from `https://kwok.sigs.k8s.io/charts/`) and the KWOK controller
  image. A bed that declares simulated nodes installs them; a bed that does not
  is unaffected.
- **gitleaks is required by the pre-push hook** — install it (`brew install
  gitleaks`) or pushes are refused.
- A global **pre-commit hook refuses commits on `main`/`master`** — always work on
  a branch.

## Git remotes and the GitHub SSH key

- `origin` → `git@github-sssst:sssstopensource-eng/careenage.git` (SSH via a host
  alias `github-sssst` in `~/.ssh/config` using `~/.ssh/careenage_gh_ed25519`).
- `gitlab` → `https://gitlab.com/sssst.open.source/careenage.git` (HTTPS using
  `glab`'s credential helper, configured in the repo's local git config).

**Why the alias:** `~/.gitconfig` has
`url.ssh://git@github.com/.insteadOf = https://github.com/`, which silently
rewrites HTTPS GitHub URLs to SSH and then uses the wrong key
(`forrestbthomas`). Do **not** edit `~/.gitconfig`; the alias sidesteps it. If a
GitHub push ever fails with "denied to forrestbthomas", the alias/key is the
thing to check.

**SSH key (already set up):** `~/.ssh/careenage_gh_ed25519.pub` is added to the
`sssstopensource-eng` GitHub account, and the `github-sssst` alias in
`~/.ssh/config` points at it. Verify with `ssh -T git@github-sssst` (expect
`Hi sssstopensource-eng!`). If a GitHub push fails with "denied to
forrestbthomas", the alias or key has been lost and must be re-checked.

## Pitfalls learned the hard way (read before milestone 6)

Milestones 1-2:

- **floci IAM enforcement** is OFF by default; the flag is
  `FLOCI_SERVICES_IAM_ENFORCEMENT_ENABLED=true` and a mis-spelled flag is
  **silently ignored**. Confirm by reading floci's startup banner (it is
  **column-padded** — normalise whitespace before matching).
- **floci IAM is deny-by-default**, but an **unmodeled service is misrouted to
  another service's handler** (observed: cloudsearch → SQS), so the authz
  decision names the wrong service. Only claim IAM coverage for services floci
  models; record the rest as `divergent`.
- **ACK against a local endpoint needs three settings**, not one: `endpoint_url`,
  a separate `identity_endpoint_url` (else the startup `GetCallerIdentity` is
  hijacked), and `allow_unsafe_aws_endpoint_urls` for `http://`; S3 also needs
  path-style addressing.
- **aws-cli < 2.13 ignores `AWS_ENDPOINT_URL`** — always pass `--endpoint-url`.
- **The AWS CLI needs a region too, and will not invent one** (`NoRegion`). Pass
  `--region` (from the org config) alongside `--endpoint-url` in every proof call.
  Without it the calls work on a machine that has `~/.aws/config` and fail on a
  runner, and because the proof scores a failed call as an absent resource, the
  failure reads as a controller that did not reconcile (`queue X not found in
  floci`) rather than as the CLI error it is. `s3api` falls back to us-east-1
  while `sqs` and `iam` do not, so only half the checks break.
- **Never write a literal AWS secret-key assignment into a script.** The file
  writer redacts that pattern to `***`, silently corrupting the script and
  producing a FALSE PASS in a denial test. Build env vars with an indirection
  (see the tail of `test/integration/milestone2.sh`). Assert the *reason* a call
  failed (`AccessDenied`), not merely that it failed.
- `Guard.Helm` must use `--kube-context` (helm), not `--context` (kubectl).
- **floci's readiness is inferred from its log banner, not from the API
  answering.** `bed up` can fail at IAM provisioning with a `Post ...: EOF` right
  after the banner appears; it is a race, so retry. (A bounded retry around IAM
  provisioning would be a real robustness fix if it recurs.)
- **The `kind` Docker network must exist BEFORE a bed's registry mirror attaches
  to it.** kind creates that network when it creates a *cluster*, but
  `startRegistry` has to run first (the nodes' containerd is pointed at the
  mirror in the cluster config), so on a machine that has never run kind
  `docker run --network kind` fails with `network kind not found` — which is
  exactly a fresh CI runner, and never a dev machine, where an earlier cluster has
  left the network behind. `startRegistry` now ensures it
  (`ensureDockerNetwork`) first. The general lesson matters more than the bug: a
  proof that passes locally can still be unrunnable on a clean host, which is why
  the CI matrix is worth its runtime.

Milestone 3:

- **A source change reaches the backstop image, which is why its digest is
  OBSERVED, not calibrated.** Go compiles the whole `internal/policy` package into
  the backstop image, so touching ANY file that reaches it (including
  `internal/execx`, which the policy package imports) changes the image digest —
  and that used to invalidate every claim in the registry, because the digest was a
  calibration pin. It cannot be one: the image is built locally, so its digest is a
  function of the builder (Docker version, layer digests) and can never agree on
  any machine but the one that recorded it. It is now listed under `observed_pins`
  in `fidelity/registry.yaml`: recorded, refreshed by `calibrate --write`, and not
  compared by `registry lint`. What that pin was trying to assert — that the build
  is deterministic and content-addressed — is asserted by
  `TestBackstopImageIsDeterministic`, which runs wherever the code runs
  (`fidelity.ImageDigest` hashes the image's layers, not its time-stamped ID, and
  the build pins mtimes and passes `-buildvcs=false`). So a source change costs a
  unit test rather than a recalibration. Expect the registry's recorded digest to
  be refreshed the next time someone runs `calibrate --write`; nothing fails until
  then.
- **Chainsaw resolves its client from `$KUBECONFIG` / `~/.kube/config`, NOT from
  `--cluster`.** `--cluster name=path:context` registers a cluster NAME; it does
  not supply the configuration. Since every child is scrubbed of `KUBE*`, chainsaw
  had no configuration on a runner (`invalid configuration: no configuration has
  been provided`) and, on a machine that has `~/.kube/config`, silently asserted
  against whatever cluster that file pointed at. `careenage policy verify` now
  hands it the bed's kubeconfig as `KUBECONFIG` (see `execx.CommandKubeconfig`). If
  this step ever reports an empty configuration again, that variable is what went
  missing.
- **Failure policy does not disable a webhook that is answering.** It only decides
  what happens when the webhook cannot answer. To take a webhook out of the
  picture, stop its process.
- **Removing a Service's endpoints does not stop admission calls.** The API server
  reuses its established connection and the kernel keeps the mapping, so the
  webhook keeps answering. Wait for the *observed effect* (the verdict changing),
  never for the object.
- **A terminating pod keeps serving.** Scaling a webhook's deployment to zero is
  not enough on its own; poll, bounded, until the effect appears.
- **The policy webhook's namespace carries the restricted Pod Security profile.**
  Gatekeeper's chart labels the namespace it is installed into with the restricted
  PSA labels, so any pod installed there must satisfy the restricted profile
  (allowPrivilegeEscalation false, capabilities drop ALL, runAsNonRoot, seccomp
  RuntimeDefault). A missing field is an API-server refusal, not a policy denial,
  and it costs a full bed bring-up to find — so a unit test pins the backstop's own
  pod spec.
- **Register a fail-closed webhook only once its backend answers.** A registered
  `Fail` webhook with no ready backend refuses every matching write, including the
  writes the install still needs.
- **helm resolves a `--repo` chart by its bare name.** `--repo URL chart` works;
  `--repo URL repo/chart` fails with "version not found".
- **Gatekeeper's chart installs two webhooks**: `validation.gatekeeper.sh`
  (Ignore by default, which is the fail-open the backstop covers) and
  `check-ignore-label.gatekeeper.sh` (Fail, matches namespace CREATE/UPDATE). With
  the controller down, creating a namespace is refused.
- **Kyverno v1.20 removed execution of the legacy `kyverno.io/v1 ClusterPolicy`.**
  The CLI refuses it outright; translate to `policies.kyverno.io/v1
  ValidatingPolicy` (CEL).
- **Gatekeeper's template compiler takes the classic rego dialect.**
  `violation contains {"msg": msg} if {...}` fails to parse; use
  `violation[{"msg": msg}] {...}`.
- **A CEL string literal has no backslash-dot escape.** A host regex written with
  an escaped dot looks right in Go and fails to compile in the engine; use plain
  string operations (`startsWith`, `contains`, `endsWith`) instead.
- **Do not edit a running proof script.** bash reads a script incrementally, so
  editing `test/integration/*.sh` while it runs corrupts the running copy with a
  syntax error that looks like a real bug.

Milestone 4:

- **`jq` cannot parse YAML.** The snapshot manifest is YAML; a fixture that shells
  out to `jq` fails with `Invalid numeric literal at line 1`. Use `ruby` (YAML +
  JSON in its stdlib) to read or edit it. `jq` is fine on JSON — the CRD copy in
  `milestone4.sh` uses it.
- **The read-only guard drops ownership, so it can never write.** Use
  `execx.Guard.ReadOnly()` for a real context; do not reuse a bed guard for the
  capture. Its verb set is reads only, and reads of Secrets/pods/PDBs are refused
  whatever the verb.
- **The image ID is not a determinism check, and it will pass one locally anyway.**
  `docker image inspect --format {{.Id}}` is a digest of the image CONFIG, which
  carries the build timestamp, so two builds of byte-identical content
  legitimately have different IDs. A test comparing IDs passes on a laptop (the
  second build reuses a cached config) and fails on a CI runner that gives each
  build a fresh timestamp — which is how it was found. The calibration records
  `fidelity.ImageDigest` (a hash of the layers); that is what a determinism test
  must compare, and it is what the two image tests now do. Related: the Docker
  daemon is not always running, in which case both tests SKIP, so a green
  `go test ./...` is not evidence about the image at all.
- **The registry is calibrated to the POLICY bed (`bed3`).** `registry lint
  --name bed3` (run by `milestone3.sh`) recomputes every claim's calibration
  against that bed, so a new claim must either match bed3's values or carry only
  pins that are identical on every bed (the tool pins + minor) with `crds: {}`.
  Adding such a claim needs no recalibration; a source change to `internal/policy`
  does.
- **The drift proof's stand-in cluster is made to match by construction.** The
  proof copies the bed's CRDs into a second kind cluster (server-side fields
  stripped) so the stand-in's CRD surface equals the bed's; the negative controls
  then tamper the manifest, not the cluster. A stand-in has kind's defaults, so a
  claim about a real cluster is only as good as what was captured.
- **A locally built image's ID is not stable across builds.** The image ID is a
  digest of the image CONFIG, which carries the build timestamp, and a Docker
  layer is a tar that records each entry's mtime, so a freshly built binary gave
  the COPY layer a new digest every build even when the bytes were identical. Go
  also stamps `vcs.revision`/`vcs.modified` by default, so the same source at a
  different commit differs too. That is why a policy bed could never satisfy a
  calibration recorded from an identical earlier build. Three fixes, all in
  place: `fidelity.ImageDigest` hashes the image's **layers** (content-addressed,
  not the config ID), `internal/policy.BuildBackstopImage` pins the mtimes of what
  the image COPYs and builds with `-buildvcs=false`, and
  `TestImageDigestIsContentAddressed` (builds `--no-cache` twice, requires the
  digest to agree while the IDs differ) plus `TestBackstopImageIsDeterministic`
  (builds twice, requires the same CONTENT digest, and asserts the binary carries
  no VCS stamp) pin the behaviour.

Milestone 5:

- **Compare by UID, never `resourceVersion`.** A resourceVersion changes on every
  write, so comparing it makes every replay look like a change; a UID changes only
  on delete-and-recreate, which is exactly what must be caught. The content hash
  must strip the fields that churn without the object changing (server metadata,
  status, the deployment-revision annotation), or a no-op replay reports a diff.
- **"Changed" and "added" are not failures; "recreated" and "removed" are.** An
  upgrade changes generations and adds a ReplicaSet on purpose. Fail only on a UID
  change or a removal.
- **Probes must run THROUGH the apply, not just before and after.** A recreation
  that is undone before the state settles is still a break; sample continuously and
  compare consecutive samples too.
- **A run that saw nothing is RUN INVALID (exit 2).** Zero samples, an empty
  baseline, or a state that never settles are all "no verdict", never a pass.
- **The raw-exec lint covers test files too.** A test that shells out to git must
  go through `internal/execx`, or `go test ./...` fails the build.
- **The machine's global pre-commit hook applies to throwaway git repos.** A repo
  a test or proof creates defaults to `main`, and every commit is refused; create
  it with `git init -b trunk` (or set `ALLOW_MAIN_COMMIT=1`).
- **`terraform` is not installed by the proofs.** The Terraform replay's REFUSAL
  (via `internal/infra`) is always exercised; running `terraform init`/`apply`
  needs the binary, so the applier is structural until then.
- **The reference replay uses a local chart** so the proof is deterministic. An
  upstream chart (cert-manager, Gatekeeper) is the same code path - only the chart
  reference in `replay/helm.yaml` differs.

Milestone 6:

- **A KWOK node is a Node object, not a container.** Do not put a `role: kwok`
  node into the kind cluster config: kind would try to make a container for it
  (and cost the memory the whole point is to avoid). The substrate skips kwok
  roles in the kind config and materialises them with `AddNodes` AFTER the kube
  cluster and the KWOK controller exist.
- **The KWOK controller alone does nothing: the `stage-fast` policies are what
  make a simulated node Ready.** Install BOTH charts. A controller with no stages
  leaves every fake node NotReady, and the bounded wait in `AddNodes` then fails
  the bring-up - which is the correct outcome, but it costs a full bed bring-up
  to discover. `hostNetwork=true` is required in kind.
- **The node list the guard compares against must come from the API SERVER, not
  from kind.** `provider.ListNodes` returns only kind's container nodes, so a
  simulated node would be invisible and the guard's node-set check would compare
  the wrong thing. `Identity` now lists Node objects from the live API server, so
  a simulated node that failed to materialise shows up as a mismatch.
- **`topologySpreadConstraints` with `maxSkew: 1` does NOT require N zones.** With
  N replicas across M<N zones it is satisfied by an uneven spread (2/1), so the
  rollout completes without the extra zone. `minDomains: N` is what makes it
  depend on the topology: below N eligible domains the global minimum is treated
  as 0 and no domain may hold more than `maxSkew` pods, so the last replica stays
  Pending.
- **Do not derive `minDomains` from the replica count.** It lives in the pod
  template, so a count that changes between the from-ref and the to-ref changes
  the template, starts a rolling update (new ReplicaSet) and leaves the OLD
  ReplicaSet's pods counted as ready - the rollout then looks complete while the
  new pods are Pending. Make `zones` (minDomains) a fixed declaration so a
  scale-up reuses the same ReplicaSet.
- **A fast apply is observed ZERO times if the probes only sample on a ticker.**
  The probe loop now takes one sample BEFORE calling Apply, so an apply that
  finishes inside one interval is still bracketed; otherwise a fast, successful
  apply reads as `RUN INVALID` ("saw nothing"). Related: the settle's poll wait is
  capped by the run's own deadline, so a large `--interval` can no longer make a
  settle block past its timeout.
- **A registry claim can only pin what the bed has — and `calibrate --write`
  writes the calibrated bed's whole pin set to EVERY check.** The KWOK bed has no
  policy layer, so a claim authored against it records no `backstop_image`; but
  pins are replaced wholesale from the bed named to `calibrate --write`, so one
  recalibration against the policy bed (`bed3`) gave all 32 checks that bed's full
  set (`backstop_image`, `kwok_chart`, the tool pins). That direction is safe — a
  pin can only make a claim invalidate MORE often, never read stronger — but it
  does mean a recalibration is a wider diff than the value that prompted it, and
  a deliberately minimal pin set does not survive one. Claims still calibrate
  against the POLICY bed (`bed3`), whose `registry lint --name bed3` (run by
  `milestone3.sh`) checks them all — except the observed pin, which is recorded and
  not compared.

Milestone 7:

- **The CLI's own flags must come BEFORE a literal `--`.** `kubectl` separates
  the CLI's flags from the caller's kubectl arguments with `--`, so an adapter
  that appends `--config`/`--name` at the end hands them to kubectl, which
  refuses them. The shared adapter splices its flags in before the first `--`
  (and appends them otherwise, which is where the other subcommands expect
  them).
- **A proof script runs under `set -e`, so a command that is EXPECTED to fail
  aborts it.** The stub that must exit 4 for the no-retry check kills the script
  unless the status is captured: `rc=0; cmd || rc=$?`, never `cmd; rc=$?`.
- **A composite action's `run` is one step, and `ci conform` forbids logic in
  it.** One invocation of `ci/adapter.sh`; no `||`, no `&&`, no `;`, no second
  step, no `before_script`. Anything else is exactly the drift the conformance
  check exists to catch.
- **The conformance proof cannot run the CI engines.** careenage cannot execute a
  GitHub Actions job or a GitLab runner locally, so the proof runs the shared
  body and checks the manifests against the contract. That proves the adapters
  delegate with the same inputs; it does NOT prove the platform's scheduling.
  Say so (the registry claim and `docs/KNOWN-LIMITS.md` do).
- **The adapter must not write into the repo.** A CI checkout may be read-only,
  and polluting it is worse than useless; use `mktemp -d` for the temp files it
  needs to splice arguments safely.
- **A GitLab component's job name comes from an input** (`careenage:$[[ inputs.name ]]`),
  so an input with characters a job name cannot carry would produce an invalid
  configuration. Bed names are simple; keep it that way.

Post-v1 (the registry's own lifecycle):

- **`calibrate --write` is gated; `--force` is the only way past it.** The gates
  are the registry's `canonical_bed`, a pin the named bed cannot supply (pins are
  replaced wholesale, so a bed with no policy layer would silently DROP the
  backstop image pin), and a lint finding the write would introduce. `--force`
  overrides the first two and prints what it overrode, so the commit message can
  carry it. The write itself is a temp file plus `rename`, so a failure cannot
  leave a half-written registry.
- **The lint stats the evidence paths, so renaming a proof fails the build.**
  `registry lint` (run by the `verify` job and by `milestone3.sh`) now refuses a
  claim whose evidence file is gone: a claim cannot rot the way an unrun proof
  does, but it can cite a proof that was renamed away and go on reading as
  verified. That failure is the point — update the claims, do not loosen the
  rule.
- **`--root` is the directory the evidence paths are relative to** (default `.`,
  the repo root). Run the CLI from somewhere else and they will not resolve:
  `registry lint --root /nonexistent` reports every path missing, which is also
  the quickest way to see the rule working.
- **An evidence entry may be a command, not only a path.** The field is split on
  commas or semicolons, and an entry containing whitespace ("careenage policy
  test") is left alone — it is what was run, not a file a reader can open.

Post-v1 (the CI matrix's first runs):

- **Two kind installations, one project.** A bed's cluster is created through the
  kind LIBRARY (compiled in from `go.mod`), but `kind load docker-image` and
  `milestone4.sh`'s stand-in cluster use the kind BINARY on PATH. When they differ
  the failure is a long way from its cause: an old binary cannot load an image into
  the node image a newer library chose (`unknown containerd config version: 4`),
  and it defaults the stand-in to an older Kubernetes minor, which surfaced as a
  *drift* failure in milestone 4 explained only by `manifest "1.35", live "1.37"`.
  Pin the binary to `go.mod`'s version, and where a proof needs a node image,
  derive it from the live bed instead of from a default.
- **The proofs do not gate pull requests, by design.** `ci.yml`'s `proofs` job
  carries `if: github.event_name != 'pull_request'`; they run on pushes to main,
  nightly, and on demand. A PR is gated by `verify` (cluster-free, no bed) and
  `adapters` (the shipped Action, which does bring a bed up).

Known warts (small, not yet fixed):

- None currently tracked.

A wart that WAS fixed (keep the lesson): a command against a bed that no longer
exists used to leave a 28-byte empty kubeconfig and then fail with client-go's
"no configuration has been provided" (exit 1). Root cause: kind's
`kubeconfig.RemoveKIND` removes the cluster from a kubeconfig by REWRITING the
file, not deleting it, so a kubeconfig whose only entry was the bed survives as a
husk. Now `bed.Load` refuses with exit 4 and tells the two cases apart (no local
state = "no such bed"; identity present but cluster gone = stale state), the kind
substrate removes the kubeconfig on destroy, and `Down` clears the bed's local
state. Pinned by `internal/bed/load_test.go`.

## Skills worth loading

`local-platform-replica` — the reusable procedure and pitfalls for this project,
with `references/controllers-against-emulator.md` (ACK/kro against the emulator),
`references/policy-engines.md` (one rule set across Gatekeeper, a VAP and your own
fail-closed backstop; the value grid and the fail-open/fail-closed proof), and
`references/floci.md` / `references/kind-as-library.md`.
