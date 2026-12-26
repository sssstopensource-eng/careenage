# R7 — post-v1 replays: Crossplane, Istio, cert-manager, and the upgrade summary

Research brief R7 from `docs/ADVERSARIAL-REVIEW.md`. Answer, recommendation and
surprises for each of the four questions. Everything marked (code) was read in
this repo; everything marked (source) is cited.

**Status.** None of this is implemented — the point of the brief is to decide what
should be. The headline findings, in the order they matter:

1. **A Crossplane replay is feasible now**, not blocked on the emulator. goal.md
   already lists Crossplane as a controller; the provider family takes a custom
   endpoint per provider, and people run it against LocalStack.
2. **An Istio ambient replay on a KWOK node is theatre.** The mesh's data plane is
   two DaemonSets; KWOK has no kubelet, no CNI and no pod network, so the pods
   would read `Running` and assert nothing. That is the failure mode this project
   exists to prevent, so the recommendation is real nodes or not at all.
3. **cert-manager is the right second reference replay and does not need ACME.**
   A `selfSigned`/`CA` issuer issues entirely inside the bed. Pebble can run in the
   bed, but its value is ACME fidelity, not upgrade fidelity — which is what a
   replay is for.
4. **Of the three named tools, only helm-diff belongs in the replay's output.**

## 1. Crossplane against the emulator — feasible now, with three named gaps

