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
server-side dry-run, rollout, exec and logs.

*Why:* the wrapper owns the target; a tool should not be able to delete inside a
cluster even by accident. A clean start means destroy and recreate the bed.

### A write is confined to an owned namespace

A write verb (apply, create, patch, label, annotate, scale, exec, and the
mutating rollout subcommands) must name an explicit namespace, and that namespace
must carry the run-id label with this run's value. A write with no explicit
namespace, or with no ownership checker wired up, is refused.

*Why:* the verb allowlist says *what* may run; ownership says *where* it may
land. Without it, an `apply` could touch a real-looking namespace that is not the
bed's. Refusing when ownership cannot be proven — rather than allowing by default
— is the same fail-closed rule as everywhere else.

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

**Beds are data.** A bed is a declarative spec file (topology: nodes, zones,
taints, the Kubernetes minor, whether to mirror the registry). Org-specific
values — registry host, account ID, region — never appear in a bed spec; they
come from the org config. A declaration this version cannot honour is refused at
load time rather than silently ignored, so a declared feature is never a no-op.

**The substrate is a seam.** The core talks to a cluster only through a small
`Substrate` interface (create, destroy, kubeconfig, identity) that leaks no
kind-specific types. Every guard is written against the interface, so a different
backend could be added without touching them.

**The emulator is a seam.** Checks never talk to the emulator directly; they go
through an interface that owns the endpoint, the dummy credentials, the IAM users
and policies, and the image digest. Because floci silently ignores a mis-spelled
enforcement flag, the seam confirms enforcement by reading floci's own startup
banner rather than trusting the flag it sent.

**Add-ons against the emulator.** Controllers reach the emulator through endpoint
overrides, and two things are easy to get wrong. The override is global and
hijacks the controller's startup STS `GetCallerIdentity` call, so the STS endpoint
is set *separately*; and an `http://` endpoint also needs the controller's
explicit "allow unsafe endpoint URL" flag, or it is rejected. An add-on that
declares a scoped user mounts that user's credentials; the default is the
emulator's admin principal. Every install goes through the guarded helm path.

## Admission policy: one rule set, many engines, one grid

**Rules live in the core; beds select them.** A bed says which rules and which
engines, never what a rule says. Otherwise two beds could enforce subtly
different versions of the same rule, and the difference would be invisible until
it mattered. An org value a rule needs (the registry host) comes from the org
config and is carried as policy data - a Gatekeeper constraint parameter, the
backstop's own configuration - so no rule hard-codes an adopter's values.

**Every engine is driven through the same value grid, whose expectations are
hand-written.** A single happy-path manifest passes in every engine while the
rule is wrong; the boundaries are where translations diverge. The grid therefore
covers both sides of each boundary the rules turn on, including the two that are
easiest to get wrong: an image with no tag (Kubernetes resolves it to the mutable
`latest`, so it is not pinned) and a registry host that is a prefix of another
host (`registry.example.evil` is not `registry.example`). The expectations are
written by hand rather than derived from the reference implementation, because a
test whose expectations come from the code under test proves only that the code
agrees with itself.

**A denial is credited to a rule, and an engine, from the API server's own
message.** The API server names the webhook or the policy that refused the
request, so attribution comes from the system under test rather than from what
the check expected to fire. A refusal for any other reason - a typo in a
manifest, a missing namespace - fails the check instead of scoring as a rule
denial.

### Why three engines

Each exists because the others cannot cover its case:

- **A ValidatingAdmissionPolicy** runs inside the API server. There is no webhook
  to be unavailable, so a rule it carries cannot be lost to a webhook outage; it
  is the strongest layer. It is scoped to the invariants CEL expresses without
  out-of-band data, because a VAP parameter is a separate object with its own
  failure mode.
- **Gatekeeper** is the policy-as-data engine: org-specific rules, parameters,
  and a constraint framework. Its validating webhook ships registered
  `failurePolicy: Ignore`, so when it cannot answer, the API server admits what
  it would have refused. The bed sets that value explicitly rather than
  inheriting it, because a chart that changed its default would otherwise
  silently change what the bed is proving.
- **The backstop** is careenage's own webhook, registered `failurePolicy: Fail`:
  when it cannot decide, it denies. It exists precisely because the main policy
  webhook fails open, and it is built from this source tree rather than pulled
  from a registry, so the rule set it enforces is the one in this repository.

