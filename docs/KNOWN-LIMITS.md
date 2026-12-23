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
  Each divergence is recorded in the registry as `divergent`.
- **Shared real registries are risky.** Pulling images through a shared real
  registry can import vulnerable tags into it; prefer upstream pulls into the
  local registry.
- **inotify limits.** Five or more kind nodes need raised inotify limits.
- **Docker VM memory caps concurrent beds.** Report it rather than letting a bed
  get OOM-killed.
- **A sleeping host pauses runs.**
- **The registry mirror is a plain registry, not a proxy.** When a bed enables
  `registries.mirror`, containerd is pointed at a local registry for the
  production host, but images must be pushed into it under that host's path; it
  does not transparently proxy pulls.
- **Not yet built (declared but not honoured):** KWOK nodes (milestone 6),
  add-ons, and emulator IAM users/policies (milestone 2). Declaring a KWOK node
  is refused at load time rather than silently ignored.
