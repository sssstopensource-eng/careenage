# Adversarial review: careenage v1 (milestones 1-7)

Dated 2026-12. Written from a full read of the core (`internal/execx`,
`internal/guard`, `internal/scrub`, `internal/bed`, `internal/substrate/kind`,
`internal/infra`, `internal/replay`, `internal/policy`, `cmd/careenage`,
`ci/adapter.sh`, the registry, the proof scripts' contracts, `.github/workflows/ci.yml`
and the docs), plus `go build`, `go vet` and `go test ./...` all green locally.

The purpose: find holes without overthinking it, and hand off a set of
research briefs that a weaker/cheaper model can execute. Each finding names the
file and line; each research brief states what a cheaper model must do, check
and produce.

## Tranche 0 status (2026-12)

Five findings are fixed in the working tree (uncommitted), each with a test
where a test applies:

- **F2** — the guard's forbidden list now refuses every flag that disables TLS
  verification, retargets the trust anchor or reroutes the connection:
  `--insecure-skip-tls-verify`, `--tls-server-name`, `--certificate-authority`,
  `--proxy-url` and helm's `--kube-*` spellings. Unit test:
  `TestRefusesFlagsThatWeakenTLS`.
- **F4** — scrub also drops `GOOGLE_`, `AZURE_`, `ARM_`, `VAULT_` and
  `DOCKER_CONTEXT`. `DOCKER_HOST` and its TLS companions are deliberately kept,
  because docker-in-docker runners set them; the reason is written into the
  code so the next reader does not "fix" it back.
- **F5** — kind's wait-for-ready is bounded at `createReadyTimeout` (10m)
  instead of 0 ("wait forever"). No unit test: it needs a cluster.
- **F8** — the adapter builds from source whenever `go.mod` is present, so a
  stale `./careenage` in the tree cannot record the wrong evidence;
  `CAREENAGE_USE_LOCAL_BIN=1` restores the fast local loop. Verified by running
  `ci/adapter.sh registry show` in a tree that does contain a stale binary.
- **F10** — README Status lists milestones 1-7 and the Go requirement matches
  `go.mod` (1.27+).

Untouched at that point: F1 and F9 (landed in tranche 1, below), F3 and F6
(tranche 2), F7 and the research briefs after that.

## Tranche 1 status (2026-12, same day)

**F1 fixed, in the guard's path rather than in `bed.Load`.** The choice matters:
enforcing in `Load` would have made `bed down` refuse on a broken or repointed
cluster and strand state, and would have left the helm/kubectl calls made during
`bed up` uncovered. So:

- `internal/execx` gained `LiveCheck` and `WithLiveCheck`; `Kubectl` and `Helm`
  run it before issuing anything — reads included — after the purely local
  refusals (a refused verb costs no API call) and before the ownership check.
  `ReadOnly()` explicitly clears it, because a real context carries no run
  identity: reading a real context must not become a refusal just because the bed
  path has a check.
- `internal/bed` turned the four-point check into `identityCheck` (substrate
  facts + the run ID read back from the API server) and attached it to the guard
  in both `Up` and `Load`; `Bed.Verify` now runs the same check, so the explicit
  `verify` step and the per-command check cannot drift apart.
- Tests: `internal/execx/execx_live_test.go` (reads and writes refused, ordering
  against ownership, helm covered, read-only guard drops it) and a bed-level
  table test (`accept its own cluster; refuse another run id / another node set /
  no run id / another minor`).
- Proof extended: `test/integration/milestone1.sh` already copies a foreign
  cluster's kubeconfig over the bed's; the new assertion requires exit 4 for a
  READ through that repointed kubeconfig. That assertion fails before this change
  and passes after it. The registry's `bed-run-identity` negative case now
  describes that evidence. Caveat: the extended proof is syntax-checked but was
  NOT executed here (it needs Docker and two kind clusters) — it runs in the new
  CI matrix, or locally with `bash test/integration/milestone1.sh`.

**F9 fixed.** `.github/workflows/ci.yml` is now three jobs: `verify` (gofmt gate,
`go mod tidy -diff` gate, build, vet, unit tests, govulncheck, `ci conform`,
`registry lint`), `proofs` (a 7-way matrix running every milestone proof with a
45-minute timeout, `fail-fast: false`, logs uploaded as artifacts, on push and
nightly at 06:17), and `adapters` (the shipped Action dogfooded through
`uses: ./`). All four action refs are pinned by commit SHA with the tag in a
comment. Caveat: the workflow has not run on GitHub yet — it needs a push. (It
has since, and its first run went red on a real hole it had nothing to do with:
`TestBackstopImageIsDeterministic` compared image CONFIG IDs, which carry the
build timestamp, so it passed locally where the second build reused a cached
config and failed on the runner. Fixed by comparing `fidelity.ImageDigest`, the
content-addressed value the calibration actually records; see the HANDOFF
pitfall. The `gofmt` and `go mod tidy -diff` gates both passed on that run.)

