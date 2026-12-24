# HANDOFF — careenage

Entry point for a new session. Read this first, then `goal.md` (the authoritative
spec), then start milestone 3.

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

Milestones **1, 2 and 3 are complete and proven green** (see `## Proofs`). All work
is on branch **`milestone-3-policy-registry`**, which is not yet merged to `main`
(`main` still points at the milestone-2 import). Future work goes on a new branch
and lands via PR.

```
c233add Milestone 3: policy and fidelity registry, proven green
c250007 Policy: install the layer into a bed, and a fail-closed backstop webhook
cec99e6 Policy: one rule set, three translations, one value grid
fd6b8cb Pin the offline policy tools by artifact digest
bc1b35b Milestone 2: ACK and kro reconcile against the emulator
```

## Next: milestone 4 (from goal.md)

> **Drift.** CRD snapshots are read from a read-only real context (in tests, a
> second kind cluster stands in). The drift check gates the suite, the allowlist
> is enforced, and controller fingerprinting works.

What that means in this tree: a `snapshot` command that is the only code allowed
to touch a real context (allowlisted context only, never Secrets, pod specs or
logs), a versioned schema-validated manifest that can be committed, a drift check
that compares the served CRDs against that manifest with a reason-bearing
allowlist, and controller fingerprinting by hashed CRD schema. The fidelity
registry already carries CRD schema hashes (`crds:` in each `calibrated_against`
block), so the drift check should reuse that hashing rather than invent a second
one.

## What milestone 3 added

- `internal/policy` — the rule set, its translations (rego for Gatekeeper, CEL for
  the VAP and Kyverno), the Go reference evaluator the backstop runs, the value
  grid, the rendered in-cluster objects, and the offline differential runner.
- `cmd/careenage-webhook` — the fail-closed admission webhook, built from this
  source tree, loaded into the bed's nodes and registered `failurePolicy: Fail`.
- `internal/fidelity` + `fidelity/{schema.json,registry.yaml}` — the registry, its
  schema validation, its lint, and the calibration hashes with drift detection.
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

## Build, test, run

```sh
go build ./... && go vet ./... && go test ./...
go build -o careenage ./cmd/careenage
./careenage bed up   --config configs/example-org.yaml --bed configs/example-bed.yaml --name bed1
./careenage verify   --config configs/example-org.yaml --name bed1
./careenage kubectl  --config configs/example-org.yaml --name bed1 -- get nodes
./careenage bed down --config configs/example-org.yaml --name bed1

# The policy layer (needs --source-dir to build the backstop webhook's image).
./careenage tools install
./careenage bed up        --config configs/example-org.yaml --bed configs/policy-bed.yaml --name bed3
./careenage policy test   --config configs/example-org.yaml
./careenage policy verify --config configs/example-org.yaml --name bed3
./careenage registry lint --name bed3
./careenage bed down      --config configs/example-org.yaml --name bed3
```

State (run identity, kubeconfigs) lives outside the repo, default `~/.careenage`,
override with `CAREENAGE_HOME`.

## Proofs

All three are shell scripts; each needs Docker running and `kind`, `kubectl`,
`helm`, `go` on PATH (milestones 1 and 2 also use `aws`). They create real
clusters and are slow: milestone 3 takes about twelve minutes end to end.

```sh
test/integration/milestone1.sh   # guarded bed: verify 0; foreign-namespace write,
                                 # delete, caller --context, foreign cluster -> 4
test/integration/milestone2.sh   # ACK s3/iam/sqs + kro reconcile against floci;
                                 # scoped SQS user allowed in-grant, denied outside
test/integration/milestone3.sh   # offline differential (gator + Kyverno CLI), the
                                 # policy bed, the grid through the API server,
                                 # Chainsaw, the fail-open/fail-closed scenario,
                                 # and the registry lint + its tampered-hash control
```

`milestone3.sh` needs `docker`, `kind`, `kubectl`, `helm` and `go`; the pinned
testers are downloaded by `careenage tools install` (cached in `$CAREENAGE_TOOLS`,
default `~/.careenage/tools`).

## Environment prerequisites

- **Docker Desktop running** (kind needs it).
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
`url.ssh://git@github.com/.insteadof = https://github.com/`, which silently
rewrites HTTPS GitHub URLs to SSH and then uses the wrong key
(`forrestbthomas`). Do **not** edit `~/.gitconfig`; the alias sidesteps it. If a
GitHub push ever fails with "denied to forrestbthomas", the alias/key is the
thing to check.

**SSH key (already set up):** `~/.ssh/careenage_gh_ed25519.pub` is added to the
`sssstopensource-eng` GitHub account, and the `github-sssst` alias in
`~/.ssh/config` points at it. Verify with `ssh -T git@github-sssst` (expect
`Hi sssstopensource-eng!`). If a GitHub push fails with "denied to
forrestbthomas", the alias or key has been lost and must be re-checked.

## Pitfalls learned the hard way (read before milestone 3)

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
- **The policy webhook's namespace carries the restricted Pod Security profile.**
  Gatekeeper's chart labels the namespace it is installed into with the restricted
  PSA labels, so any pod installed there must satisfy the restricted profile
  (allowPrivilegeEscalation false, capabilities drop ALL, runAsNonRoot, seccomp
  RuntimeDefault). A missing field is an API-server refusal, not a policy denial,
  and it costs a full bed bring-up to find - so a unit test pins the backstop's
  own pod spec.
- **Failure policy does not disable a webhook that is answering.** It only decides
  what happens when the webhook cannot answer. Taking a webhook out means stopping
  its process.
- **Removing a Service's endpoints does not stop admission calls.** The API server
  reuses its established connection and the kernel keeps the mapping, so the
  webhook keeps answering. Wait for the *observed effect* (the verdict changing),
  never for the object.
- **A terminating pod keeps serving.** Scaling a webhook's deployment to zero is
  not enough on its own; poll until the effect appears, bounded.
- **helm resolves a `--repo` chart by its bare name.** `--repo URL chart` works;
  `--repo URL repo/chart` fails with "version not found".
- **Gatekeeper's chart installs two webhooks**: `validation.gatekeeper.sh`
  (Ignore by default) and `check-ignore-label.gatekeeper.sh` (Fail, matches
  namespace CREATE/UPDATE). With the controller down, namespace creation is
  blocked.
- **Kyverno v1.20 removed execution of the legacy `kyverno.io/v1 ClusterPolicy`.**
  The CLI refuses it outright; translate to `policies.kyverno.io/v1
  ValidatingPolicy` (CEL).
- **Gatekeeper's template compiler takes the classic rego dialect.**
  `violation contains {"msg": msg} if {...}` fails to parse; use
  `violation[{"msg": msg}] {...}`.
- **A CEL string literal has no backslash-dot escape.** A host regex written with
  an escaped dot looks right in Go and fails to compile in the engine; use plain
  string operations instead.
- **Never write a literal AWS secret-key assignment into a script.** The file
  writer redacts that pattern to `***`, silently corrupting the script and
  producing a FALSE PASS in a denial test. Build env vars with an indirection
  (see the tail of `test/integration/milestone2.sh`). Assert the *reason* a call
  failed (`AccessDenied`), not merely that it failed.
- `Guard.Helm` must use `--kube-context` (helm), not `--context` (kubectl).

## Skills worth loading

`local-platform-replica` (with `references/floci.md` and
`references/kind-as-library.md`) — captures the reusable procedure and pitfalls
for this project.
