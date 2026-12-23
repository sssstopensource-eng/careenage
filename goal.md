# Goal: an open-source, high-fidelity local replica of a production EKS platform

## What to build

Build an open-source tool that starts a local replica of a production Kubernetes and AWS platform. It uses kind, KWOK nodes and a local AWS emulator. The replica is close enough to a real environment that two things hold:

1. Platform guardrails can be proven locally: admission policies, IAM scoping and controller behaviour.
2. A platform change can be replayed locally before it reaches a real environment. A replay applies the infra repo at the last deployed ref, then at the proposed ref over the same state, and asserts that nothing broke or was recreated.

The value is in three things: how the pieces are glued together, guards that make it impossible for test automation to touch a real cluster or account, and fidelity that is measured instead of assumed.

All org-specific values come from a user config file. These include registry hosts, account IDs, the label domain, repo URLs, environment names and allowed read-only contexts. None of them appear in the code.

## Prior art: reuse it, don't rebuild it

As of 2026-12, no open-source project combines these pieces. Build on:

- **Clusters:** kind for real nodes, and KWOK for cheap fake nodes that reproduce production topology (zones, taints, node counts).
- **AWS emulator:** floci (MIT), run with IAM enforcement on. Keep the emulator behind an interface so MiniStack or Moto could be added later. LocalStack's community edition is archived and requires an auth token, so don't depend on it.
- **Controllers:** ACK, kro and Crossplane, pointed at the emulator through endpoint overrides.
  - Verify how ACK handles non-AWS endpoint URLs against current ACK source before relying on it.
  - Verify floci's IAM evaluator behaviour on unmapped actions before claiming IAM coverage.
- **Policy:** Gatekeeper (including `gator`), Kyverno CLI and ValidatingAdmissionPolicy.
- **Assertions:** Chainsaw.
- **Rendering and upgrade tooling:** helm-diff, `ct install --upgrade` and Nova. Use them where they fit, but they cover only one chart, not a whole platform.

The novel parts this project owns:

1. Wiring the emulator so it is reachable from inside the cluster, with scoped controller identities.
2. Fail-closed guards aimed at automation rather than at a human's shell.
3. Whole-platform replay from ref A to ref B, covering both Helm and Terraform.
4. Drift and parity checks against a real environment or a declared manifest.
5. A fidelity registry that says, for each check, how far it can be trusted.

## Principles

These rules are requirements. Each one prevents a specific way a check can pass falsely or a tool can reach a real environment.

### Safety: fail closed, by construction

- **Every bed gets a run identity.** On creation, write a random per-run ID into the cluster and keep a copy locally with mode 0600. Every write first checks four things: the API server is on loopback or a declared CI host, the node names are the bed's, the server minor is the expected one, and the run ID matches. A real cluster cannot hold the ID. Every bed gets this, with no exceptions. Enforce it in the core library so no bed can opt out.
- **Use a private kubeconfig per bed.** Never read or write `~/.kube/config` and never switch the shared current context, because a login in another terminal can repoint it mid-run.
- **Route every call through one kubectl and helm path.** Expose a single wrapper that injects `--kubeconfig` and `--context` itself. Refuse caller-supplied `--context`, `--kubeconfig`, `--server`, `--token` and `--as`. Add a lint or test that fails the build on any raw invocation.
- **Give each tool a verb allowlist.** Tools that write into real-looking namespaces may only use get, apply, server-side dry-run, rollout, exec and logs. They may only write into namespaces labelled as owned by the run.
- **Never delete inside a cluster.** For a clean start, destroy the bed and recreate it.
- **Scrub the environment.** Drop `AWS_*`, `KUBE*`, `HELM_KUBE*` and `TF_VAR_*`. Point the AWS config and credentials files at `/dev/null`, disable IMDS and force the emulator endpoint.
- **Refuse Terraform that could reach a real cloud.** Before running a Terraform ref, reject any real cloud provider or remote backend.
- **Keep real-environment access read-only.** Reading CRDs, policies or snapshots from a real environment is a separate, explicit command. It refuses any context not on the config's allowlist and never reads Secrets, pod specs or logs.
- **Keep real data out of the repo.** Snapshots that could hold real data go in a 0700 directory outside any git repo, including worktrees and submodules. Output shows only counts and names. Plain env values are redacted.
- **Use synthetic data only.** Credentials are the emulator's dummy pair.
- **Never disable TLS verification.** Support a custom CA bundle for corporate TLS-inspecting proxies. Install it on the nodes or use a local pull-through registry; never use insecure flags.

### Correctness: a check may never pass on nothing