**A fail-closed backstop has to be shown closing the hole, not assumed to.** The
proof stops the main engine's process, observes the API server admitting a
workload that engine would have refused, and then shows the backstop refusing it
while the main engine is still down. The failure mode is a fact about the live
system, so it is polled for and bounded: a state that is never reached is a
failure, not a pass. The same reasoning makes the backstop's own failure policy a
variable in the proof: with no backend and `Fail`, even a compliant workload is
refused; with the same object and `Ignore`, it is admitted. One field changes, the
verdict flips.

**A webhook that is answering cannot be disabled by its failure policy.** Failure
policy decides what happens when a webhook cannot answer; it does not stop a
webhook that can. Taking a webhook out of the picture means stopping its process -
and waiting for the effect, because a terminating pod keeps serving and an
established connection keeps working until it is gone.

## The fidelity registry: a pass is worth what its oracle is worth

**Every claim carries a positive case, a negative case, and where its verdict
comes from.** "The replica behaves like production" is not one fact: some claims
are observed directly, some only through an offline evaluator, and some are known
to diverge. Recording which is which is the difference between a pass that means
something and a pass that only looks like one.

**Only a direct oracle earns `verified`, and the lint enforces it.** A claim that
reads as stronger than it is is the failure this file exists to prevent, so the
tag is not a matter of taste: an offline evaluator's agreement is
`verified-by-proxy`, and a behaviour that differs from AWS is `divergent` with a
note saying how. A divergence nobody can read is not recorded.

**Every claim is calibrated against the bed it was measured on.** The block
records the Kubernetes minor, the emulator digest, the pins and the hashes of the
CRD schemas that matter. Change any of them - bump a chart, swap the emulator,
edit a constraint template - and the lint fails until the claim is re-measured,
because a claim calibrated against something else is not a claim about this bed.
Refreshing the numbers is mechanical (`registry calibrate --write`); whether a
claim is still verified is a human decision, so the tool refreshes the numbers and
touches no tag.

## Drift: a snapshot of the real thing, checked against the bed

**The snapshot command is the only code that may touch a real context.** Every
other path in careenage is guarded so that automation cannot reach a real
cluster; the snapshot is the one deliberate exception, and it is a separate,
explicit command rather than a flag on something else. It is narrowed three ways:

- **An allowlist of contexts, from the org config.** `readOnlyContexts` names the
  only contexts the snapshot may read, and an empty list refuses every one - so a
  fresh clone cannot reach a real cluster until an adopter says which contexts are
  safe. A context that is not on the list is a refusal, not a warning.
- **A read-only guard.** The capture goes through the same guarded kubectl path as
  everything else, but with the verb set reduced to reads, the ownership checker
  removed (so no write can be proven and none is attempted), and an outright
  refusal to read Secrets, pod specs or logs. The read-only property lives in the
  one wrapper, not in the discipline of the caller.
- **A schema-validated, versioned manifest that can be committed.** The output is
  a manifest of CRDs, controller fingerprints, served policies, node topology and
  the Kubernetes minor. It is validated against a schema before it is written, and
  a version this build does not know is refused rather than parsed best-effort.

**The drift check compares the bed against the manifest, never against a live
environment.** So the check that gates a suite needs no real access at all. A bed
that serves a CRD the manifest does not list, or a CRD whose schema hash differs,
or a different Kubernetes minor, is drift; a difference is accepted only by an
allowlist entry that names the difference and gives a reason, and an entry without
a reason is refused at load. The comparison is CRD-centric on purpose: node counts
are recorded but not treated as drift, because a bed reproduces topology only
where behaviour depends on it.

**A controller with no published version is pinned by its CRD schema.** Hash the
CRD's served schemas in a stable order and you have an identity that changes
exactly when the controller's API surface changes. It is the same hash the
fidelity registry records for a CRD, from the same function, so a fingerprint
taken from a real environment and one taken from a bed are directly comparable -
which is what makes the drift check and the registry agree.

## Topology: real where it matters, simulated where it does not

**A bed reproduces the topology its checks depend on, and nothing more.** Some
behaviour depends on the shape of the cluster rather than on a policy or a
controller: a rollout that needs a zone spread, a surge that needs enough nodes.
For those, the node topology is not decoration - it is the thing under test.

