# Getting started

From a fresh clone to a running replica of a platform, in under fifteen minutes.
The only thing careenage needs is Docker; the rest is a Go toolchain and the
Kubernetes CLIs.

Every step below is exercised by `test/integration/milestone1.sh` and the
timing is checked by `test/integration/milestone7.sh`, so this is a path that
works, not a path that is documented.

## What you need

- **Docker** (Desktop on macOS, or any Docker daemon) — kind runs the nodes.
- **Go 1.24+** — to build the one binary.
- **kind, kubectl, helm** on `PATH`. `aws` if you will exercise the emulator.
- Around 4 GB of Docker memory for a single bed. Two beds want more.

```sh
brew install kind helm        # macOS; kubectl and go from your usual source
```

## Get the replica up

```sh
git clone https://github.com/sssstopensource-eng/careenage
cd careenage
go build -o careenage ./cmd/careenage
```

Bring up a bed. A bed is a *kind* cluster plus a local AWS emulator, carrying a
run identity that a real cluster cannot hold:

```sh
./careenage bed up --config configs/example-org.yaml --bed configs/example-bed.yaml --name bed1
```

That prints the node count and the run id. Now read the cluster back — every
call goes through the one guarded path, so you never point it at the wrong
thing:

```sh
./careenage verify  --config configs/example-org.yaml --name bed1     # the run identity holds
./careenage kubectl --config configs/example-org.yaml --name bed1 -- get nodes
```

Try to reach something you should not, and watch it refuse rather than run
(exit 4):

```sh
./careenage kubectl --config configs/example-org.yaml --name bed1 --context not-my-cluster -- get nodes
./careenage kubectl --config configs/example-org.yaml --name bed1 -- delete node bed1-worker
```

Tear it down. A clean start is always destroy-and-recreate, never a delete
inside:

```sh
./careenage bed down --config configs/example-org.yaml --name bed1
```

## Where to go next

- **A bed with the admission-policy layer** — `configs/policy-bed.yaml`. It
  installs Gatekeeper, a ValidatingAdmissionPolicy and the fail-closed backstop
  webhook. `careenage tools install` first; then `careenage policy test`,
  `careenage policy verify`, and `careenage registry lint --name bed3`.
- **A mixed kind + KWOK bed** — `configs/kwok-bed.yaml` declares simulated nodes
  in zones of their own, so a bed reproduces a production topology without a
  container per node.
- **Replaying a platform change** — `careenage replay run` applies an infra repo
  at ref A, then ref B over the same state, and reports what broke or was
  recreated. See `docs/DESIGN.md`.
- **In CI** — `action.yml` (GitHub) and `templates/careenage.yml` (GitLab) are
  thin wrappers over the same CLI; see `docs/CI.md`.

## When something is wrong

- **`bed up` fails partway.** A bed is all-or-nothing: the cluster and the
  emulator are torn down, so nothing half-built is left behind. Read the error,
  fix it, run `bed up` again.
- **A command says "no such bed" or "stale state".** No local state at all means
  the name is wrong; local state whose cluster is gone means the bed was lost
  (Docker was pruned or restarted) — remove the state directory under
  `~/.careenage/beds/<name>` and bring the bed up again.
- **Docker is out of memory.** One bed is comfortable on a laptop, two is not
  always. `docs/KNOWN-LIMITS.md` lists this among the things the replica does not
  reproduce.