- **Use one exit-code contract** across every tool and the CI wrapper:

  | Code | Meaning |
  | --- | --- |
  | 0 | Pass |
  | 1 | The change fails |
  | 2 | The baseline (from-ref) fails or can't be checked |
  | 3 | Transient download failure; the only code CI retries |
  | 4 | Refused: wrong target, wrong minor or unsafe input |

  Only 0 and 1 count as a proof that ran.
- **Fail runs that saw nothing.** Zero samples, an empty input set, both sides failing, or a webhook that was never called all produce `RUN INVALID`, never a pass.
- **Give every check a negative control.** A deliberately broken variant must turn it red, and the registry records that this has been shown.
- **Read the system under test; don't predict it.** Take names, bindings and generated objects from the live cluster and logs. A check built from the code under test can't catch that code being wrong.
- **Compare by UID, generation and content hash,** never by `resourceVersion`.
- **Run probes continuously through the apply,** then hold a bounded settle window. Every wait polls with a timeout; nothing blocks forever.
- **Verify cleanup by reading back the result,** for example by confirming a temporary RBAC grant is gone.
- **Treat incomplete snapshots as absent.** Write a `complete` marker last and rename the snapshot directory atomically.
- **Check the API's answer, not the exit status.** A failed list or read is a failure, not an empty result.

### Fidelity: measured, versioned, honest

- **Serve the environment's own CRDs.** Copy them from the real environment (read-only), apply them over the charts' CRDs, and run a drift check before every suite. Accepted differences go in an allowlist with a reason.
- **Pin controllers by fingerprint when the environment doesn't publish versions.** Hash the served CRD schemas, list the upstream releases that match, pin the newest, and record the matching range.
- **Read versions from the infra repo, not the bed.** Chart versions, values and provider pins come from the repo at each ref. Replays start from the environment's last successful deploy and run on that environment's Kubernetes minor.
- **Match topology wherever behaviour depends on it:**
  - node counts large enough for hostNetwork surge rollouts
  - zone labels
  - a schedulable control plane
  - kubelet serving certs signed by the cluster CA
  - a local registry with containerd host mirrors, so values naming the production registry host apply unchanged
  - a digest-checked chart cache
- **Keep a fidelity registry,** a schema-validated YAML file with lint in CI.
  - Each check has a positive case, a negative case and an oracle: direct, dry-run, simulator or audit log.
  - Each check has a tag: undefined, unverified, verified, verified-by-proxy, divergent, real-only or local-only. Only a direct oracle earns "verified".
  - Each check has a `calibrated_against` block that hashes the emulator digest, the pins and the CRDs that matter. Any change invalidates the calibration and the lint fails.
  - Replays also record why they are faithful, where they diverge, and evidence.
- **Calibrate against the real environment.** Run the same manifests through server-side dry-run on the bed and on the real environment, and report the agreement rate. Replays report how often the baseline reproduces what the real environment did.
- **Store evidence bundles** for each run (results, logs and a registry snapshot) as CI artifacts, not in git.

## Architecture

Guard, lifecycle and probe code lives once, in the core. Beds are data, and replays are plugins. If a new bed or replay needs code copied from another one, move that code into the core.

- **One core library and CLI** owning:
  - bed lifecycle
  - the identity guard
  - the guarded kubectl and helm path
  - environment scrubbing
  - the exit-code contract
  - Terraform ref extraction with a real HCL parser (no regex)
  - continuous probes
  - evidence output
- **Declarative bed specs.** Each spec declares:
  - the Kubernetes minor
  - kind nodes and KWOK nodes, with zones and taints
  - whether the control plane is schedulable
  - registries and mirrors
  - the emulator and its IAM users and policies
  - the add-ons to install

  Allocate ports automatically. Several beds must run side by side.
- **Replay plugins** with a fixed set of hooks: baseline at from-ref, apply to-ref, probes, state assertions, optional rollback, and a negative control. Shipping a new replay should mean writing a plugin, not copying a tool.
- **One test model.** Use Chainsaw for declarative assertions, called from replays where that fits, rather than keeping two separate test systems.
- **A CI-agnostic CLI** whose exit codes are the contract, with a thin GitHub Actions adapter and a thin GitLab CI adapter. Running in docker-in-docker on CI runners is a first-class mode.
- **An org config file** holding every org-specific value. The repo ships an example config for a fictional org, and the test suite runs against it.

## Milestones

Each milestone is done only when its proof runs green in CI and its negative control runs red.