**What the provider supports (source).** The AWS provider family takes a custom
endpoint at ProviderConfig level, not per-resource: `spec.endpoint.url.static`
(documented as "the full URL you'd like the AWS SDK to use. Recommended for using
tools like localstack where a single host is exposed for all services and
regions"), alongside `hostnameImmutable`, a `services` list, `s3_use_path_style`,
and the credential-probing skip flags `skip_credentials_validation`,
`skip_metadata_api_check` and `skip_requesting_account_id`
([ProviderConfig reference](https://doc.crds.dev/github.com/crossplane/provider-aws/aws.crossplane.io/ProviderConfig/v1beta1@v0.22.0),
[provider-aws examples](https://github.com/crossplane-contrib/provider-aws/blob/master/examples/providerconfig/endpoint.yaml)).

**The gap that matters (source).** LocalStack's own Crossplane guide documents the
same shape and then states the catch plainly: "The Crossplane AWS provider
currently requires us to specify the list of `services` for which the local
`endpoint` is used as the target URL"
([LocalStack docs](https://docs.localstack.cloud/user-guide/integrations/crossplane)).
A hand-written `services` list is a list that can be wrong, and a service missing
from it is a call that goes to **real AWS**. For a project whose central promise
is that nothing reaches a real cloud account, that is the finding to design
around, not a footnote.

**It is being done (source).** Beyond LocalStack's guide there are independent
walkthroughs doing exactly this against kind (a ProviderConfig pointing every
provider at the emulator, with slim per-service providers), and at least one
friction report: provider-upjet-aws
[#917](https://github.com/crossplane-contrib/provider-upjet-aws/issues/917) opens
with 403s against LocalStack under kind + kuttl. So the shape works, and the
failure modes are ordinary configuration ones rather than architectural blocks.

**The fidelity caveat (source).** Emulators do not evaluate IAM the way AWS does:
LocalStack's IAM is off by default, and AWS's own emulator "doesn't evaluate IAM
policies the way AWS does, so a request that AWS denies might succeed"
([AWS announcement](https://aws.amazon.com/blogs/aws/test-your-applications-against-aws-locally-with-aws-emulator/)).
This is the same fact careenage already records for floci
(`FLOCI_SERVICES_IAM_ENFORCEMENT_ENABLED`, deny-by-default but off unless enabled).
A Crossplane replay must therefore record IAM semantics as `divergent`, and must
not let "the resource was created" read as "the policy allowed it".

**What careenage already has (code).** The plugin surface is ready: `Plugin` is
`Name`/`Baseline`/`Apply`/`Assertions`, resolved through `replay.For` and listed by
`replay.Names` (`internal/replay/registry.go`), and the ACK add-on already
configures the same four knobs Crossplane needs — `endpoint_url`,
`identity_endpoint_url` (because the startup `GetCallerIdentity` gets hijacked
otherwise), `allow_unsafe_aws_endpoint_urls` for `http://`, and path-style S3
addressing. Those are in HANDOFF's pitfalls because they were learned the hard
way; Crossplane needs the same four, and one more (the service list).

**Recommendation.** Build the Crossplane replay, but as configuration rather than
new machinery: the existing `helm` plugin installs the Crossplane and
provider-aws charts, a small manifest step applies the ProviderConfig and its
credentials secret, and — the design decision — **the provider's `services` list is
generated from the emulator's own supported-service list rather than written by
hand**, so the one list that can silently leak to real AWS is derived from the
thing it must match. The replay's negative control should be a resource whose
service is deliberately absent from the list, asserted to fail.

## 2. Istio — ambient works on kind, and asserts nothing on KWOK

**Ambient on kind is supported (source).** Istio's own getting-started guide uses
kind, and kind needs no `global.platform` override: "kind uses kindnet as its CNI.
Istio's CNI plugin chains with it automatically"
([getting started](https://istio.io/latest/docs/ambient/getting-started),
[platform prerequisites](https://istio.io/latest/docs/ambient/install/platform-prerequisites)).
The ambient profile installs istiod, an `istio-cni` DaemonSet and a `ztunnel`
DaemonSet — two node-level components, which is where the KWOK problem lives.

**Version fit (source).** Istio 1.31 supports Kubernetes 1.32–1.37 and 1.32
supports 1.33–1.37 ([supported releases](https://istio.io/latest/docs/releases/supported-releases/)).
A bed on 1.37 is inside the supported range for both, but at the top of it — worth
knowing before pinning a minor for a replay, since the next Kubernetes bump moves
the bed out of one of those windows.

**An ambient replay must move one minor at a time (source).** The control plane may
be one version ahead of the data plane and never behind it; in ambient mode
ztunnel and istio-cni tolerate at most N+1, while sidecar mode's revision-based
upgrades may skip to N+2. So an Istio replay's from/to refs must be *adjacent*
minors, and N→N+2 is available as its negative control.

**KWOK has no data plane at all (source).** KWOK is "Kubernetes Without Kubelet":
there is no container runtime, and "image pulls, probes, CNI, volume mounts, and
device plugins are out of scope" — you cannot test pod networking, CNI behaviour or
service load balancing, because no container ever runs
([KWOK node/pod guide](https://kwok.sigs.k8s.io/docs/user/kwok-manage-nodes-and-pods),
[CNCF: who uses KWOK](https://cncf.io/blog/2026/12/10/more-than-fake-nodes-who-uses-kwok-and-how)).
DaemonSets that tolerate the node taint *are* scheduled onto simulated nodes, and
their pods are faked to `Running` — the practice in the field is to keep node
daemons off virtual nodes with node affinity precisely because those pods are
hollow.

**Therefore (code + source).** careenage's KWOK beds carry the standard
`kwok.x-k8s.io/node=fake:NoSchedule` taint (milestone 6, and the M6 proof uses one).
An ambient replay run there would show `istio-cni` and `ztunnel` `Running`, show
no mTLS anywhere, and pass or fail on objects rather than on traffic. A claim like
"the mesh enforces mTLS" would then read as verified on the strength of two pod
phase readings. That is not a soft limitation; it is the exact claim-inflation
this project exists to prevent.

**And the recent history says objects are not evidence (source).** The 2026 ambient
CVEs are all of the same shape — enforcement that looked present and was not:
`STRICT` mTLS bypass, an `AuthorizationPolicy` whose `source.trustDomain` ztunnel
did not enforce, and a policy with `selector: {}` that was silently not enforced at
all
([Istio security advisories, summarised](https://www.istio-quickref.de/lifecycle)).
A replay that asserts CRs would have passed every one of those.

**Recommendation.** Sidecar-mode Istio first, on real kind nodes: it needs no CNI
chaining and no node-level data plane to fake, and its assertions can be driven
through traffic (a request that must fail without mTLS) rather than through
objects. Ambient later, also real nodes only, with the same traffic-driven
assertions. On a KWOK bed, record Istio as **not covered** — an explicit gap in the
registry, not a pass. If a KWOK bed is the only one available for a given scenario,
the honest output is `RUN INVALID`, not green.

## 3. cert-manager — the right second reference replay, with no ACME in it

**What the existing replay gives it (code).** The `helm` plugin is already generic:
a chart from a local path or `repo`+`name`+`version`, values files, and an optional
Chainsaw directory as state assertions. The fixture it ships with is a toy chart
(deployment, service, configmap), so the *upgrade* it exercises has no CRDs and no
webhooks — which is exactly where real chart upgrades break.

**What cert-manager adds (source).** CRDs (carried in the chart), a webhook the API
server must be able to reach (fine in-bed, and already exercised by careenage's own
backstop and gatekeeper webhooks), and a controller loop that reconciles a
`Certificate` into a `Secret`. For the loop to close, an `Issuer` is needed — and
`selfSigned` or `CA` issuers sign entirely inside the cluster with no egress and no
fake ACME server.

**If ACME specifically is wanted (source).** Pebble is the answer and it *can* run
in the bed: a single Go binary, RAM-only, no persistence, no database, "suitable
for inclusion in a client's integration test suite"
([pebble](https://github.com/cert-manager/pebble),
[Let's Encrypt on Pebble](https://letsencrypt.org/2025/04/30/pebbleacmeimplementation)).
The friction is not Pebble itself but challenge validation: HTTP-01 requires a fake
name to resolve for **two** independent resolvers — Pebble's own validator and
cert-manager's self-check — so the bed would need its CoreDNS taught about the name
and a companion resolver wired for Pebble
([worked account of the two-resolver problem](https://oncallready.dev/learn/kubernetes-ingress-gateway-api-and-service-mesh/certificates-that-renew-themselves-cert-manager-and-acme/)).
That is real configuration for zero extra fidelity about the thing a replay exists
to test — whether the platform survives the change.

**Recommendation.** cert-manager as the second reference replay, with a
`selfSigned` or `CA` issuer and one assertion that a `Certificate` reaches `Ready`
and its `Secret` exists — i.e. the control loop demonstrably still works after the
upgrade, not merely that the pods came back. Record ACME/Pebble as a deliberate
non-goal, with this section as the reason. Choose the two chart versions to make
the hard cases real: a CRD change and a webhook change across the upgrade, which is
precisely what the toy chart cannot exercise.

## 4. The upgrade summary — helm-diff in, Nova and ct out

**helm-diff (source).** Maintained and active (Apache-2.0, ~768 commits; 3.15.16
released 4 Dec 2026, requiring helm 3.18+), and it computes the right thing: the
diff between the deployed release and the (re-)rendered chart, or between two
revisions ([repo](https://github.com/databus23/helm-diff),
[artifacthub](https://artifacthub.io/packages/helm-plugin/diff/diff)). It can also
hand rendering to any external differ via `--diff-tool`. Caveats worth recording:
it needs the release installed (so it reads the bed, not a pure render) and it does
not see live-cluster drift.

**Nova (source).** Also maintained (3.13.1, 18 Dec 2026), but it answers a
different question: which installed charts are behind or deprecated, by
cross-checking against Helm repositories and Artifact Hub
([repo](https://github.com/FairwindsOps/nova)). That is staleness, not change — it
needs egress and reports versions, never what a change does. It belongs in a
morning report, not in a replay's output.

**`ct` / chart-testing (source).** Maintained by the Helm Charts Maintainers, and
its framing is the most useful thing about it: "most chart failures happen during
upgrades, not initial installs", which is why `ct install --upgrade` exists
([repo](https://github.com/helm/chart-testing),
[intro](https://helm.sh/blog/chart-testing-intro)). But `ct` is a *driver*: it
selects charts from git, installs and upgrades them, owns its own exit semantics,
and is built around its own repo layout. Putting it in front of a replay would mean
two things deciding what "the platform survived" means, and careenage's contract —
exit codes, `RUN INVALID`, UID and generation comparison — is the one that should
decide.

**Recommendation.** Integrate helm-diff as the replay's "what changed" summary,
rendered into the F6 evidence bundle as a section of the run rather than as a new
artifact, so a bundle says both what the replay asserted and what the change
actually rendered. Borrow `ct`'s upgrade-first framing for the negative controls
(an upgrade that changes a CRD or a template is the interesting case). Skip Nova.

## 5. What to build, in order

1. **Crossplane replay** — goal.md already claims Crossplane as a controller, and
   the research says nothing structural blocks it. Reuse the `helm` plugin plus a
   manifest step for the ProviderConfig, and generate the provider `services` list
   from the emulator so the leak-prone list cannot drift from it.
2. **cert-manager reference replay** — the cheapest way to exercise CRD and webhook
   upgrades, which the current toy chart cannot. No ACME.
3. **helm-diff into the evidence bundle** — small, and it makes every other replay's
   output explain the change it survived.
4. **Istio, sidecar first, real nodes only** — and ambient after it. On KWOK beds,
   a recorded gap rather than a pass.

**The decision this brief cannot make.** All of the above pull an upstream chart at
proof time (Crossplane and cert-manager both) unless the charts are vendored. The
ACK proof already depends on a third-party registry, and that dependency has
already returned a 429 once in CI. Vendoring costs repo size and an update chore;
pulling costs availability. Whichever way it goes should be a stated rule for
replays, not a per-proof accident.

**Answered since (the image cache).** Neither, in the end: careenage now runs a
pull-through cache per host (`internal/substrate/kind/cache.go`), so OCI images and
charts are fetched once and served locally, and an HTTP-only chart is mirrored in
once and pinned by its own digest (`careenage cache mirror-chart`, then
`chart.cache` + `chart.digest` in a replay). A replay no longer reaches a chart
repository at run time, and the pin is a digest rather than a tag. The remaining
honest caveat is on a cold CI runner: the *first* pull still needs the network
unless the cache's storage is persisted — and it now is: the `proofs` and
`adapters` jobs restore `~/.careenage/cache` from the Actions cache, so a fresh
runner starts warm. See HANDOFF's cache section for the mechanics and the traps.
