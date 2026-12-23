# drydock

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

## Status

Early. Milestone 1 (guarded bed) is being built. Nothing here is ready for
adoption yet.

## Layout

```
cmd/drydock            the single binary (CLI + exit-code contract)
internal/exitcode      the one exit-code contract
internal/config        the org config file (all org-specific values)
internal/scrub         environment scrubbing for every child process
internal/guard         run identity and the four-point pre-write check
internal/execx         the one guarded kubectl/helm path
internal/substrate     the Substrate interface (create/destroy/kubeconfig/identity)
internal/substrate/kind  the kind implementation (v1)
internal/emulator      the emulator seam
internal/emulator/floci  the floci implementation (v1)
internal/bed           bed lifecycle
configs/example-org.yaml  the example org config the test suite runs against
```

## Design and limits

- `docs/DESIGN.md` — why each principle exists.
- `docs/KNOWN-LIMITS.md` — what the replica does not reproduce, from day one.

## Try it

Requires Docker, Go 1.24+, and `kind` on PATH.

```sh
go build -o drydock ./cmd/drydock
./drydock bed up   --config configs/example-org.yaml --name bed1
./drydock verify   --config configs/example-org.yaml --name bed1
./drydock bed down --config configs/example-org.yaml --name bed1
```

Every org-specific value comes from the config file. The repo ships an example
config for a fictional org ("acme"); the test suite runs against it.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Pass |
| 1 | The change fails |
| 2 | The baseline (from-ref) fails or can't be checked |
| 3 | Transient download failure; the only code CI retries |
| 4 | Refused: wrong target, wrong minor or unsafe input |

Only 0 and 1 count as proof that a check ran.
