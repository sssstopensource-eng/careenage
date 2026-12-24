# careenage

An open-source, high-fidelity local replica of a production Kubernetes and AWS
platform. It exists to do two things locally that normally need a real
environment:

1. **Prove platform guardrails.** Admission policies, IAM scoping and controller
   behaviour, exercised against a cluster that looks like production.
2. **Replay a platform change.** Apply the infra repo at the last deployed ref,
   then at the proposed ref over the same state, and assert nothing broke or was
   recreated.

A bed is a kind cluster plus KWOK nodes plus a local AWS emulator, wired so it is
close enough to the real thing that a pass means something — and honest about how
close, via a fidelity registry.

The name: a careenage is where a vessel is hauled out of the water to be
inspected and repaired before it goes back in.

## Status

Milestones 1 through 7 are complete and proven green:

1. **Guarded bed.** A declarative bed comes up (kind + floci with IAM enforcement
   on), the guards hold, and the tool refuses when pointed at a different cluster.
2. **Controllers against the emulator.** The ACK controllers (s3, iam, sqs) and
   kro reconcile against floci, and the SQS controller runs as a scoped emulator
   user that is denied outside its grant.
3. **Policy and fidelity registry.** One rule set compiled for three enforcement
   engines, tested with positive and negative cases, including a fail-closed
   backstop webhook for when the main policy webhook fails open — and a registry
   that says what each pass is worth, with calibration hashes that fail the lint
   when the bed moves under them.
4. **Drift.** A read-only `snapshot` command captures a committed manifest of a
   real environment (the only code allowed to touch a real context, gated by an
   allowlist and a read-only guard), and a `drift` check compares a bed's served
   CRDs against that manifest and fails the run on any difference not covered by
   an allowlist entry that carries a reason.
5. **Replay.** A plugin applies an infra repo's ref A and then ref B over the same
   state, with probes through the apply and a bounded settle, and reports whether
   anything broke or was recreated — compared by UID, generation and content hash,
   never `resourceVersion`. Terraform refs are read with a real HCL parser and
   refused when they could reach a real cloud.
6. **KWOK topology.** A bed mixes real kind nodes with KWOK simulated ones, so a
   declared node topology — labels, taints, capacity, zones — is reproduced
   affordably, and a simulated node still takes a real workload.
7. **CI adapters.** A reusable GitHub Action and a GitLab CI component declare
   the same inputs and both invoke ONE shared body (`ci/adapter.sh`), which
   enforces the exit-code contract in exactly one place; `careenage ci conform`
   fails the build when an adapter grows logic of its own.

Not ready for adoption yet.

## Layout

```
cmd/careenage             the single binary (CLI + exit-code contract)
cmd/careenage-webhook     the fail-closed admission webhook a bed runs in-cluster
internal/exitcode         the one exit-code contract
internal/config           the org config file (all org-specific values)
internal/bedspec          the declarative bed spec
internal/scrub            environment scrubbing for every child process
internal/guard            run identity and the four-point pre-write check
internal/execx            the one guarded kubectl/helm path
internal/substrate        the Substrate interface (create/destroy/kubeconfig/identity)
internal/substrate/kind   the kind implementation (v1)
internal/emulator         the emulator seam
internal/emulator/floci   the floci implementation (v1)
internal/addons           the ACK, kro and Gatekeeper installers
internal/policy           the rule set, its engine translations and the value grid
internal/fidelity         the fidelity registry: schema, lint and calibration
internal/snapshot         environment snapshot (read-only capture) + the drift check
internal/infra            read the infra repo (HCL) + refuse cloud-reaching Terraform
internal/replay           the replay framework: state, probes, comparison, plugins
internal/tools            the pinned testers (gator, Kyverno CLI, Chainsaw)
internal/bed              bed lifecycle
configs/example-org.yaml  the example org config the test suite runs against
configs/example-bed.yaml  the example declarative bed spec
configs/policy-bed.yaml   a bed with the admission-policy layer
fidelity/schema.json      the registry's contract
fidelity/registry.yaml    what the replica claims, and what each claim is worth
snapshot/schema.json      the snapshot manifest's contract
snapshot/example-manifest.yaml  an example committed snapshot
snapshot/drift-allowlist.yaml   accepted drift, each entry with a reason
test/replay/fixture       the reference replay's chart and its replay/helm.yaml
test/chainsaw             declarative assertions run against a live bed
test/integration          the milestone proofs
```

## Guards