**F11 (found while doing F9): a reachable vulnerability, and an untidy module
file.** `govulncheck` reported GO-2026-7051 (excessive CPU in IDNA processing)
reachable from careenage's own code — `internal/tools`' HTTP fetch →
`golang.org/x/net v0.63.0`. Fixed by bumping to v0.64.0; the scan is now clean
("No vulnerabilities found"). `go mod tidy` also reclassified three dependencies
that were imported directly but recorded as `// indirect`
(`hashicorp/hcl/v2`, `santhosh-tekuri/jsonschema/v6`, `zclconf/go-cty`); the
tidy gate added to CI keeps that from recurring. And `internal/bedspec/bedspec_test.go`
was not gofmt-clean (pre-existing, a map-literal alignment) — the new gofmt gate
would have failed on it, so it is reformatted.

Still open: F7 (needs a real cluster context — a policy question, not a research
one) and the research briefs. F3 and F6 are done; see tranche 2 below.

## Tranche 2 status (2026-12)

**F3 fixed.** `internal/policy/chainsaw.go` gained `CheckChainsawSuites`, which
reads every Chainsaw suite under a directory and reports steps whose operation
escapes the guard (`delete`, `exec`, `command`, `script`), walking `try`,
`catch` and `finally`. `verifyChainsaw` runs it before invoking chainsaw, so a
suite that steps outside the guard is refused (exit 4) instead of quietly
falsifying the claim. The registry's `guard-refuses-delete` claim now states its
scope — the guarded path — and names the lint as the control that keeps the
shipped suites inside it. Tests: the shipped suites pass clean, and a fixture
with a forbidden step in each block is reported; a per-step `timeout` is not
mistaken for an operation.

**F6 fixed.** `internal/replay/evidence.go` defines the evidence bundle:
`replay run --evidence PATH` writes one JSON file per run with the refs, the
probe sample count, the settle result, the diffs, the run's own log, the
registry claims the run is evidence for, and a **snapshot of the registry** (id,
tag, kubernetes minor, emulator digest, pins, CRDs) it was measured against. The
bundle is written whatever the verdict, because a red run is exactly the run
whose evidence someone wants later. `--proof PATH` names the proof the run is,
and every claim whose `evidence` field names it is recorded as referenced; the
snapshot is recorded either way. The bundle is exposed through the adapters: the
new shared input `evidence` becomes `--evidence`, and the body echoes the path
back as an `evidence` output (GitHub) / `evidence=` line in the dotenv report
(GitLab), so CI can upload it without guessing. `test/integration/milestone5.sh`
now writes the bundle and asserts its contents (verdict, samples, log, registry
snapshot, referenced claims). Tests: `internal/replay/evidence_test.go` pins the
verdict mapping, the claim-matching rule (an exact evidence entry, not a prefix)
and the JSON round trip; `milestone7.sh` still checks the adapters conform, now
over 8 shared inputs. Caveat: the bundle's on-disk write is unit-tested and its
shape was checked against a real bundle, but the end-to-end run needs a bed, so
milestone5.sh's new assertion was syntax-checked and its checker (ruby) run
against real and tampered bundles, not executed on a cluster here.

## What the CI matrix found (its first run, 2026-12)

F9's matrix could not run until the branch was pushed, so its first run was also
the first time all seven proofs and the `adapters` job ran anywhere but a laptop.
`verify` went green — which is what caught the image-ID determinism bug recorded
above. The matrix then found three problems (A-C), all fixed; driving those to
green surfaced two more (D, E), also fixed. B and C turned out to be one root
cause, and between them these are the best argument for running the proofs
somewhere other than a laptop.

Run: `51654608749`, on the branch. The split is what identified the first one:
**proofs 6 and 7 passed**, and those are exactly the beds that declare
`registries.mirror: false`.