1. **Guarded bed.** One declarative bed comes up (kind plus floci, IAM on) and the guards are in place: run identity, private kubeconfig, single kubectl path with lint, scrubbing and exit codes. A test points the tool at a second kind cluster with a different run ID and shows it refuses with exit 4.
2. **Controllers against the emulator.** ACK (s3, iam, sqs) and kro reconcile against floci. The sqs controller runs as a scoped emulator user, and a test shows it is denied outside its grant.
3. **Policy and fidelity registry.** Admission policies are tested with positive and negative cases, including a fail-closed backstop webhook for when the main policy webhook fails open. The fidelity registry, its schema, its lint and the calibration hashes are in place.
4. **Drift.** CRD snapshots are read from a read-only real context (in tests, a second kind cluster stands in). The drift check gates the suite, the allowlist is enforced, and controller fingerprinting works.
5. **Replay framework.** Helm and Terraform replay from ref A to ref B over the same state, with continuous probes, UID and generation comparison and `RUN INVALID`. It ships with one reference replay, such as cert-manager or Gatekeeper, plus its negative control.
6. **KWOK topology.** Mixed kind and KWOK beds reproduce a declared node topology. A scheduling or rollout check depends on that topology and passes only with it.
7. **CI adapters and docs.** Provide a GitHub Action and a GitLab CI component, both passing the shared adapter conformance test, a getting-started guide that works from a fresh clone in under 15 minutes, a design doc covering why each principle exists, and a known-limits page.

## Known limits

Document these from day one rather than discovering them later:

- kind creates each minor fresh, so there is no in-place control-plane upgrade and no managed add-ons.
- There is no Karpenter, Cilium, IRSA or Pod Identity reconciliation.
- Endpoint propagation is near-instant, so kind is kinder than EKS to rolling updates.
- The emulator's IAM and resource-policy semantics diverge from AWS in places. Record each one in the registry as `divergent`.
- Pulling images through a shared real registry can import vulnerable tags into it. Prefer upstream pulls into the local registry.
- Five or more kind nodes need raised inotify limits.
- Docker VM memory caps the number of concurrent beds; report it rather than letting a bed get OOM-killed.
- A sleeping host pauses runs.

## Non-goals

- Replacing staging, or claiming a pass means production will pass. The registry states what each pass is worth.
- Emulating AWS itself; that is the emulator's job.
- An interactive developer playground such as idpbuilder. This tool is for proofs.
- Any real data, real credentials or write access to a real environment.

## How to work

- Commit at each checkpoint, one coherent change per commit. Messages explain the problem, the root cause, the decision and what was verified.
- Docs describe the present. Keep the README short and put rationale in the design doc.
- Run an adversarial review pass on every check, asking: "how could this pass without checking anything?" Fix what it finds before merging.
- Check versions and upstream behaviour against current source and docs rather than memory.
- Pin every image by digest and every downloaded binary by SHA-256.

## Decisions (settled; don't reopen without the maintainer)

1. **Language: Go.**
   - Core library and CLI ship as one binary.
   - Use kind, KWOK, client-go, the Helm SDK and `hashicorp/hcl` as libraries rather than shelling out.
   - Where a CLI must be called (terraform, chainsaw), route it through the guarded exec path.
2. **Substrate: pluggable, kind + KWOK by default.**
   - Core defines a small `Substrate` interface with these operations: create, destroy, kubeconfig, node list, minor and identity.
   - kind + KWOK is the only implementation in v1.
   - The interface must not leak kind-specific types, so a floci k3s-backed EKS substrate could be added later.
   - Every guard is written against the interface.
3. **Test model: Go replay plugins plus Chainsaw.**
   - Replays are Go plugins with fixed hooks: baseline, apply, probes, assertions, rollback and negative control.
   - Declarative state assertions are Chainsaw tests invoked from those hooks.
   - Static guardrail tests are plain Chainsaw suites.
   - One runner owns exit codes and `RUN INVALID` for both.
4. **Emulator: floci first, behind a thin seam.**
   - One Go interface owns the endpoint, dummy credentials, IAM users and policies, and the image digest.
   - Only floci is implemented.
   - Checks never talk to floci directly.
   - The fidelity registry records the emulator digest.
5. **v1 scope: core, ACK, kro and Gatekeeper, plus one reference replay.**
   - v1 is milestones 1–7 as written.
   - Crossplane, Istio, OPA and other replays come after v1, as plugins.
6. **Fidelity source: both, snapshot first.**
   - A read-only `snapshot` command is the only code that touches a real context. It runs against an allowlisted context only and never reads Secrets, pods or logs.
   - It writes a versioned, schema-validated manifest that can be committed. The manifest records CRDs, controller fingerprints, served policies, node topology and the Kubernetes minor.
   - Drift checks compare only against a manifest.
   - Adopters without cluster access write the manifest by hand.
7. **CI: GitHub Actions and GitLab CI, both in v1.**
   - Ship a reusable GitHub Action and a GitLab CI component.
   - Both are thin wrappers over the same CLI and exit codes, with no logic of their own.
   - One shared conformance test runs each adapter against a fixture bed, so the two can't drift apart.
   - The project's own CI runs on GitHub.

