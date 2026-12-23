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

Milestones **1 and 2 are complete and proven green** (see `## Proofs`). All work
is on branch **`milestone-1-guarded-bed`**, which is also what `main` points at
(initial import — same commit). Future work goes on a new branch and lands via PR.

```
bc1b35b Milestone 2: ACK and kro reconcile against the emulator
9cf5ebe Rename drydock -> careenage; finish milestone 1
e8e92f6 Milestone 1: guarded bed proven green; fix floci banner match
6228760 Scaffold drydock core: guards, config, substrate, emulator seam, bed lifecycle
```

## Next: milestone 3 (from goal.md)

> **Policy and fidelity registry.** Admission policies are tested with positive
> and negative cases, including a fail-closed backstop webhook for when the main
> policy webhook fails open. The fidelity registry, its schema, its lint and the
> calibration hashes are in place.

Named tools from goal.md: **Gatekeeper** (including `gator`), **Kyverno CLI**,
**ValidatingAdmissionPolicy**; assertions via **Chainsaw**. The fidelity registry
is a schema-validated YAML file with lint in CI: each check has a positive case, a
negative case, an oracle, a tag (`undefined` … `verified`), and a
`calibrated_against` block hashing the emulator digest, pins and CRDs.

## Layout

```
cmd/careenage             CLI (bed up/down, verify, kubectl) + exit-code contract
internal/exitcode         the one exit-code contract (0/1/2/3/4)
internal/config           org config (all org-specific values)
internal/bedspec          declarative bed spec (topology only)
internal/scrub            env scrubbing for every child process
internal/guard            run identity + four-point pre-write check
internal/execx            the one guarded kubectl/helm path + ownership guard
internal/substrate        Substrate interface (+ kind implementation)
internal/emulator         emulator seam (+ floci implementation, IAM provisioning)
internal/addons           ACK + kro installers
internal/bed              bed lifecycle
configs/example-org.yaml  example org config (fictional "acme")
configs/example-bed.yaml  example bed spec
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
```

State (run identity, kubeconfigs) lives outside the repo, default `~/.careenage`,
override with `CAREENAGE_HOME`.

## Proofs

Both are shell scripts; each needs Docker running and `kind`, `kubectl`, `helm`,
`aws`, `go` on PATH. They create real clusters and are slow (minutes).

```sh
test/integration/milestone1.sh   # guarded bed: verify 0; foreign-namespace write,
                                 # delete, caller --context, foreign cluster -> 4
test/integration/milestone2.sh   # ACK s3/iam/sqs + kro reconcile against floci;
                                 # scoped SQS user allowed in-grant, denied outside
```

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
