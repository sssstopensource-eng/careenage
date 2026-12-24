# Known limits

Documented from day one rather than discovered later. Each limit is a place the
replica is knowingly not like the real thing; the fidelity registry records the
ones that affect a check.

## The substrate

- **No in-place control-plane upgrade.** kind creates each Kubernetes minor
  fresh, so there is no in-place control-plane upgrade and no managed add-ons.
- **No Karpenter, Cilium, IRSA or Pod Identity reconciliation.**
- **Endpoint propagation is near-instant.** kind is kinder than EKS to rolling
  updates, because endpoints settle faster than they do in a real cluster.
- **inotify limits.** Five or more kind nodes need raised inotify limits.
- **Docker VM memory caps concurrent beds.** Report it rather than letting a bed
  get OOM-killed.
- **A sleeping host pauses runs.**
- **The registry mirror is a plain registry, not a proxy.** When a bed enables
  `registries.mirror`, containerd is pointed at a local registry for the
  production host, but images must be pushed into it under that host's path; it
  does not transparently proxy pulls.

## The emulator

- **The emulator's IAM and resource-policy semantics diverge from AWS in
  places.** Each divergence is recorded in the registry as `divergent`. Verified
  so far (floci 2.7.0):
  - Enforcement is deny-by-default and evaluates identity-based policies, so a
    scoped user is denied both an ungranted action in a service it *is* granted
    and any other service. This is the behaviour milestone 2 relies on.
  - **An unmodeled service is misrouted to another service's handler.** A call
    to a service floci does not model (e.g. `cloudsearch`) is evaluated as an
    action on a *different* service (observed: SQS), so the authorization
    decision names the wrong service. Claim IAM coverage only for services floci
    models; treat the rest as `divergent`.
- **ACK against a local endpoint needs three settings, not one.** The endpoint
  override, a separate identity/STS endpoint (otherwise the controller's startup
  `GetCallerIdentity` is hijacked), and the "allow unsafe endpoint URL" flag for
  an `http://` endpoint. Path-style addressing is also needed for S3.
- **kro is cloud-neutral.** It composes Kubernetes resources, so it reaches the
  emulator only through the ACK controllers (an ACK CR in a resource graph), not
  by talking to the emulator directly.

## The policy layer

- **The policy webhook's namespace carries the restricted Pod Security
  profile.** Gatekeeper's chart labels the namespace it is installed into with
  the restricted PSA labels, so every pod careenage installs there must satisfy
  the restricted profile (the backstop does, and a unit test pins that). The
  consequence is broader than it looks: a bed that installs the policy layer and
  an add-on whose pods are not restricted-compliant will see that add-on's pods
  refused by the API server, not by a policy.
- **An established webhook connection survives endpoint removal.** Removing a
  Service's endpoints does not stop admission calls: the API server reuses its
  established connection and the kernel keeps the mapping, so a webhook keeps
  answering after its endpoints are gone. Taking a webhook out of the picture
  means stopping its process - and then waiting for the observed effect, because
  a terminating pod keeps serving until it exits.