Every bed gets a **run identity**: a random per-run ID written into the cluster,
with a local copy at mode 0600. Before any write, four facts are checked — the
API server is on loopback or a declared CI host, the node names are the bed's,
the server minor is the expected one, and the run ID matches. A real cluster
cannot hold the ID, so a run cannot be repointed at one.

Every external command goes through **one guarded path**. It injects
`--kubeconfig` and `--context` itself, refuses caller-supplied targeting flags
and verbs outside the allowlist (no `delete`), and refuses any write that is not
inside a namespace owned by the run. A test fails the build on any raw
`exec.Command` outside `internal/execx`.

## Scoped identities

A bed declares the emulator IAM users it needs. Each gets only the policy
attached to it, so a controller running as that user is denied outside its grant.
The bed provisions the user, takes its access key, and writes it into the cluster
as a Secret the controller mounts. An add-on declares which scoped user it runs
as; the default is the emulator's own admin principal.

## Admission policy

A rule set lives in the core; a bed says which rules and which engines. Each rule
is compiled for every engine that carries it, and every engine is driven through
one **value grid** whose expectations are hand-written — including the boundaries
that are easy to get wrong, such as an untagged image (which Kubernetes resolves
to the mutable `latest` tag) and a registry host that is a prefix of another
host.

Three engines, each with a job:

- **ValidatingAdmissionPolicy** — in-process in the API server, so it cannot fail
  open. It carries the object-shape rules CEL expresses without out-of-band data.
- **Gatekeeper** — the policy-as-data engine, and the webhook whose fail-open the
  backstop exists to cover. Its validating webhook is registered `Ignore`, which
  is the chart's own default, written down explicitly so a chart that changes it
  cannot quietly change what the bed is proving.
- **The backstop** — careenage's own webhook, built from this source tree, loaded
  into the bed's nodes and registered `Fail`. When it cannot decide, it denies.

```sh
# Cluster-free: the reference implementation, the compiled rego under gator, and
# the compiled Kyverno policy under the Kyverno CLI, all against one grid.
./careenage policy test --config configs/example-org.yaml

# Against a live bed: every grid case through the API server, then the
# declarative Chainsaw suites. Each denial is credited to a rule using the API
# server's own message.
./careenage policy verify --config configs/example-org.yaml --name bed3

# The grid as manifests, for a caller that is not Go.
./careenage policy grid --dir /tmp/grid
```

## The fidelity registry

`fidelity/registry.yaml` is one entry per thing the replica claims: the claim,
the positive and negative case that back it, where the verdict comes from (a
direct observation, a dry run, an offline evaluator, an audit log), and a tag
from `undefined` to `verified`. Only a direct oracle earns `verified` — the lint
enforces that, because a claim that reads as stronger than it is is the failure
this file exists to prevent.

Every entry carries a `calibrated_against` block: the Kubernetes minor, the
emulator digest, the pins, and the hashes of the CRD schemas that matter. Any
change to those invalidates the entry, and the lint says so rather than letting a
stale claim keep reading as verified.

The registry declares the one bed it is calibrated to (`canonical_bed`), and
`calibrate --write` refuses a write from any other bed, a pin the bed cannot
supply, or a lint finding the write would introduce — `--force` overrides the
first two and says so. The file is replaced atomically, because losing it loses
every claim at once. The lint also checks that a claim's evidence is still there:
a claim cannot rot the way an unrun proof does, but it can cite a proof that was
renamed away and go on reading as verified.

```sh
./careenage registry show                        # what is claimed, and what it is worth
./careenage registry lint                        # schema + the rules a schema cannot express
./careenage registry lint --name bed3            # also recompute every hash from the bed
./careenage registry calibrate --name bed3 --write   # refresh the numbers, touch no tag
```

## Drift and snapshots

`snapshot capture` is the **only** command allowed to touch a real kubeconfig
context. It is gated by the org config's `readOnlyContexts` allowlist (an empty
list refuses every real context), it reads through a **read-only** guard (reads
only — never a write, and never Secrets, pod specs or logs), and it writes a
versioned, schema-validated manifest you commit. `snapshot drift` compares a
bed's served CRDs against that manifest — never against a live cluster — and
fails on any difference not covered by an allowlist entry that carries a reason.
A controller that publishes no version is pinned by the SHA-256 of the CRD schema
it serves, the same hash the fidelity registry records.

```sh
# Capture a manifest from an allowlisted real context (read-only).
./careenage snapshot capture --config configs/example-org.yaml \
  --context acme-staging-admin --out snapshot/manifest.yaml

# Compare a bed against the committed manifest.
./careenage snapshot drift --config configs/example-org.yaml --name bed4 \
  --manifest snapshot/manifest.yaml
```

