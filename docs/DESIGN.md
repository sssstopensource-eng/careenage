# Design

This document explains **why** each rule exists. The README stays short and
describes the present; rationale lives here.

## The one idea

A check that can pass without checking anything is worse than no check, because
it buys false confidence. Every rule below exists to close a specific way a check
can pass falsely, or a tool can reach a real environment.

## Safety: fail closed, by construction

### Every bed gets a run identity

On creation, a random per-run ID is written into the cluster and a copy is kept
locally with mode 0600. Before any write, four facts are checked: the API server
is on loopback or a declared CI host; the node names are the bed's; the server
minor is the expected one; and the run ID matches.

*Why:* a real cluster cannot hold the ID, so a run cannot be repointed at one.
The node-name and minor checks catch the subtler failure where a run is pointed
at a *different local* cluster of the same shape. This is enforced in the core
library, so no bed can opt out.

### A private kubeconfig per bed

Every bed writes its own kubeconfig to a private path and never reads or writes
`~/.kube/config`.

*Why:* a login in another terminal can repoint the shared current context
mid-run. Per-bed kubeconfigs remove that race entirely.

### One kubectl and helm path

A single wrapper injects `--kubeconfig` and `--context` itself and refuses any
caller-supplied `--context`, `--kubeconfig`, `--server`, `--token` or `--as`.

*Why:* if any code path can pass its own targeting flags, the guard is
advisory, not enforced. A test fails the build on any raw `exec.Command`
outside `internal/execx`.

### A verb allowlist

Tools that write into real-looking namespaces may only use get, apply,
server-side dry-run, rollout, exec and logs, and only into namespaces labelled as
owned by the run.

*Why:* the wrapper owns the target; a tool should not be able to delete inside a
cluster even by accident. A clean start means destroy and recreate the bed.

### Environment scrubbing

`AWS_*`, `KUBE*`, `HELM_KUBE*` and `TF_VAR_*` are dropped; the AWS config and
credentials files are pointed at `/dev/null`; IMDS is disabled; the emulator
endpoint is forced.

*Why:* even a tool that ignores our flags must not find a real credential. This
is belt-and-braces on top of the flag refusal.

## Correctness: a check may never pass on nothing

- **One exit-code contract.** Only 0 and 1 count as proof a check ran. A refusal
  (4) or a transient download failure (3) is not a pass.
- **Fail runs that saw nothing.** Zero samples, an empty input set, both sides
  failing, or a webhook never called all produce `RUN INVALID`.
- **A negative control per check.** A deliberately broken variant must turn the
  check red, and the registry records that this has been shown.
- **Read the system under test.** Take names, bindings and generated objects from
  the live cluster and logs, never from the code under test.
- **Compare by UID, generation and content hash,** never `resourceVersion`.
- **Bounded waits.** Probes run continuously through the apply, then a bounded
  settle window; nothing blocks forever.

## Fidelity: measured, versioned, honest

- **Serve the environment's own CRDs** and run a drift check before every suite.
  Accepted differences go in an allowlist with a reason.
- **Pin controllers by fingerprint** when versions are not published.
- **Read versions from the infra repo, not the bed.**
- **Keep a fidelity registry** where each check has a positive case, a negative
  case, an oracle, and a tag from `undefined` to `verified`. Only a direct oracle
  earns `verified`. Each check's `calibrated_against` block hashes the emulator
  digest, the pins and the CRDs that matter, so any change invalidates it.

## Architecture

Guard, lifecycle and probe code lives once, in the core. Beds are data and
replays are plugins. If a new bed or replay needs code copied from another, that
code moves into the core.
