# Known limits

Documented from day one rather than discovered later. Each limit is a place the
replica is knowingly not like the real thing; the fidelity registry records the
ones that affect a check.

- **No in-place control-plane upgrade.** kind creates each Kubernetes minor
  fresh, so there is no in-place control-plane upgrade and no managed add-ons.
- **No Karpenter, Cilium, IRSA or Pod Identity reconciliation.**
- **Endpoint propagation is near-instant.** kind is kinder than EKS to rolling
  updates, because endpoints settle faster than they do in a real cluster.
- **The emulator's IAM and resource-policy semantics diverge from AWS in places.**
  Each divergence is recorded in the registry as `divergent`. Verified so far
  (floci 2.7.0):
  - Enforcement is deny-by-default and evaluates identity-based policies, so a
    scoped user is denied both an ungranted action in a service it *is* granted
    and any other service. This is the behaviour milestone 2 relies on.
  - **An unmodeled service is misrouted to another service's handler.** A call
    to a service floci does not model (e.g. `cloudsearch`) is evaluated as an
    action on a *different* service (observed: SQS), so the authorization
    decision names the wrong service. Claim IAM coverage only for services floci
    models; treat the rest as `divergent`.
- **Shared real registries are risky.** Pulling images through a shared real
  registry can import vulnerable tags into it; prefer upstream pulls into the
  local registry.
- **inotify limits.** Five or more kind nodes need raised inotify limits.
- **Docker VM memory caps concurrent beds.** Report it rather than letting a bed
  get OOM-killed.
- **A sleeping host pauses runs.**
- **ACK against a local endpoint needs three settings, not one.** The endpoint
  override, a separate identity/STS endpoint (otherwise the controller's startup
  `GetCallerIdentity` is hijacked), and the "allow unsafe endpoint URL" flag for
  an `http://` endpoint. Path-style addressing is also needed for S3.
- **kro is cloud-neutral.** It composes Kubernetes resources, so it reaches the
  emulator only through the ACK controllers (an ACK CR in a resource graph), not
  by talking to the emulator directly.
- **The registry mirror is a plain registry, not a proxy.** When a bed enables
  `registries.mirror`, containerd is pointed at a local registry for the
  production host, but images must be pushed into it under that host's path; it
  does not transparently proxy pulls.
- **Not yet built (declared but not honoured):** KWOK nodes (milestone 6),
  add-ons, and emulator IAM users/policies (milestone 2). Declaring a KWOK node
  is refused at load time rather than silently ignored.
