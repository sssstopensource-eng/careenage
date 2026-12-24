# R6 — supply chain: the cheap layers that are missing

Research brief R6 from `docs/ADVERSARIAL-REVIEW.md`. Three of the four layers
turned out to be already shipped by F9; what remains is the interplay with the
fidelity registry, which is the interesting part. Facts marked (code) were read
or run in this repo; (source) is cited.

## 1. govulncheck — already gating, and it is the right one to gate on

**Status (code).** F9 already added it to the `verify` job, on every push and
pull request: `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...`
(`.github/workflows/ci.yml:69`). Run against this tree today: **"No
vulnerabilities found."**

**False-positive rate (source).** govulncheck is the low-noise option *by
design* — it narrows reports by reachability (does this code call the vulnerable
function?) rather than by "is a vulnerable module in the graph". Its documented
limitations are the FP direction: it analyses function-pointer and interface
calls conservatively, "which may result in false positives or inaccurate call
stacks in some cases", and it can *miss* calls made through `reflect` or
`unsafe`. The known noisy mode is `-mode=binary` (symbol matching, no call
graph): containerd carries a PR that silences `-mode=binary` findings precisely
because `-mode=source` says the code does not call them. We run source mode,
which is the precise one.

**The trap worth writing down (source).** govulncheck **exits 0 when `-json`,
`-format sarif` or `-format openvex` is given, regardless of the number of
detected vulnerabilities** (its own documentation). Only the default text mode
is a usable exit-code gate. A future change that switches the step to SARIF for
GitHub code scanning — a natural-looking improvement — would silently disarm the
gate.

**Recommendation: adopt (already adopted); keep it gating PRs, in text mode.** If
SARIF is ever wanted for the code-scanning tab, run a **second** text-mode
invocation as the gate rather than replacing this one. Related: the Go tool has
an official Kubernetes integration under
`golang.org/x/vuln/cmd/govulncheck/integration/k8s`.

## 2. staticcheck — measured, not guessed

**Ran it (code).** `staticcheck@v0.8.2 ./...` (which pulled `x/tools` v0.51.0):

- **Default checks: 0 findings, exit 0.** The repo is clean at the set
  staticcheck runs by default.
- **`-checks=all`: exactly one finding.**
  `internal/policy/kyverno.go:8:1: comment on exported function KyvernoPolicy
  should be of the form "KyvernoPolicy ..." (ST1020)`. The comment begins
  "Kyverno's policy type changed upstream", which is good prose but not the
  required form.

A control file (`fmt.Sprintf` with no directives, S1039) was added and removed to
confirm the tool was really analysing the module; the tree was left clean.

**Recommendation: adopt at the DEFAULT check set.** It is a ratchet, not a
cleanup: there is nothing to fix today, so adding the step locks the current
state with no review noise. The ST1020 is cosmetic and `ST*` is a style group —
either fix the one comment and enable `-checks=all`, or leave the default set.
Cost: one step in the existing `verify` job, next to govulncheck.
**Shipped:** a `staticcheck` step pinned at `v0.8.2`, default check set, in the
`verify` job.

## 3. Dependabot/Renovate, and the calibration interplay (the real finding)

**Status (code).** There is no `.github/dependabot.yml`, no `renovate.json`, and
no updater of any kind. The module pins `k8s.io/* v0.38.0` and the CI actions are
SHA-pinned (F9) with nothing to keep the SHAs moving.

**What the ecosystem does (source).** Dependabot's `groups` take `patterns` per
ecosystem; the community standard for a Go module on the Kubernetes train is a
group like `patterns: ["k8s.io/*", "sigs.k8s.io/*"]` with `k8s.io/klog/v2`
excluded (klog versions independently of the release train), a `golang.org/x/*`
group, and a single `*` group for the `github-actions` ecosystem.
`containers/kubernetes-mcp-server#1101` makes the case precisely: a `0.36.0` bump
"opened 7 separate PRs that all require Go 1.26", so grouping is what makes the
lockstep move reviewable. `applies-to` defaults to `version-updates`, so security
advisories still arrive as individual PRs — intentional, keep it.

