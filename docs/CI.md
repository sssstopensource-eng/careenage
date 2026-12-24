# CI adapters

careenage ships two CI adapters:

- a reusable **GitHub Action** — `action.yml` at the repo root;
- a **GitLab CI component** — `templates/careenage.yml`.

They are not two implementations of the same thing. Both declare the same
inputs and both invoke **one shared body**, `ci/adapter.sh`, which runs the CLI
and enforces the exit-code contract in exactly one place. `careenage ci conform`
checks the real files against that contract, and
`test/integration/milestone7.sh` runs the body against a live bed.

## The contract

The adapters declare these inputs, under the same names:

| input       | meaning                                                        |
| ----------- | -------------------------------------------------------------- |
| `command`   | the CLI command words, e.g. `bed up`, `verify`, `replay run`   |
| `config`    | path to the org config                                         |
| `name`      | bed name                                                       |
| `bed`       | path to the declarative bed spec (`bed up`)                    |
| `state_dir` | state directory; default `CAREENAGE_HOME` or `~/.careenage`    |
| `evidence`  | where the evidence bundle goes (`replay run`); reported back as an artifact path |
| `args`      | extra CLI flags, appended verbatim                             |
| `binary`    | a prebuilt binary; otherwise the body builds this repo          |

The body maps them to the CLI and passes the exit code through. The one piece
of policy it owns is the rule the contract itself states:

| code | meaning                       | CI does                                  |
| ---- | ----------------------------- | ---------------------------------------- |
| 0    | pass                          | green                                    |
| 1    | the change fails              | red                                      |
| 2    | baseline failed / RUN INVALID | red — no usable verdict, never a pass    |
| 3    | transient (a download failed) | the **only** code CI may retry; retried once |
| 4    | refused (wrong target/input)  | red, and **never** retried               |

Only 0 and 1 count as a run that produced a verdict. Code 2 covers "RUN INVALID"
— a run that saw nothing — and CI must read it as red, not as green.

## GitHub Actions

```yaml
- name: bring up the bed
  uses: sssstopensource-eng/careenage@v1
  with:
    command: bed up
    config: configs/example-org.yaml
    bed: configs/example-bed.yaml
    name: bed1
- name: verify it
  uses: sssstopensource-eng/careenage@v1
  with:
    command: verify
    config: configs/example-org.yaml
    name: bed1
- name: tear it down
  if: always()
  uses: sssstopensource-eng/careenage@v1
  with:
    command: bed down
    config: configs/example-org.yaml
    name: bed1
```

The action's `exit_code` output carries the code, so a later step can decide
what to do with it. The action holds no logic: one composite step, running
`ci/adapter.sh` and nothing else.

## GitLab CI

```yaml
include:
  - component: $CI_SERVER_FQDN/<project-path>/careenage@v1
    inputs:
      command: bed up
      config: configs/example-org.yaml
      bed: configs/example-bed.yaml
      name: bed1
```

The component's job writes the exit code to a dotenv report
(`careenage.env`), so a downstream job can read it as a variable. It, too, holds
no logic: one script entry, `ci/adapter.sh`, and no `before_script` or
`after_script`.

## Evidence bundles

A replay's verdict is an exit code, and an exit code cannot be audited after the
job that produced it is gone. `replay run` can write a machine-readable bundle:
the refs compared, the samples the probes took, the diffs, the run's own log, the
registry claims the run is evidence for, and a snapshot of the registry it was
measured against. Pass the path as the `evidence` input (it becomes
`--evidence`), and the body reports where it wrote:

- GitHub: the `evidence` output of the action.
- GitLab: an `evidence=` line in the dotenv report.

The path is reported, not guessed: upload it with the platform's own artifact
step (or leave it out — the bundle is not part of the exit-code contract).

```yaml
- name: replay the platform change
  id: replay
  uses: sssstopensource-eng/careenage@v1
  with:
    command: replay run
    config: configs/example-org.yaml
    name: bed5
    evidence: ${{ runner.temp }}/evidence.json
    args: --infra /path/to/infra --from REF_A --to REF_B --replay helm --proof test/integration/milestone5.sh
- name: keep the evidence
  if: always()
  uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4
  with:
    name: replay-evidence
    path: ${{ steps.replay.outputs.evidence }}
    if-no-files-found: ignore
```

`--proof` is optional: it names the proof the run is evidence for, and every
registry claim whose `evidence` names it is recorded in the bundle as referenced.
Without it the bundle still records the whole registry snapshot.

## Runners

A bed needs a Docker daemon, so docker-in-docker is a first-class mode: a GitLab
runner with a `docker:dind` service, or a GitHub runner (which provides Docker),
works. The bed never touches the shared `~/.kube/config` — every bed gets its
own private kubeconfig — so a runner does not need a pre-existing kubeconfig,
and one job cannot repoint another.

A runner that cannot run Docker cannot bring up a bed; it can still run the
checks that need no cluster (`careenage ci conform`, `careenage registry lint`,
`careenage policy test`).

## Keeping the adapters honest

```sh
careenage ci conform
```

It fails if either adapter stops delegating to `ci/adapter.sh`, grows a step or
a line of its own (`&&`, `||`, `;`, a `before_script`), or drops one of the
shared inputs — so the two cannot drift apart silently. The unit tests in
`internal/ci` pin each of those negative controls.