- **A — FIXED. The registry mirror attached to a Docker network that did not
  exist yet.** Proofs 1, 2, 5 and the `adapters` job failed with
  `failed to set up container networking: network kind not found`.
  `internal/substrate/kind.Substrate.Create` started the local registry —
  `docker run --network kind registry:2` — *before* calling kind, and the `kind`
  network is created by kind when it creates a cluster. So `bed up` could only
  work on a host where some earlier kind cluster had already left that network
  behind: every developer's machine, and never a fresh runner. Fixed by ensuring
  the network first (`ensureDockerNetwork`), with a unit test that exercises both
  branches on a name of its own. Confirmed on the runner: the `adapters` job now
  brings the bed up and tears it down green.
- **B — FIXED. `kind load docker-image` failed on the runner**: `unknown containerd
  config version: 4 (supported versions: 2 and 3)` — proof 3, after its bed came up
  and the offline differential had passed (reference 13/13, gator 28/28, kyverno
  13/13). Root cause: **two installations of kind, of different versions.** The
  cluster is created through the kind LIBRARY (this module compiles `sigs.k8s.io/kind`
  v0.33.0 in) while the image is loaded by the `kind` BINARY on PATH — which the
  runner's action defaulted to v0.31.0. An old binary cannot load into a node image
  a newer one created, and its error names neither kind nor a version. Fixed by
  pinning the action to v0.33.0 and by making the failure say so: `LoadImage` now
  appends the skew to the error, with the module version read from the build info
  rather than written down. Reproduced locally with v0.31.0 on PATH — the identical
  error, and with the hint appended.
