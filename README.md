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

Milestones 1 and 2 are complete and proven green:

1. **Guarded bed.** A declarative bed comes up (kind + floci with IAM enforcement
   on), the guards hold, and the tool refuses when pointed at a different cluster.
2. **Controllers against the emulator.** The ACK controllers (s3, iam, sqs) and
   kro reconcile against floci, and the SQS controller runs as a scoped emulator
   user that is denied outside its grant.

Not ready for adoption yet.

## Layout

```
cmd/careenage             the single binary (CLI + exit-code contract)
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
internal/addons           the ACK and kro installers
internal/bed              bed lifecycle
configs/example-org.yaml  the example org config the test suite runs against
configs/example-bed.yaml  the example declarative bed spec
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

## Try it

Requires Docker, Go 1.24+, `kind` and `kubectl` on PATH.

```sh
go build -o careenage ./cmd/careenage
./careenage bed up   --config configs/example-org.yaml --bed configs/example-bed.yaml --name bed1
./careenage verify   --config configs/example-org.yaml --name bed1
./careenage kubectl  --config configs/example-org.yaml --name bed1 -- get nodes
./careenage bed down --config configs/example-org.yaml --name bed1
```

The org config holds every org-specific value; the bed spec holds topology only.
The repo ships an example of each for a fictional org ("acme"), and the test
suite runs against them. The full milestone-1 proof is
`test/integration/milestone1.sh`.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Pass |
| 1 | The change fails |
| 2 | The baseline (from-ref) fails or can't be checked |
| 3 | Transient download failure; the only code CI retries |
| 4 | Refused: wrong target, wrong minor or unsafe input |

Only 0 and 1 count as proof that a check ran.

## Design and limits

- `docs/DESIGN.md` — why each principle exists.
- `docs/KNOWN-LIMITS.md` — what the replica does not reproduce, from day one.