**Real nodes where a container must actually run; simulated nodes where only the
topology matters.** A worker is a kind node: a real container with a real
kubelet. A KWOK node is a `Node` object the controller keeps Ready; it costs no
Docker memory and runs nothing. A bed mixes them, so it can declare a
production-sized topology (many nodes, many zones) without provisioning a
container for each - and a check that depends on the zone spread sees the zones
it was promised.

**The controller that makes a simulated node real is not optional, so the bed
installs it.** Declaring a `kwok` node and declaring the controller separately
would make it easy to declare a topology that never comes up. The lifecycle
installs the controller and its stage policies whenever a bed declares a
simulated node, then materialises the nodes and waits, bounded, for them to be
Ready - a bed whose simulated topology never came up is a failure, not a
half-built bed.

**A topology check reads the topology from the cluster, not from the spec.** The
check is a replay plugin, so it reuses the framework's probes and settle. It
applies a rollout that spreads one pod per zone and requires that many eligible
zones; the zones come from the live node labels and the verdict from the live pod
placement, including the requirement that at least one pod landed on a simulated
node. The same rollout on a bed without the topology cannot place its last
replica, which is the negative control: the check passes only with the topology
and fails without it.

## Replay: apply ref A, then ref B, over the same state

**A replay is a plugin with fixed hooks.** Every replay implements the same
baseline (apply the from-ref), apply (bring the platform to the to-ref over the
same state) and assertions. The runner, the probes and the comparison live in the
core, so shipping a new replay means writing a plugin, not copying a tool.

**Compare by UID, generation and content hash - never `resourceVersion`.** A
resourceVersion changes on every write, so comparing it would make every replay
look like a change; a UID changes only when an object is deleted and recreated,
which is exactly what a replay must catch. The content hash strips the fields that
churn without the object changing - server-assigned metadata, status, the
deployment-revision annotation - so a real change is visible and churn is not.

**"Broke or recreated" is the failure; "changed" and "added" are not.** An upgrade
is supposed to change a generation and to add objects (a new ReplicaSet, a new
ConfigMap key). What must not happen is an object being recreated (its UID
changes) or removed. Those two fail the replay; the rest is reported.

**Probes run through the apply, then a bounded settle.** A recreation that happens
mid-apply and is undone by the time the state settles is still a break, so the
state is sampled continuously and consecutive samples are compared too. Every wait
is bounded, and a state that never settles is `RUN INVALID` rather than a pass; so
is a run whose baseline or probes saw nothing.

**Terraform is read with a real parser, and refused when it could reach a real
cloud.** A ref's HCL is parsed (never a regex) for its backend, providers and
modules, and a ref with a remote backend or a cloud provider that is not pointed
at a local endpoint is refused (exit 4) before anything runs: careenage must not
be the thing that runs a real apply.

## CI: one CLI, two thin adapters

**The exit codes are the contract, and nothing else is.** A check's result is a
number: 0 pass, 1 fail, 2 baseline failed or `RUN INVALID`, 3 transient, 4
refused. Only 0 and 1 count as a run that produced a verdict, so 2 — "the run
saw nothing" — must read as red, not as green. Anything that consumes careenage
consumes those codes.

**Adapters are thin, and there are exactly two of them over one body.** A
reusable GitHub Action and a GitLab CI component each declare the same inputs and
invoke the same shared body (`ci/adapter.sh`); they carry no logic of their own —
no conditionals, no retries, no interpretation of the result. Two platforms with
their own command lines would be two implementations that drift; two platforms
that both call one body cannot. `careenage ci conform` checks the real files, so
an adapter that grew a step, dropped an input or stopped delegating fails rather
than diverging quietly.

**The one rule the adapter owns is the one rule the contract states.** Transient
(3) is the only code CI may retry — a download failed, and that says nothing
about the code under test — so the body retries it exactly once and passes every
other code straight through. A refusal (4) is never retried: the target or the
input was wrong, and repeating it would only waste a runner.

**docker-in-docker is a first-class mode.** A bed is a real cluster, so a runner
must provide a Docker daemon. Because every bed already gets its own private
kubeconfig and never touches the shared one, a CI runner needs no pre-existing
kubeconfig and one job cannot repoint another.

## Failures report the system's own account

A rollout that times out says nothing on its own: the reason is in the cluster's
account of it. So a failed install reports the workload state and the events from
the namespace, and a failed admission check reports the API server's message
rather than the exit status. The same rule applies to what a check asserts: the
verb allowlist says what may run, ownership says where it may land, and the run
identity says which cluster it is - all three are read back from the live system,
never predicted from what was sent.
