# HANDOFF — careenage

Entry point for a new session. Read this first, then `goal.md` (the authoritative
spec), then start milestone 4.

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

Milestones **1, 2 and 3 are complete and proven green** (see `## Proofs`). All of
it is on branch **`milestone-3-policy-registry`**, pushed to both remotes and NOT
yet merged: `main` (both remotes) still points at the milestone-2 import.

```
8410be7 HANDOFF: record the milestone 3 head and the proof runtimes
c233add Milestone 3: policy and fidelity registry, proven green
c250007 Policy: install the layer into a bed, and a fail-closed backstop webhook
cec99e6 Policy: one rule set, three translations, one value grid
fd6b8cb Pin the offline policy tools by artifact digest
bc1b35b Milestone 2: ACK and kro reconcile against the emulator   <- main
```

Push verified: `8410be70…` is what `origin` and `gitlab` hold for the branch.
Open a PR/MR from these links when the milestone should land:

- https://github.com/sssstopensource-eng/careenage/pull/new/milestone-3-policy-registry
- https://gitlab.com/sssst.open.source/careenage/-/merge_requests/new?merge_request%5Bsource_branch%5D=milestone-3-policy-registry

Next work goes on a new branch off `milestone-3-policy-registry` (or off `main`
once it is merged) and lands via PR.

## Next: milestone 4 (from goal.md)

> **Drift.** CRD snapshots are read from a read-only real context (in tests, a
> second kind cluster stands in). The drift check gates the suite, the allowlist
> is enforced, and controller fingerprinting works.

What that means in this tree:

- A `snapshot` command that is the ONLY code allowed to touch a real kubeconfig
  context: allowlisted by `config.ReadOnlyContexts` (empty list = no real access
  possible), never reading Secrets, pod specs or logs, writing a versioned
  manifest that can be committed.
- A **drift check** that compares the served CRDs against that manifest and gates
  the suite, with an allowlist whose entries carry a reason.
- **Controller fingerprinting** by hashed CRD schema, for controllers that
  publish no version.

Reuse what exists rather than inventing a second mechanism:

- `internal/fidelity.(LiveSource).CRDHash` already hashes a CRD's served schemas
  in a stable order (sorted versions, canonical JSON, sha256). The registry's
  `crds:` blocks are hashes of the same shape.
- `internal/execx.Guard` is the one path for external calls, and
  `config.ContextAllowed` is the read-only-context allowlist; `docs/DESIGN.md`
  explains why the guard is the only writer.
- The registry's schema+lint pattern (`internal/fidelity`, `fidelity/schema.json`)
  is the precedent for "a manifest with a schema and a lint that fails CI".

## What milestone 3 added

- `internal/policy` — the rule set, its translations (rego for Gatekeeper, CEL for
  the VAP and Kyverno), the Go reference evaluator the backstop runs, the value
  grid, the rendered in-cluster objects, and the offline differential runner.
- `cmd/careenage-webhook` — the fail-closed admission webhook, built from this
  source tree, loaded into the bed's nodes and registered `failurePolicy: Fail`.
- `internal/fidelity` + `fidelity/{schema.json,registry.yaml}` — the registry (19
  claims covering milestones 1-3), schema validation, lint, and calibration
  hashes with drift detection.
- `internal/tools` — the pinned testers (gator, Kyverno CLI, Chainsaw), each
  verified against the SHA-256 of its exact artifact.
- `configs/policy-bed.yaml`, `test/chainsaw/policy/`, `test/integration/milestone3.sh`.

New commands: `policy test|grid|verify`, `registry lint|show|calibrate`,
`tools install|list`, and `bed up --source-dir` (needed to build the backstop).

## Layout

```
cmd/careenage             CLI + exit-code contract
cmd/careenage-webhook     the fail-closed admission webhook a bed runs in-cluster
internal/exitcode         the one exit-code contract (0/1/2/3/4)
internal/config           org config (all org-specific values)
internal/bedspec          declarative bed spec (topology only)
internal/scrub            env scrubbing for every child process
internal/guard            run identity + four-point pre-write check
internal/execx            the one guarded kubectl/helm path + ownership guard
internal/substrate        Substrate interface (+ kind implementation)
internal/emulator         emulator seam (+ floci implementation, IAM provisioning)
internal/addons           ACK + kro + Gatekeeper installers
internal/policy           rule set, engine translations, value grid, backstop, verify
internal/fidelity         fidelity registry: schema, lint, calibration, drift
internal/tools            pinned testers (gator, Kyverno CLI, Chainsaw)
internal/bed              bed lifecycle (incl. the policy layer install)
configs/example-org.yaml  example org config (fictional "acme")
configs/example-bed.yaml  example bed spec (milestones 1-2)
configs/policy-bed.yaml   bed with the admission-policy layer
fidelity/schema.json      the registry's contract
fidelity/registry.yaml    what the replica claims, and what each claim is worth
test/chainsaw/policy      declarative assertions run against a live bed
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
```

State (run identity, kubeconfigs, rendered objects) lives outside the repo,
default `~/.careenage`, override with `CAREENAGE_HOME`. Pinned testers live in
`$CAREENAGE_TOOLS` (default `~/.careenage/tools`) so they are cached across beds.

## Proofs

All three are shell scripts; each needs Docker running and `kind`, `kubectl`,
`helm`, `go` on PATH (milestones 1 and 2 also use `aws`). They create real
clusters and are slow.

```sh
test/integration/milestone1.sh   # guarded bed: verify 0; foreign-namespace write,
                                 # delete, caller --context, foreign cluster -> 4
test/integration/milestone2.sh   # ACK s3/iam/sqs + kro reconcile against floci;
                                 # scoped SQS user allowed in-grant, denied outside
test/integration/milestone3.sh   # offline differential (gator + Kyverno CLI), the
                                 # policy bed, the grid through the API server,
                                 # Chainsaw, the fail-open/fail-closed scenario, and
                                 # the registry lint + its tampered-value control
```

## Environment prerequisites

- **Docker Desktop running** (kind needs it). Its VM has a memory cap, and that
  cap is what limits concurrent beds: one bed is comfortable, two is not always.
- Tools: `go` (1.24+), `kind`, `kubectl`, `helm`, `aws`, `gitleaks`, `glab`.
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

## Pitfalls learned the hard way (read before milestone 4)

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

Milestone 3:

- **A source change to the policy layer invalidates the registry calibration.**
  The backstop image digest is a calibration pin, and Go compiles the whole
  `internal/policy` package into that image, so touching ANY file in it (even a
  comment-free constant like the exempt-namespace list) changes the image ID and
  `registry lint --name BED` then reports drift for every check. Expected
  sequence after such a change: bring a bed up, `careenage registry calibrate
  --name BED --write`, then re-run `milestone3.sh`.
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