- **Gatekeeper's validating webhook fails open by default.** `failurePolicy:
  Ignore` is the chart's default and the bed sets it explicitly. A hardened
  platform is expected to run it fail-closed; the bed runs it fail-open
  deliberately, because that misconfiguration is what the fail-closed backstop
  exists to cover. Recorded in the registry as `divergent`.
- **Gatekeeper's chart registers a second, fail-closed webhook.**
  `check-ignore-label` matches namespace CREATE and UPDATE, so while the
  controller is down, creating a namespace is refused. That is what a
  fail-closed webhook does when its backend is gone, and it is why careenage's
  own backstop excludes the system namespaces and careenage's own.
- **The policy layer does not police the namespaces it runs in.** `kube-system`
  and `careenage-system` are excluded, along with the cluster's own storage
  plugin. kube-proxy, the CNI and the storage plugin run privileged and on the
  host network by design, and a fail-closed backstop that matched careenage's own
  namespace could refuse the very pods that answer it. Workloads a policy layer
  is proven against land in `careenage-workloads` instead.
- **Kyverno v1.20 removed execution of the legacy policy type.** The CLI refuses
  a `kyverno.io/v1 ClusterPolicy` outright, so the Kyverno translation is a
  `policies.kyverno.io/v1 ValidatingPolicy` with CEL validations. Its verdicts
  come from a CLI evaluation, not from a cluster, which is why the registry tags
  that claim `verified-by-proxy`.
- **Gatekeeper's template compiler takes the classic rego dialect.** The newer
  `contains ... if` spelling is rejected with a parse error at the rule head; the
  `[{"msg": msg}]` form is what it accepts.
- **A CEL string literal has no `\.` escape.** A host regex written as
  `'^registry\.example/...'` fails to compile in the engine while looking correct
  in the Go source. The provenance predicate uses plain string operations
  instead, which is also exact.

## Drift and snapshots

- **The drift check compares CRDs, not the whole environment.** The manifest also
  records served policies, node topology and the Kubernetes minor, but only the
  CRD surface (name, served versions, schema hash) and the minor are compared. A
  bed reproduces topology only where behaviour depends on it, so node counts are
  recorded but not a drift; policies are recorded but not compared.
- **A stand-in cluster is a stand-in.** In the proof a second kind cluster plays
  the real environment and the bed's CRDs are mirrored into it, so the CRD surface
  matches by construction. It has kind's defaults, not a real cluster's, so a
  claim about the real thing is only as good as what was captured.
- **A fingerprint identifies a schema, not a release.** A controller fingerprint
  changes exactly when its CRD schema changes, which is what makes it a stable
  identity - but mapping a fingerprint to an upstream release is a separate,
  manual step. The manifest's `release` field is empty until someone supplies it.

## Simulated (KWOK) topology

- **A simulated node is a Node object, not a container.** A bed can declare
  `role: kwok` nodes; they are created as Node objects carrying the KWOK
  annotation, and the KWOK controller keeps them Ready and maintains their
  heartbeat. They cost no Docker memory, which is how a bed reproduces a
  production-sized topology - but nothing runs on them. A pod scheduled to a
  simulated node is faked to Running by the controller's stage rules; no
  container, and no kubelet, is involved. A check that depends on a container
  actually executing on that node would diverge, and none is claimed.
- **The topology is only as real as the controller's stages.** The controller
  alone does nothing: a `stage-fast` policy decides how a simulated node and pod
  behave, so the bed installs both and pins the chart version. A chart bump
  changes what a simulated node reports and is a fidelity input, recorded in the
  registry as the `kwok_chart` pin.
- **A simulated node's zone and taints are labels on the Node object.** They are
  what the scheduler reads, so a topology check that depends on a zone spread
  behaves as it would with real nodes - but the node is not schedulable-hardware,
  only declarable.
- **The topology spread check reads pods directly.** The replay observer watches
  workloads and their configuration, but the topology check reads the pods'
  placement and their nodes' zone labels from the API server, because pod
  placement IS the thing under test.

## Replay

- **The shipped reference replay uses a local chart.** A Helm replay manages one
  release from a chart whose source, version and values come from the infra repo
  at each ref; the proof drives it with a small self-contained chart so the result
  is deterministic. An upstream chart (cert-manager, Gatekeeper) is the same code
  path - only the chart reference in `replay/helm.yaml` differs.
- **Terraform is extracted and gated, not applied end to end here.** The ref's HCL
  is parsed and an unsafe ref is refused; running `terraform init`/`apply` needs
  the Terraform binary, which the proof does not install.
- **The observer watches workloads and their configuration, not pods or
  ReplicaSets.** A rollout replaces those on purpose, so watching them would drown
  the comparison in churn. The consequence is that a replay compares the declared
  state; a broken rollout surfaces through the helm release failing (`--wait`),
  not through the pod-level comparison.

## CI adapters

- **The platform engines are not run locally.** careenage cannot execute a
  GitHub Actions job or a GitLab runner on your machine, so the conformance
  proof runs the shared body (`ci/adapter.sh`) directly and checks the two
  manifests against the contract. What that proves is that the adapters delegate
  to one body with the same inputs and carry no logic of their own; what it does
  not prove is that GitHub or GitLab schedules the job as intended. That part is
  tested by the platforms themselves.
- **A runner must provide Docker.** A bed is a real cluster, so a runner without
  a Docker daemon cannot bring one up. It can still run the checks that need no
  cluster (`ci conform`, `registry lint`, `policy test`).
- **kind in docker-in-docker needs a privileged or a properly configured
  daemon.** A dind service that cannot create containers will fail at `bed up`,
  and the failure names kind's container creation, not careenage.
- **The fifteen-minute guide is timed on one laptop, not on a runner.** CI
  runners differ in CPU, disk and image-pull speed, so the guide promises a
  path that works, not a budget every runner will meet.

## Not yet built

- **v1 is milestones 1–7.** Crossplane, Istio and further replays come after v1,
  as plugins. An interactive developer playground is a non-goal.
