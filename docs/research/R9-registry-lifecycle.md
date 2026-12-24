# R9 — the fidelity registry's own lifecycle hazards

Research brief R9 from `docs/ADVERSARIAL-REVIEW.md`. Answer, recommendation and
surprises for each of the three hazards. Everything below marked (code) was read
in this repo; everything marked (source) is cited.

## 1. `calibrate --write` overwrites from whatever bed is named

**What the code does (code).** `registry calibrate --name BED --write` requires
`--name` and nothing else. The path is: `Recalibrate(ctx, reg, src)` then
`WriteCalibration(path, reg)`.

- `Recalibrate` (`internal/fidelity/calibrate.go:273`) sets every check's
  `kubernetes_minor`, its `emulator` (when the check had one), **replaces the
  whole `pins` map**, and re-hashes every CRD the check lists — all from
  whichever bed was named.
- `WriteCalibration` (`calibrate.go:319`) edits the file in place with
  `os.WriteFile`, which truncates then writes. It is not atomic and keeps no
  backup.
- Nothing checks that `registry lint` was green first, and nothing knows which
  bed is the canonical one. The only place that says "the registry is calibrated
  to the policy bed (bed3)" is prose in `HANDOFF.md`.

**Consequences.** `calibrate --name bed6 --write` (the KWOK bed, which has no
policy layer and therefore no `backstop_image` pin) writes bed6's pins over
every check. The result looks exactly like a legitimate recalibration in the
diff, and the registry then fails `registry lint --name bed3` for every claim.
Because pins are *replaced wholesale*, a bed that pins fewer things silently
**drops** pins — and the lint only requires pins to be non-empty for a verified
claim (`registry.go:253`), so a dropped pin is not caught. A crash mid-write
loses the registry, which is the project's trust anchor.

**How other projects guard machine-written artifacts (source).** Snapshot/golden
practice is uniform: the writer is opt-in behind an explicit flag, and CI runs in
a no-write mode so a generated-file change must be committed and shows up in
review. Jest: "snapshots in Jest are not automatically written when Jest is run
in a CI system without explicitly passing `--updateSnapshot`"; its `--ci` flag
makes a new snapshot *fail* the test rather than be recorded. Sentry's snapshot
checks require an explicit approve step on the check run.

**Recommendation: adopt, in four small pieces.**

1. **Name the canonical bed in the repo, not in prose.** Add a
   `canonical_bed: bed3` field (registry file or org config) and have
   `calibrate --write` refuse when `--name` is not it, unless `--force` is given
   — and `--force` should say so loudly in its output so the commit message
   carries it.
2. **Write atomically.** Temp file in the same directory + `rename`. The
   registry is the one file whose loss is unrecoverable.
3. **Refuse to drop a pin.** If a check had pin `k` and the source has no value
   for `k`, that is a refusal (the bed pins fewer things), not a silent shrink.
4. **Make the write self-checking.** Run `Lint` (and schema validation) on the
   recalibrated registry and refuse the write if it introduced a finding.

## 2. Schema evolution, and what "unknown version refused" means here

**What the code does (code).** `fidelity/schema.json` is JSON Schema
draft 2020-12 with `"version": {"const": 1}` at the top level, a required
`checks` array, and `additionalProperties: false` **both** at the root and inside
each check. `fidelity.Load(pathSchemaPath, ...)` validates the document against
whichever schema path the caller names (`--schema`, default
`fidelity/schema.json`) and then decodes with `KnownFields(true)`.

So a document declaring `version: 2` is refused — but only because the schema
happens to pin the constant to 1. There is **no version dispatch**: the loader
always validates against the one file it was handed. A caller could point
`--schema` at v1 and get a confusing error for a v2 document instead of a clear
"unknown version".

**What the literature says (source).** With a **closed** schema the compatibility
matrix is unforgiving: adding an optional property is backward compatible but
*not* forward compatible (an old consumer rejects a document carrying the new
field); adding a required property is backward breaking; adding an enum value is
backward compatible, not forward; removing or tightening anything is backward
breaking. The agreed conventions: version the schema (not just the code), put the
version in `$id` and in the document, keep old versions published and immutable,
and deliver a breaking change as a **new file** rather than an edit. And: reject
unknown versions rather than guess.

**The crisp consequence for careenage.** The registry schema is closed *by
design* (catching a typo like `nmae` matters more for a trust anchor than being
lenient), and `additionalProperties: false` means **every new field is a
breaking change by construction** — additive evolution under version 1 is
impossible in principle. That is fine, but it has to be written down.

**Recommendation: adopt (documentation + a small loader change).**

- State the contract in `schema.json`'s description: `version` is the schema's
  major; a v2 document is a **new file** (`fidelity/schema-v2.json`), never an
  edit to v1; v1 stays immutable and loadable.
- Prototype: have `Load` read the document's `version` first and select
  `<base>-v<n>.json`, refusing an unknown version **by name** rather than by a
  schema-const mismatch. Today `--schema` decides, which is why the failure mode
  is a confusing error rather than a clear refusal.
- Keep the schema closed. Say in the README why, so a future contributor does not
  "fix" it by loosening `additionalProperties`.

## 3. Tag semantics: silent upgrade, and evidence that no longer exists

**Can a claim silently upgrade from `verified-by-proxy` to `verified`? (code)**
Not mechanically. No non-test code path writes a `Tag`:
`grep -n "Tag ="` finds assignments only in `registry_test.go`. `Recalibrate`'s
own doc comment says it "changes no tag and records no evidence", and `Lint`
only *rejects* combinations — it never promotes one. The only way a tag moves is
a human editing the YAML, which is the design working as intended. Confirmed.

**But the lint does not check that the evidence exists (code).** `Lint` requires
a verified claim to have non-empty `evidence` (`registry.go:226`) and non-empty
pins (`registry.go:253`), and it has rules for `divergent`, `real-only` and
`undefined` — but nothing stats the paths in `evidence`. So a claim can cite a
proof file that was renamed or deleted and go on reading as `verified`. That is
the same failure mode the F9 CI work was about: a proof that does not run rots —
and a proof that does not *exist* reads as verified.

**Recommendation: adopt, one rule.** In `Lint`, split `evidence` on commas and
require every entry to exist on disk. Two design notes: the field is already a
comma-separated list of repo-relative paths (checked against
`fidelity/registry.yaml`), and `Lint(reg)` currently takes no filesystem root, so
this needs a root argument. It belongs in the lint and not the schema — a schema
cannot stat files.

**Recommendation: ignore** the weaker case (a `verified-by-proxy` claim that
*could* be direct-but-verified). That is a claim reading as weaker than it is;
the lint exists to stop claims reading as *stronger*.

## Sources

- Jest, Snapshot Testing and CLI (`--updateSnapshot`, `--ci`):
  https://jestjs.io/docs/snapshot-testing , https://jestjs.io/docs/29.7/cli
- Sentry, Reviewing Snapshots (explicit approve):
  https://docs.sentry.io/product/snapshots/reviewing-snapshots
- Versioning a JSON Schema Without Breaking Consumers (the v1/v2 compatibility
  matrix; numbering rules; closed schemas):
  https://datahacks.dev/library/versioning-json-schema
- Published schema evolution policy (additive vs breaking; stable in-place
  breaking edits must fail the gate):
  https://github.com/OpenRAE/rae/blob/main/docs/decisions/adrs/adr-061-published-schema-evolution-policy.md
- Schema Evolution and Versioning (version as a path component; monotonic major):
  https://one.sourcemeta.com/guide/evolution/