**The interesting part (code + the project's own pitfall).** A k8s.io minor bump
is exactly the change that invalidates registry calibration: it reaches
`internal/execx`, which `internal/policy` imports, so the backstop image digest
changes and `registry lint --name bed3` reports drift for every check. The
expected sequence is rebuild → `bed up` → `registry calibrate --name bed3
--write` → commit → re-run `milestone3.sh`.

**But that gate is not in the PR path.** The `verify` job runs
`registry lint` **without `--name`** (`ci.yml:73`), which is schema + lint only —
it cannot see calibration drift, because deciding drift needs a live bed. The
calibration check runs in the nightly `proofs` matrix via `milestone3.sh`. So a
Dependabot k8s.io PR could merge with PR CI green and leave the registry reading
as verified against a bed that no longer produces those numbers, until the
nightly.

**Recommendation: adopt, and write the interplay down.**

1. `.github/dependabot.yml`: gomod groups `kubernetes`
   (`k8s.io/*`, `sigs.k8s.io/*`, minus `k8s.io/klog/v2`), `golang-x`
   (`golang.org/x/*`), and `aws` (`github.com/aws/aws-sdk-go-v2*`); plus a
   `github-actions` group with `patterns: ["*"]`. Weekly.
2. A comment in that file naming the `kubernetes` group as the one that
   invalidates the registry calibration, and the recalibration sequence in the
   PR that lands it. A `kubernetes` group PR that arrives without a
   `fidelity/registry.yaml` diff is the smell.
3. The honest options for gating it, since the calibration check needs a cluster
   and the `verify` job has none: **(i)** accept the nightly as the backstop and
   label the group's PRs; or **(ii)** run `milestone3.sh` in the PR path for
   `kubernetes`-group PRs only. Cheapest useful thing either way: a line in the
   PR template ("did the calibration move, and did you re-run milestone3?").

**Shipped:** `.github/dependabot.yml` carries those groups, with the
recalibration sequence as the file's header comment. The gating question (i)/(ii)
is still open — it needs a decision about cluster time on PRs, not code.

## 4. Signing and SBOM — recommend against, with reasons

**Status (code).** The registry already pins the backstop image by a
**content-addressed digest**: `fidelity.ImageDigest` hashes the image's
`RootFS.Layers` (deliberately not the image ID, which carries the build
timestamp), and the same digest appears as `backstop_image` in every calibrated
claim — recorded, not linted, because the image is built locally and its digest is
reproducible only on the machine that built it (see `observed_pins` in
`fidelity/registry.yaml`). The image is built locally, per bed, and never pushed to a registry. The
repo publishes no release artifacts at all: no goreleaser, no image publish, no
workflow that signs anything, and the README says "Not ready for adoption yet."

**What each layer actually proves (source).** An SBOM says what a generator
reports is inside; a signature says a trusted signer endorsed particular content
and it has not changed; an attestation *binds* an SBOM or provenance to a
specific digest; provenance says how the artifact was built. A signature alone
"does not reveal the contents of an image", and an SBOM alone "does not prove who
published the artifact". Standard practice for images that *are* published: sign
by digest after publishing, attach the SBOM as a signed attestation rather than a
loose file, and prefer keyless OIDC signing in CI (the default in cosign 2.x+).

**Recommendation.**

- **Backstop image: ignore.** A signature adds *identity*, not integrity, and the
  registry already pins a strictly stronger property for the question that
  matters here — the **content**, not the signer. There is no registry and no
  consumer to verify against, and the image never leaves the machine. Signing
  would add a key/OIDC dependency to bed bring-up for nothing verifiable. Revisit
  only if the backstop image is ever published for adopters.
- **Release binaries: ignore for now**, because there are none. When the repo
  does publish (README's "not ready for adoption" is the gate), the answer is the
  standard one: keyless cosign + SLSA provenance + SBOM attestation.
- **Cheap and real instead:** the built binary already carries its module
  inventory (`go version -m ./careenage`), and since F9 the CI uploads per-job
  logs as artifacts — an SBOM *artifact* is a two-line addition whenever a
  release job exists.

## 5. SHA-pinned actions — already done

F9 pinned all four action refs by commit SHA with the tag in a trailing comment
(`actions/checkout@11d5960a… # v4`). **Recommendation: keep**, and let the
`github-actions` Dependabot group keep them moving — a SHA bump is auditable in
the diff in a way a moved tag is not.

## Surprises

1. **govulncheck exits 0 in every machine-readable format**, no matter what it
   finds. Switching to SARIF for the code-scanning tab would quietly turn the
   gate off.
2. **The registry's calibration gate is not in the PR path at all.** The `verify`
   job's `registry lint` has no `--name`, so it cannot see calibration drift; a
   Dependabot k8s.io bump can merge green and break the calibration until the
   nightly. That is the gap the review's F9 fixed for the *proofs* and left open
   for the *calibration*.
3. **staticcheck's default set is clean; `-checks=all` is not.** The one finding
   is a doc-comment form issue on `KyvernoPolicy` — the first line does not start
   with the function name.
4. **A signature would prove less than what the registry already pins.** The
   content-addressed layer digest is a stronger claim about the artifact than a
   signer identity is.

## Sources

- govulncheck documentation — limitations and exit codes:
  https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck
- containerd, silencing `-mode=binary` false positives:
  https://github.com/containerd/containerd/pull/11571
- Go IDE vulnerability scanning (imports-based FPs vs govulncheck):
  https://go.dev/doc/security/vuln/editor
- Dependabot grouping:
  https://docs.github.com/en/code-security/tutorials/secure-your-dependencies/optimizing-pr-creation-version-updates
- A real grouped config (k8s.io/sigs.k8s.io minus klog, golang.org/x):
  https://github.com/NVIDIA/nodewright/blob/main/.github/dependabot.yml
- The lockstep argument for grouping the Kubernetes train:
  https://github.com/containers/kubernetes-mcp-server/pull/1101
- Cosign signature vs attestation vs SBOM:
  https://oneuptime.com/blog/post/2026-08-11-cosign-signature-attestation-sbom-differences/view
- SBOMs vs attestations: https://chainguard.dev/supply-chain-security-101/sboms-vs-attestations
- OWASP, artifact signing and provenance:
  https://owasp.github.io/DevSecOpsGuideline/2-Process/2-3-Build/2-3-6-Supply-Chain-Security/2-3-6-2-Artifact-Signing-and-Provenance