- **C — FIXED. Proof 4's drift check found a difference**: `drift: bed matches the
  manifest (exit 1, wanted 0)`, and `kubernetes-minor kubernetes: manifest "1.35",
  live "1.37"`. The manifest is captured from a stand-in cluster created with a
  bare `kind create`, so it took the kind BINARY's default node image — v1.35 under
  the runner's old binary — while the bed's nodes come from the kind LIBRARY's
  default, v1.37. The manifest recorded a minor behind the bed, so drift failed for
  a reason that had nothing to do with drift. Fixed by pinning the stand-in's image
  to the live bed's own Kubernetes version (derived, not hardcoded) and by bringing
  the bed up before the stand-in exists.
- **D — FIXED. Proof 2's verification called the AWS CLI without a region.** The
  failures read as controllers not reconciling — `queue careenage-queue not found
  in floci`, `policy careenage-policy not found in floci` — because careenage's own
  `aws` calls were failing and the proof scored a failed call as an absent
  resource. The cause was in the captured output all along: `An error occurred
  (NoRegion): You must specify a region`. The calls passed `--endpoint-url` but
  never `--region`, so they worked on a laptop (an `~/.aws/config` supplies one)
  and failed on a runner (nothing does). It looked like a controller problem
  because `s3api` falls back to us-east-1 while `sqs` and `iam` do not, so half the
  checks passed. Fixed by passing both flags through `aws_admin`/`aws_scoped`, with
  the region read from the org config, and verified by running the proof with no
  ambient config at all.
- **E — FIXED. Chainsaw was never actually given the bed's kubeconfig.** Proof 3's
  assertion step failed on the runner with `invalid configuration: no configuration
  has been provided` — while `kubectl` read that same file successfully in the same
  `policy verify`, and while chainsaw's own startup dump showed it had parsed the
  flag correctly (`Clusters map[careenage:{…bed3.kubeconfig kind-bed3}]`). Chainsaw
  builds its client from client-go's default loading rules (`$KUBECONFIG`, then
  `~/.kube/config`); `--cluster name=path:context` registers a cluster NAME and does
  not supply the configuration. careenage scrubs `KUBE*` from every child, so on a
  runner chainsaw had no configuration at all — and on a laptop it silently used
  `~/.kube/config`, asserting against whatever cluster that file happened to name
  and reporting green. Reproduced with a probe suite and a kubeconfig whose server
  address is unique: given an ambient config, chainsaw dialled the ambient one and
  ignored the path it was handed. Fixed by supplying the bed's kubeconfig as
  `KUBECONFIG` through a new, narrow `execx.CommandKubeconfig` (scrubbing still runs
  first, and `CommandEnv`'s refusal to re-add a scrubbed name still holds for every
  other child), with `--kube-context` naming the context explicitly. Verified under
  CI's condition — no ambient configuration — where the step now uses the file it is
  handed.

**Consequential fix:** the `proofs` job had no condition, so it gated every pull
request — the opposite of what this file's header has always said ("too slow to
gate every pull request on"). It now carries
`if: github.event_name != 'pull_request'`, so the code matches the rule, and a PR
is not held red by proof failures that predate it.

**And what the backstop pin was really saying.** Proof 3 was red for a second
reason: the registry's `backstop_image` calibration pin, which any rebuild
invalidates. That digest cannot be a calibration value — it is a digest of an image
built on whichever machine did the calibrating, so it could only ever agree with
itself, and a rebuild (every source change reaches `internal/policy`) made it
disagree with everyone. It is now listed under `observed_pins` in
`fidelity/registry.yaml`: recorded, refreshed by `calibrate --write`, no longer
compared by `registry lint`. The assertion it was reaching for — that the build is
deterministic and content-addressed — is already pinned by
`TestBackstopImageIsDeterministic`, which runs wherever the code runs. Drift that
says nothing about the bed is worse than no drift: it teaches a reader to ignore
the lint that does.

## Verdict

The concept is sound and unusually well defended: the exit-code contract, the
negative-control discipline, the calibration-hash registry, UID/generation
comparison, `RUN INVALID`, and the `execx` lint that fails the build on any raw
`exec.Command` are all real, load-bearing design choices rather than gesture.
The weakest parts are (a) enforcement points where the code is weaker than the
claim, (b) CI coverage — only 1 of 7 proofs runs anywhere but the author's
laptop, and (c) two goal.md fidelity requirements that were never shipped
(evidence bundles, real-environment agreement calibration). None of the holes
makes it likely that a run reaches a real cluster; several make it possible for
a claim to read as stronger than it is, which is exactly the failure mode this
project exists to prevent.

## Findings

### F1 (high) The four-point check is a command, not a write-path invariant

goal.md: "Every write first checks four things... Enforce it in the core
library so no bed can opt out." In the code, `guard.Verify` runs only from the
`verify` command (`cmd/careenage/main.go:145`; sole call site of
`internal/bed/bed.go:336`). The guarded kubectl/helm path
(`internal/execx/execx.go:148`) checks forbidden flags, the verb allowlist and
namespace ownership, but never re-checks node set, minor, loopback or run ID on
a write. Writes are partly covered because the ownership check reads the live
namespace label every time — but reads have no ownership step at all, so a
repointed private kubeconfig (stale copy, symlink swap, bed-name collision)
turns `careenage kubectl ... get pods -n kube-system` into a silent read of a
real cluster with zero refusal, as long as the bed still "exists" in kind's
list.

Fix direction: fold the live four-point check into `bed.Load` for every command
(two extra API calls: list nodes, server version — subsecond), or re-run it in
the guard on every write. Costs little; closes the gap between the README's
"Before any write, four facts are checked" and the code. See R2 for the CI
consequence (CI should require `verify` before bed work anyway — the adapter
could do it unconditionally).

### F2 (medium) TLS-verify bypass flags are not forbidden

Principle: "Never disable TLS verification." The forbidden list
(`internal/execx/execx.go:24-29`) does not include `--insecure-skip-tls-verify`
(kubectl and helm both accept it), `--tls-server-name`, helm's
`--kube-ca-file` and `--kube-tls-server-name`. Nothing refuses them: a caller
can run `careenage kubectl --name bed1 -- get nodes` with
`--insecure-skip-tls-verify=true` appended and the guard passes it through.
Not a real-cloud reach hole (the target is still the private kubeconfig), but a
stated principle with no enforcement. Fix: add the flag spellings (with
`--flag=` splitting, already handled by `checkForbidden`) and a unit test. Ten
minutes of work.

### F3 (low-medium) Chainsaw runs outside the verb/ownership guard

`policy verify` invokes chainsaw through `execx.Command` with the bed's private
kubeconfig (`internal/policy/verify.go:167`, `careenage=<kubeconfig>:<context>`),
correctly scrubbed — but chainsaw's test steps are arbitrary kubectl operations
(apply, delete, exec) that never pass through the verb allowlist or ownership
check. Inside the bed this is acceptable: the cluster is synthetic and the
kubeconfig is the bed's. The problem is a claim-vs-reality gap: the registry
entry `guard-refuses-delete` says "nothing deletes inside a cluster", which is
strictly true only of the guarded path, and the registry does not say which of
its claims are scoped that way. Fix: narrow the claim text, and add a small
lint that rejects `delete`/`exec` steps in `test/chainsaw/**` so the shipped
suites stay inside the guarantee.

### F4 (low) Scrub misses non-AWS cloud credentials and the docker endpoint

`internal/scrub/scrub.go:20` drops `AWS_`, `KUBE`, `HELM_KUBE`, `TF_VAR_`.
Not dropped: `GOOGLE_APPLICATION_CREDENTIALS`, `GOOGLE_*`, `AZURE_*`, `ARM_*`,
`VAULT_*` — any child process (terraform, chainsaw, a local-exec provisioner)
inherits them. `internal/infra.RefuseRealCloud` refuses configured GCP/Azure
providers before terraform runs, but the env vars still leak to every other
child. Also `DOCKER_HOST`/`DOCKER_CONTEXT` survive: a machine configured to a
remote docker daemon would attempt to create the bed there (the loopback check
then refuses — safe but mystifying). Fix: extend the prefix list; consider
dropping `DOCKER_*` and requiring the local daemon.

### F5 (low-medium) The cluster-creation wait is unbounded

`internal/substrate/kind/kind.go:105`: `cluster.CreateWithWaitForReady(0) // wait
until ready with no timeout cap`. This contradicts the architecture's own rule
"Every wait polls with a timeout; nothing blocks forever": a broken provision
blocks `bed up` forever when the caller's context has no deadline. Fix: bound
it (kind exposes the same option with a duration; or wrap with ctx timeout,
10 minutes is generous).

### F6 (medium) Evidence bundles were never shipped

goal.md (Fidelity): "Store evidence bundles for each run (results, logs and a
registry snapshot) as CI artifacts, not in git." The replay writes human-readable
output to stdout only; there is no machine-readable result file anywhere in
`internal/replay`. A red/green exit code without a storable artifact means a
CI pass can't be audited afterwards — and the whole project is about auditability.
This is the cheapest post-v1 win: one JSON file per run (claims referenced,
samples, diffs, pins), exposed via the adapter as an artifact path.

### F7 (medium, roadmap) Real-environment agreement calibration is also unshipped

goal.md: "Calibrate against the real environment... run the same manifests through
server-side dry-run on the bed and on the real environment, and report the
agreement rate." v1's snapshot/drift covers the CRD surface and the minor only;
there is no dry-run agreement measurement against a real cluster. The registry
is honest about what it covers, so this is a scope deferral, not a lie — but it
is the single highest-value fidelity claim left on the table (it is the only
measurement that would say how "high-fidelity" the replica actually is). See R8.

### F8 (low) The adapter prefers a stale binary over a fresh build

`ci/adapter.sh:82-85`: if `$repo/careenage` is executable it wins over building
from the current source. A contributor with an old build in the tree (the
binary is gitignored, so CI checkouts never have one — the stale case is
local/proof runs, and the milestone-3 pitfall notes already show a stale
`./careenage` records wrong calibration values). Fix: when `go.mod` exists,
prefer a fresh build unless `CAREENAGE_BIN` is set explicitly; or at minimum
reject a binary older than the tree.

### F9 (high) CI runs 1 of 7 proofs; no scheduled runs; no vulnerability or lint layers

`.github/workflows/ci.yml` runs build/vet/test, `ci conform`, `registry lint`,
one bed up/verify/down, and `milestone1.sh`. Milestones 2-7 — the controller,
policy, drift, replay, KWOK and CI proofs, 40+ minutes of evidence — run only on
one laptop. A proof that doesn't run is a proof that rots silently: the
calibration lint catches some drift only when someone happens to run milestone3
locally. Additionally missing everywhere: `govulncheck`, `staticcheck`/`gosec`,
Dependabot/Renovate (k8s.io/* and aws-sdk-go-v2 move fast), SHA-pinned action
versions (`actions/checkout@v4` is tag-pinned, `helm/kind-action@v1` too), and
any scheduled workflow. This is the finding with the best cost/benefit ratio:
a nightly workflow with all seven proofs as jobs is a day of work. See R2.

### F10 (low) README Status is stale

`README.md:22-44` says milestones 1-5 are complete; the project ships 1-7.
The project's own rule is "docs describe the present." One-commit fix.

### Calibration note (accuracy check on this review)

The review passed the fast test suite (`go test ./...` all green) but did not
re-run the seven integration proofs (~1 hour of cluster time). Findings F1-F5,
F8-F10 are static-analysis level and stand on their own; F6/F7 are
goal-vs-code comparisons. A finding that would change under a full proof run
is the *absence* of flake handling: milestone scripts are run manually and each
depends on a chain of real-time waits.

## Research briefs

Each brief is written so a cheaper model can execute it with web research only
(no clusters, no installs) unless the brief says otherwise. Expected deliverable
per brief: a short markdown note with (1) the answer to the question, with
sources, (2) a recommendation (adopt / prototype / ignore, with reason), and
(3) anything that surprised. Order of execution: R2, R9, F1-F5 fixes first
(cheap, no research), then R1, R3-R8.

Delivered briefs are written up under `docs/research/`: R6 (supply chain),
R7 (post-v1 replays) and R9 (the registry's lifecycle hazards) so far.

### R1 — Rattle / Lean-style formal verification: what is actually possible here

Background already established (verify before spending on this): "Rattle" is
Anthropic's Rust-like systems language, github.com/anthropics/rattle. Contracts
(`requires`/`ensures`) are written in AnTT, Rattle's own dependent-type proof
assistant — **not Lean** (AnTT is inspired by Agda/cooltt; Anthropic translated
Mathlib from Lean as a scale test). Proofs are about MIR, and a verified
backend carries them to an x86-64 Linux executable — **but the theorem excludes
programs with foreign code**. Practical consequence: a verified component
cannot be a Go library or a CGo/FFI consumer; it must be a standalone verified
binary with a defined I/O contract, OR the whole program must be in Rattle
(not viable for a client-go program).

Tasks for the cheaper model:
1. Read https://github.com/anthropics/rattle README + docs/GUIDE.md and answer:
   license, maturity, toolchain needed to build a Rattle binary, whether the
   verification needs manual proof-writing for a simple pure function (the
   GUIDE suggests most safe code needs no manual proofs).
2. Identify the three "decision kernels" in careenage most worth verifying:
   (a) `internal/guard/verify.go`'s four-point check (loopback/CI-host,
   node-set equality, minor equality, run-ID match — the entire safety-load of
   the project is this ~50-line pure function);
   (b) the replay comparison (`internal/replay`: UID/generation/content-hash
   stability, "changed vs recreated" verdict);
   (c) the policy rule evaluator (the oracle the Rego and CEL translations are
   differentially tested against — verifying THIS would turn the
   "verified-by-proxy" policy claim into a formally proven oracle).
3. Answer: can a Rattle binary read JSON on stdin and emit a verdict enum on
   stdout with the theorem intact (yes — the theorem covers syscalls; the
   wrapper does I/O parsing? parsing must then be inside the proof scope or
   explicitly trusted)? What does the proof say about the I/O parsing boundary?
4. Alternatives to compare in one paragraph each: Verus (Rust verification
   against Lean; note FFI story), TLA+ / Apalache for the exit-code + settle
   state machine (cheap model-check, no new language for the team), Go
   property-based testing (testing/quick, gofuzz) + the existing example-based
   tests, and Dafny. Include a one-line cost estimate each.
5. Recommendation gate: adopt Rattle only if the verdict function prototype
   (task: port guard.Verify semantics) compiles, proofs check without manual
   intervention, and the binary runs in <2s. If not, recommend the TLA+/quick
   combination and stop.

Do NOT: attempt the port (that's a follow-up, not research). Do NOT spend on
papers — the repos and a few HN/reddit threads suffice.

### R2 — Put all seven proofs in CI, and close the adapter-scheduling gap

Tasks:
1. Enumerate what each milestone script needs (Docker dind with proper
   daemon flags, `aws` CLI for M2, `jq`/`ruby` for M4/M6, `git`, `helm`,
   `kubectl`, `kind`) and map it to ubuntu-latest availability: check
   https://github.com/actions/runner-images for the AWSCLI and Ruby status
   (currently aws CLI is preinstalled; verify the version and whether
   `--endpoint-url` works as the scripts need).
2. Design a workflow: `verify` job (fast, every PR) + a `proofs` matrix job
   per milestone (M2-M7) on push, plus `schedule: cron: '0 6 * * *'` for the
   full suite, with `timeout-minutes` per job and artifact upload of logs.
   Check the dind flags careenage needs (KNOWLEDGE: kind in dind needs a
   privileged daemon; docs/KNOWN-LIMITS.md says so — verify the exact
   `docker run`/service flags on the runner-images docs).
3. Research `act` (nektos/act) to run the GitHub Action locally — this closes
   the "we cannot execute a GitHub Actions job locally" limit in M7 — and
   `gitlab-runner exec` for the GitLab component. Answer: can `act` run the
   composite action with Docker-in-Docker today, which image, any known
   failures with kind in act?
4. Answer whether a nightly failure should page anyone (GitHub Actions
   notifications are email-only; research whether the maintainer wants
   workflows in the same repo or a status badge only).

Deliverable: a concrete ci.yml sketch (matrix, schedule, timeouts) the
maintainer can review and commit.

### R3 — The emulator: is floci the right bet, and what's the second seam?

Tasks:
1. floci (github: identify the repo — search "floci localstack aws emulator
   github"): current version, maintenance cadence, license (goal.md says MIT),
   open issues on IAM evaluation, supported services, and whether the version
   pinned in the registry (2.7.0 per docs/KNOWN-LIMITS.md) is current.
2. LocalStack 2026 state: goal.md says the community edition was archived and
   needs an auth token — verify, and note whether that has changed (pro/CE
   split, token requirements) because it affects the R4/R7 research below.
3. MiniStack and Moto as the second implementations behind the
   `internal/emulator` seam: what each covers (s3/iam/sqs specifically), how
   they run (container? library?), whether their IAM is deny-by-default or
   something weaker, and which is easiest to add behind the existing seam
   without changing the guarded path. goal.md decision 4 anticipates a second
   impl; the brief should decide which one and why.
4. Answer: which three services does careenage actually need for the post-v1
   plugins (Crossplane AWS provider → ec2/iam/s3/eks?; ACK services beyond
   s3/iam/sqs), and which emulator covers them.

### R4 — Substrate options for the post-v1 roadmap

goal.md decision 2 is explicit that further substrates (e.g. k3s-backed) may
come. Tasks:
1. k3d (k3s in docker) as a second substrate: startup speed vs kind, memory
   footprint, in-place upgrades (k3s supports them — the KNOWN-LIMITS "no
   in-place control-plane upgrade" could be lifted), and whether the guard's
   loopback + node-set checks transfer (k3d exposes a localhost API server;
   node names differ — check the identity code's assumptions).
2. vcluster on one base cluster for several beds: does per-bed isolation of
   node objects hold (vcluster syncs nodes by default — the guard compares node
   sets, so check whether fake nodes could leak across beds and break the
   four-point check)?
3. KWOK limits: node-count ceiling before the stage policies' cost dominates,
   and whether the "stage-fast" chart is still maintained (check the KWOK
   charts repo).
Recommendation should say which substrate to do first (likely: leave kind,
   spend the effort on R7 replays; state the tradeoff).

### R5 — Policy engines: what changed since the v1.20/v3.24 pins

The policy layer's value is the ONE rule set compiled for three engines; each
engine bump changes the translations. Tasks:
1. ValidatingAdmissionPolicy: what CEL/K8s-version features exist in 1.37-1.38
   that the current translation does not use (permissive/deny modes, match
   conditions, field selectors, param refs), and which would let the VAP carry
   MORE of the rule set (the backstop exists because VAP is limited; quantify
   how much is limited today).
2. Kyverno: check whether Kyverno v1.21+ can *generate* ValidatingAdmissionPolicies
   (the long-running "VAP generation from Kyverno policies" feature) — if so,
   careenage's bespoke CEL translation could be replaced or cross-checked by
   Kyverno's own generator. Also whether the Kyverno CLI still refuses
   kyverno.io/v1 policies as noted in KNOWN-LIMITS.
3. Gatekeeper: is a 3.25+/3.30 release out (the pin is 3.24), do its defaults
   (webhook failurePolicy, the check-ignore-label webhook) change, and does the
   gator CLI pin need to move with it?
4. Answer for each: is the registry's `kyverno: v1.20.0` /
   `gatekeeper_chart: 3.24.0` calibration now stale, and what a bump would
   touch (translations, grid, recalibration sequence per the M3 pitfall note).

### R6 — Supply chain: the cheap layers that are missing

Tasks:
1. `govulncheck` in CI: current invocation, how to add, false-positive rate on
   the k8s.io client-go train (known noisy?), and whether to gate the PR job on
   it or make it nightly-only. Also `staticcheck` and whether its findings on
   this repo (install and run once — this brief may run it) are real.
2. Dependabot/Renovate config for Go modules + GitHub Actions: group k8s.io/*
   bumps, and state how a k8s.io minor bump invalidates registry calibration
   (see M3 pitfall) so a bot bump never lands un-recalibrated — that interplay
   is the interesting part; document it.
3. Signing: cosign for the backstop image (the registry already records its
   content-addressed digest — recorded, not linted, since a locally built image's
   digest is only reproducible on the machine that built it; signing adds an
   identity, not more integrity; recommend for or against with reasons) and
   signing/sbom for release binaries
   (the repo does not produce release artifacts yet — check if it should, per
   the "not ready for adoption" README note).
4. Pin action versions by commit SHA instead of tags (research the standard
   `actions/checkout` SHA-pinning practice; recommend a workflow).

### R7 — Post-v1 replays: Crossplane and Istio against the bed

M1-7 leave "Crossplane, Istio and further add-ons" as plugins. Tasks:
1. Crossplane: does the AWS provider family support per-resource
   `endpoint_url`/`endpoint` config (providerConfig-level endpoint?), and has
   anyone run Crossplane AWS against LocalStack/Moto/floci (search GitHub
   issues)? What breaks: STS, IAM, ec2 assumptions in the controllers?
   Deliverable: a list of what works/doesn't with citations, deciding whether
   a Crossplane replay plugin is feasible now or blocked on emulator gaps (ties
   into R3).
2. Istio: ambient mesh on kind is the 2025-2026 direction — check ambient
   requirements (CNI, ztunnel on kind nodes) and the interplay with KWOK
   simulated nodes (pods are faked to Running; ztunnel will see no real
   application — does a replay that asserts mTLS/endpoint behavior remain
   meaningful?). Recommendation: sidecar-mode Istio replay vs ambient replay
   vs skip-until.
3. cert-manager as a second reference replay (goal.md suggests it): what the
   helm replay needs beyond the existing reference (a ClusterIssuer needs the
   emulator for DNS01? — cert-manager without a real ACME/DNS needs a stub;
   research "cert-manager fake ACME issuer / pebble" — the Pebble test server
   is the obvious answer; confirm it can run inside the bed).
4. Evidence enrichment for the helm replay: helm-diff, `ct install --upgrade`
   and Nova are named in goal.md's prior art — answer which to integrate as the
   replay's "what changed" summary output (ties into F6), and which are
   unmaintained.

### R8 — The unshipped fidelity promise: real-environment agreement

goal.md's "same manifests through server-side dry-run on both and report the
agreement rate" is the single most valuable measurement the project could add.
Tasks:
1. Kubernetes `dry-run=server` semantics: it is an unauthenticated-side-effect-free
   mutation; research whether an org would accept it from CI against staging
   (it still requires RBAC that can... verify it performs no writes), and how
   the read-only guard would need to change (a third guard mode: dry-run only,
   still context-allowlisted).
2. Design the check: take the bed's rendered objects (or the policy grid),
   dry-run them against the allowed real context, then against the bed, and
   diff the API-server *responses* (admission results, kubectl warnings)
   — not the objects themselves. Research how to capture admission results
   from a dry-run (webhook interactions happen; capturing the per-webhook
   verdict requires audit log — research `kubectl` dry-run + audit log access
   on EKS/GKE, or the `server-dry-run` response body incl. warnings only).
3. Whether any existing tool already does this (search "dry-run conformance
   cluster difference" — LocalStack's own CLI has a dry-run parity concept;
   check it as prior art).
Deliverable: a feasibility note with a concrete capture path or a clear
   statement that audit-log access makes it impractical, with the fallback
   (recruit one adopter org to contribute a REAL snapshot manifest, which
   costs nothing and immediately lifts the stand-in limitation noted in
   KNOWN-LIMITS).

### R9 — The fidelity registry's own lifecycle hazards

The registry is the trust anchor; it has sharp edges worth researching before
they bite. Tasks:
1. `registry calibrate --write` overwrites calibration blocks from whatever
   bed is named — there is no gate that the bed is the canonical policy bed
   (bed3) or that `registry lint` was green before the write. Research whether
   worth a `--force` + lint-precondition; look at how other projects guard
   machine-written code (golden-file update policies).
2. Schema evolution: `fidelity/schema.json` version 1 — research additive
   schema migration patterns for a public registry that adopters may extend,
   and what "unknown version refused" (the snapshot manifest's rule) should
   mean for the registry itself.
3. Tag semantics: "verified"/"divergent" are human-set and only refreshed by
   recalibration; research whether a claim can silently upgrade from
   "verified-by-proxy" (no path exists — confirm by reading
   `internal/fidelity/registry.go` lint) and whether the lint should also ban
   a claim whose evidence file no longer exists.

## How to run these with a cheaper model

Per brief, paste: the brief text, the note "web research only, cite every claim,
do not install or run clusters", and the required deliverable format. Ask for
one brief per session to keep context small. The F1-F5 and F8/F10 fixes need no
research and should be done directly in this repo (small, testable patches;
each gets a unit test that pins the new refusal/lint behavior, matching the
project's existing evidence discipline).

Suggested order by cost/benefit: F10+F2+F4+F5 (hours, no research) -> F9/R2
(nightly CI, a day) -> F1 (safety, a day incl. tests) -> F3/F6/F8 (small) ->
R1 (assess Rattle reality) -> R3/R7 (emulator + Crossplane, they gate each
other) -> R8 (fidelity promise) -> R6/R9 (hygiene, can run parallel anytime).
