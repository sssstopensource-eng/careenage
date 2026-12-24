# HANDOFF — careenage

Entry point for a new session. Read this first, then `goal.md` (the authoritative
spec), then start milestone 6.

## What this is

`careenage` is an open-source, high-fidelity **local replica of a production
Kubernetes + AWS platform**: kind clusters + KWOK fake nodes + the floci AWS
emulator, so platform guardrails can be proven locally and a platform change can
be replayed before it reaches a real environment.

- Repo root: `/Users/forrestthomas/Projects/mockenv`
- Go module: `github.com/forrestthomas/careenage` (MIT)
- Spec: `goal.md` (milestones, principles, settled decisions — do not reopen
  settled decisions without the maintainer)
- Public repos:
  - https://github.com/sssstopensource-eng/careenage
  - https://gitlab.com/sssst.open.source/careenage

## Where things stand

Milestones **1, 2, 3, 4 and 5 are complete and proven green** (see `## Proofs`).

- `main` (both remotes) carries **milestones 1–4** (head `dfbabce`).
- **Milestone 5 is on branch `milestone-5-replay`**, pushed to both remotes and
  NOT yet merged, so `main` does not yet include it. Open a PR/MR to land it:
  - https://github.com/sssstopensource-eng/careenage/pull/new/milestone-5-replay
  - https://gitlab.com/sssst.open.source/careenage/-/merge_requests/new?merge_request%5Bsource_branch%5D=milestone-5-replay

Next work goes on a new branch off `milestone-5-replay` (or off `main` once it is
merged) and lands via PR.

## Next: milestone 6 (from goal.md)

> **KWOK topology.** Mixed kind and KWOK beds reproduce a declared node topology.
> A scheduling or rollout check depends on that topology and passes only with it.

What that means in this tree:

- A bed spec may declare `kwok` nodes (they are refused at load time today, in
  `internal/bedspec`, rather than silently ignored). KWOK simulates nodes cheaply,
  so a bed can declare a production-sized topology without the Docker memory a
  real node would cost.
- `internal/substrate` (kind) gains KWOK node materialisation: KWOK nodes are
  simulated `Node` objects, not containers, so the topology is declared in the
  bed spec and applied.
- A scheduling or rollout check that DEPENDS on the topology (a rollout that needs
  the node count or a zone spread) must pass only WITH the topology, and fail
  without it - that negative control is the milestone.

Reuse what exists rather than inventing a second mechanism:

- `internal/replay` already compares observed state by UID/generation/hash and
  already runs probes with a bounded settle, so a topology check is a plugin, not
  a new harness.
- `internal/substrate` is the seam every guard is written against; KWOK is a
  second way to make nodes, not a second substrate.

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
internal/config           org config (all org-specific values)
internal/bedspec          declarative bed spec (topology only)
internal/scrub            env scrubbing for every child process
internal/guard            run identity + four-point pre-write check
internal/execx            the one guarded kubectl/helm path (+ ReadOnly for real contexts)
internal/substrate        Substrate interface (+ kind implementation)
internal/emulator         emulator seam (+ floci implementation, IAM provisioning)
internal/addons           ACK + kro + Gatekeeper installers
internal/policy           rule set, engine translations, value grid, backstop, verify
internal/fidelity         fidelity registry: schema, lint, calibration, CRD hashing
internal/snapshot         environment snapshot (read-only capture) + the drift check
internal/infra            read the infra repo (HCL) + refuse cloud-reaching Terraform
internal/replay           replay framework: state, probes, comparison, plugins
internal/tools            pinned testers (gator, Kyverno CLI, Chainsaw)
internal/bed              bed lifecycle (incl. the policy layer install)
configs/example-org.yaml  example org config (fictional "acme")
configs/example-bed.yaml  example bed spec (milestones 1-2)
configs/policy-bed.yaml   bed with the admission-policy layer
fidelity/schema.json      the registry's contract
fidelity/registry.yaml    what the replica claims, and what each claim is worth
snapshot/schema.json      the snapshot manifest's contract
snapshot/example-manifest.yaml  an example committed snapshot
snapshot/drift-allowlist.yaml   accepted drift, each entry with a reason
test/chainsaw/policy      declarative assertions run against a live bed
test/replay               the reference replay's chart, config and tf fixture
test/integration/*.sh     milestone proofs
docs/DESIGN.md            why each principle exists
docs/KNOWN-LIMITS.md      what the replica does not reproduce
```

## Verify from a cold start

Nothing above should be taken on trust: the whole point of this project is that a
pass has evidence behind it. From a clean checkout of the branch:

```sh
go build ./... && go vet ./... && go test ./...     # fast; no cluster needed
go build -o careenage ./cmd/careenage

bash test/integration/milestone1.sh                 # ~4 min
bash test/integration/milestone2.sh                 # ~10 min
bash test/integration/milestone3.sh                 # ~12 min
bash test/integration/milestone4.sh                 # ~6 min
bash test/integration/milestone5.sh                 # ~10 min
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
# state and reports whether anything broke or was recreated.
./careenage replay list
./careenage replay run --config configs/example-org.yaml --name bed5 \
  --infra /path/to/infra --from REF_A --to REF_B --replay helm
```

State (run identity, kubeconfigs, rendered objects) lives outside the repo,
default `~/.careenage`, override with `CAREENAGE_HOME`. Pinned testers live in
`$CAREENAGE_TOOLS` (default `~/.careenage/tools`) so they are cached across beds.

## Proofs

All five are shell scripts; each needs Docker running and `kind`, `kubectl`,
`helm`, `go` on PATH (milestones 1 and 2 also use `aws`; milestone 4 also uses
`jq` and `ruby`; milestone 5 also uses `git`). They create real clusters and are
slow.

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
```

## Environment prerequisites

- **Docker Desktop running** (kind needs it). Its VM has a memory cap, and that
  cap is what limits concurrent beds: one bed is comfortable, two is not always.
- Tools: `go` (1.24+), `kind`, `kubectl`, `helm`, `aws`, `git`, `jq`, `ruby`,
  `gitleaks`, `glab`.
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

Milestone 3:

- **A source change to the policy layer invalidates the registry calibration.**
  The backstop image digest is a calibration pin, and Go compiles the whole
  `internal/policy` package into that image, so touching ANY file that reaches it
  (including `internal/execx`, which the policy package imports) changes the image
  ID and `registry lint --name BED` then reports drift for every check. Expected
  sequence after such a change: **rebuild `./careenage` from the current source**,
  bring a bed up, `careenage registry calibrate --name BED --write`, commit the
  recalibrated registry, then re-run `milestone3.sh`. Both steps matter: a stale
  `./careenage` records values from the old code, and (before the fix below) the
  image ID changed on every build, so the recalibrated pin could never hold. The
  image digest is now content-addressed (`fidelity.ImageDigest` hashes the image's
  layers, not its time-stamped ID) and the backstop build is deterministic
  (mtimes pinned, `-buildvcs=false`), so the recalibrated pin does hold for a
  later build.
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
  (builds twice, requires the same ID, and asserts the binary carries no VCS
  stamp) pin the behaviour.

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