## Replay

`replay run` applies an infra repo's ref A and then ref B **over the same state**
and reports whether anything broke or was recreated. The comparison is by UID,
generation and content hash — a UID changes only when an object is deleted and
recreated, which is exactly what must not happen; `resourceVersion` is never
compared, because it changes on every write. Probes sample the state through the
apply and consecutive samples are compared too, then a bounded settle window; a
run that saw nothing is `RUN INVALID` (exit 2), and a break or recreation is exit
1. A replay is a plugin with fixed hooks, so a new replay is a plugin, not a new
tool. Terraform refs are read with a real HCL parser and refused (exit 4) when
they could reach a real cloud.

A run can also leave a **machine-readable evidence bundle** (`--evidence PATH`):
the refs, the probe sample count, the diffs, the run's own log, a snapshot of the
fidelity registry it was measured against, and the registry claims the run backs
(`--proof PATH`). The bundle is written whatever the verdict — a red run is the
one whose evidence is worth keeping — and the CI adapters report its path so a
caller can upload it as an artifact.

```sh
./careenage replay list
./careenage replay run --config configs/example-org.yaml --name bed5 \
  --infra /path/to/infra --from <ref> --to <ref> --replay helm \
  --evidence /tmp/evidence.json --proof test/integration/milestone5.sh
```

## In CI

The exit codes are the contract, and there are exactly two adapters over one
shared body. `action.yml` (a reusable GitHub Action) and
`templates/careenage.yml` (a GitLab CI component) declare the same inputs and
both invoke `ci/adapter.sh`, which runs the CLI and enforces the contract in
exactly one place:

| code | meaning                        | CI does |
| ---- | ------------------------------ | ------- |
| 0    | pass                           | green   |
| 1    | the change fails               | red     |
| 2    | baseline failed / `RUN INVALID` | red — never a pass |
| 3    | transient (a download failed)  | the only code CI retries; once |
| 4    | refused (wrong target or input) | red, never retried |

```sh
careenage ci conform        # the adapters still delegate to the one body
```

`docs/CI.md` has the usage for both platforms; docker-in-docker is a first-class
runner mode.

## Try it

Requires Docker, Go 1.27+, `kind` and `kubectl` on PATH.

```sh
go build -o careenage ./cmd/careenage
./careenage bed up   --config configs/example-org.yaml --bed configs/example-bed.yaml --name bed1
./careenage verify   --config configs/example-org.yaml --name bed1
./careenage kubectl  --config configs/example-org.yaml --name bed1 -- get nodes
./careenage bed down --config configs/example-org.yaml --name bed1

# A bed with the admission-policy layer (Gatekeeper, a ValidatingAdmissionPolicy
# and the fail-closed backstop webhook).
./careenage tools install
./careenage bed up      --config configs/example-org.yaml --bed configs/policy-bed.yaml --name bed3
./careenage policy test --config configs/example-org.yaml
./careenage policy verify --config configs/example-org.yaml --name bed3
./careenage registry lint --name bed3
./careenage bed down    --config configs/example-org.yaml --name bed3

# A mixed kind + KWOK bed: real nodes where a container must run, simulated ones
# for the rest, so the declared node topology is reproduced affordably.
./careenage bed up --config configs/example-org.yaml --bed configs/kwok-bed.yaml --name bed6
./careenage kubectl --config configs/example-org.yaml --name bed6 -- get nodes
./careenage bed down --config configs/example-org.yaml --name bed6
```

The org config holds every org-specific value; the bed spec holds topology only.
The repo ships an example of each for a fictional org ("acme"), and the test
suite runs against them.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Pass |
| 1 | The change fails |
| 2 | The baseline (from-ref) fails or can't be checked; also `RUN INVALID`, a run that saw nothing |
| 3 | Transient download failure; the only code CI retries |
| 4 | Refused: wrong target, wrong minor or unsafe input |

Only 0 and 1 count as proof that a check ran.

## Design and limits

- `docs/GETTING-STARTED.md` — from a fresh clone to a running bed.
- `docs/DESIGN.md` — why each principle exists.
- `docs/CI.md` — how to use the GitHub Action and the GitLab CI component.
- `docs/KNOWN-LIMITS.md` — what the replica does not reproduce, from day one.
- `docs/ADVERSARIAL-REVIEW.md` — an adversarial read of v1: its findings, the
  tranches that fixed them, and the open research briefs.
- `test/integration/milestone{1,2,3,4,5,6,7}.sh` — the proofs, each with its
  negative controls.
