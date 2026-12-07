# harness:DSH-M4 evidence

Evidence of story `harness:DSH-M4` (impl.md stages DH-S-23 to DH-S-48;
[tech-spec](../tech-spec.md), [implementation-plan](../implementation-plan.md)). Each stage closes on
one record, `DH-S-<n>.md` in this directory, in the form of
[impl.md sec. 7.3](../../../harness/impl.md#73-the-evidence-record) (EV-7, M4-DOD-9) and of the
[M1 evidence runbook](../../harness-DSH-M1/evidence/README.md#the-run-record) for local-lane run records.
The release's per-feature, per-platform enabling table is [enabling-table.md](enabling-table.md)
(tech-spec sec. 4.4, M4-DOD-7).

## Entry and closure rules the gate enforces

- **Entry.** `harness-gate entry --story harness:DSH-M4 --stage DH-S-<n> [--step <s>] [--scored]`
  checks the impl.md entry line of the stage (and of the step, for example 27.8 also needs DH-S-21 and
  DH-S-24) against the records: a needed stage is *built* when its record reads `Closure status: closed`,
  when it is at or below the index's `built-through`, or when its build record is ready. The guarded
  batch of a stage runs once its needs are built (M4-I-7). A **scored** run of DH-S-32, DH-S-39 or
  DH-S-48 is refused while DH-S-22 has no closed record, naming DH-S-22 and its open steps, among them
  22.12 (D-1, M4-C-1, M4-I-1). `harness-gate scenarios --stage` of an M4 stage runs this check as its
  first gate, so no scenario starts before it passes.
- **Results.** A row's result is `passed` (or `pass`), `fail (<diagnostic>)` or `not run (<reason>)`.
  `skip` is never a result: a required row whose service is unavailable records
  `fail (preflight: <service>)` (TEC-5 rule 3, M4-DOD-3), and a `skip` blocks closure on every row,
  replay rows included.
- **macOS and Safari.** Every macOS row of 27.8, DH-S-39 and 46.5 and every Safari row of DH-S-48 is
  recorded `not run (macos-return-stage)` (D-2, M4-C-3). Such a row is excluded: it does not hold its
  stage open. Any other result on it, `pass` or `skip` included, fails the check (INV-15); the label on a
  row that is not macOS or Safari is a blocker.
- **Held open.** Items H-1..H-6, H-8..H-12 and H-22 close at the step that names them; H-15..H-18 and
  H-20 open in M4 and close at 50.8 or 52.13 (M4-DOD-6; `closure.M4HeldOpen`). Status at Stage 10.5, as
  the records state it: H-6 is closed in code at 25.8 (recorded `built`; DH-S-25 open) and H-8 at 41.10
  (DH-S-41 not built); H-22 has no 43.2 row in `DH-S-43.md` yet. H-15 (35.6), H-16 and H-17 (43.6) and
  H-20 (42.7) are recorded held open, with no reachable control (M4-DIS-3); H-18 (44.4) has no record
  yet (`DH-S-44.md` is not written). None is closed by a closed stage until its stage closes.
- **DH-S-32 ClosureRecord.** `DH-S-32.md` holds a `## ClosureRecord` table (`Scenario | Step | OS |
  Credential | Run id | Commit | Result`), one row per `acceptance.S32Rows` row on its required OS plus
  the macOS half of DH-E-UTIL-4. `closure.S32Ready` admits it only with all 17 required rows `pass`, each
  with its run id and commit (M4-DOD-3); a real-model row whose run id names an `llm/replay` run, or a real-model
  row recorded credential `none`, is rejected as a replay pass (M4-C-20); the keyless DH-E-UICONV-5 row,
  indexed `evidence: replay`, may pass on its replayed turn. DH-S-32 counts as closed for
  the entries of DH-S-39 and DH-S-47 only when that table holds (`closure.ReadStageStates`).
- **DH-S-39 ClosureRecord.** `DH-S-39.md` holds a `## ClosureRecord` table with the same columns, one
  row per `acceptance.S39Rows` row (70 required) plus the five macOS rows, recorded
  `not run (macos-return-stage)` and excluded. `closure.S39Ready` admits it only with every required row
  `pass` with its run id and commit; a failed or unrun row keeps DH-S-39 open (M4-DOD-3). The status line
  reads `Closure status: closed at <commit>`; a commit after the 39.20 rows' recorded commits touching the
  Python client (37.3, 37.4), the wheel tool (37.5) or the binary lookup (37.6) reopens step 39.20 and
  DH-S-39 with it (M4-C-12; `closure.S39Reopens`, read commit by commit with `git log --name-only
  <commit>..HEAD`, so a reverted change still counts). A change confined to the Go binary, such as the 46.6
  Windows signature, does not. Only rerunning DH-E-PYSDK-1..3 on both lanes at a later commit clears it;
  moving the status line's commit does not.
- **DH-S-48 ClosureRecord.** `DH-S-48.md` holds a `## ClosureRecord` table with the same columns, one
  row per `acceptance.S48Rows` row (74 required, each on the browser lane of its OS) plus the four
  excluded rows: DH-E-ELECTRONBUILDER-1's macOS row and the Safari halves of DH-E-UICHAT-1,
  DH-E-LEXICAL-1 and DH-E-UICHAT-2 (OS cell `macOS (Safari)`), recorded `not run (macos-return-stage)`.
  `closure.S48Ready` admits it only with every required row `pass` with its run id and commit, under the
  DH-S-32 row rule (M4-C-20); a failed, preflight-failed or unrun row keeps DH-S-48, M4-SL-3 and M4 open
  (M4-DOD-3). `harness-gate ready|close --story harness:DSH-M4 --stage DH-S-48` runs that check on
  the committed record; it is the only DSH-M4 stage the command closes. The same rows regenerate the
  DH-S-40..DH-S-46 rows of the [enabling table](enabling-table.md) (`closure.RegenerateS48Features`,
  M4-I-10). A row enables its feature only when it is recorded at the scenario's own step and the
  closure row rule admits it.

## Slices (D-6)

A slice is complete when the stage it ends at is closed (tech-spec "Implementation slices").

| Slice | Stages | Ends when | State |
| --- | --- | --- | --- |
| M4-SL-1 | DH-S-23 .. DH-S-32 | DH-S-32 closed | open: DH-S-32's ClosureRecord has 0 of 17 rows `pass` (every scored run refused at entry: DH-S-17, DH-S-18, DH-S-22 not closed; DH-S-23..DH-S-31 not built) |
| M4-SL-2 | DH-S-33 .. DH-S-39 | DH-S-39 closed | open: DH-S-39's ClosureRecord has 0 of 70 required rows `pass` (every row refused at entry); completes when DH-S-39 closes, and reopens with 39.20 (M4-C-12) |
| M4-SL-3 | DH-S-40 .. DH-S-48 | DH-S-48 closed | open: DH-S-48's ClosureRecord has 0 of 74 required rows `pass` (every row refused at entry: no release candidate, DH-S-40..DH-S-47 not closed); completes when DH-S-48 closes |

## Record template (EV-7)

Copy the block below to `DH-S-<n>.md`. A build stage fills the steps, the owner defaults and the first
six evidence fields for its local tests and manual checks; an acceptance stage, and every guarded
scenario, fills all of them (impl.md sec. 7.3). Keep the headings and table columns: the gate reads them.

```markdown
# DH-S-<n> evidence

Closure status: open

Evidence record of impl.md DH-S-<n> for story `harness:DSH-M4`.

**Kind.** Build | Acceptance, P0 | P1. Entry: <impl.md entry line>.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| <n>.1 | DH-D-... | <merge commit> | |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-... | Linux (WSL) | guarded / acceptance | required | <environment id> | <commit> | passed / fail (<diagnostic>) / not run (<reason>) | <log link> |
| DH-E-... | macOS | guarded / acceptance | required | | | not run (macos-return-stage) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| <default> | <raised in> | <impl.md sec. 9.1 text> | <yes, as written / changed in (document)> | <owner> | <commit> |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| <n>.1 | <what was done> | <what was seen> | <who> | <commit> | manual |

## Evidence record (impl.md sec. 7.3)

The eight headings below are the impl.md sec. 7.3 fields (`closure.Fields713`); `harness-gate`'s shape
check requires each one, spelled exactly.

### Source and build identity
Source commit: the commit of the three modules (one commit, three tags). Build identity: Go version, the
binary's SHA-256 and embedded version.

### Environment and fixture
Environment id (impl.md sec. 7.1), OS and version, sandbox backend and reported enforcement, browser and
version, external program versions, fixture or recorded session.

### Exact tests and commands
Gate runner output; the exact `go test` lines; the value of `DSH_REQUIRE_SCENARIOS`.

### Run identifiers
CI run and job id, or the local run-record id and its SHA-256; scenario ids; session ids; provider
request ids; and per scenario run its credential kind (below).

**Credential kind.** Per scenario run, the credential kind and account class that ran it, never a
credential value:
- `none`: replay and no-model runs, and owner-runtime-key scenarios on every venue where no key may be
  used (they run keyless there);
- `claude-session` or `copilot-session`: a real-model run on the signed-in Claude Code or Copilot route,
  the only real-model credential of the gate, every guarded batch (23.14 .. 46.7), DH-S-48, manual
  checks and CI (`models-signed-in-claude-copilot`);
- `owner-runtime-key`: only for a scenario run of **DH-S-32 or DH-S-39** on an owner-approved machine,
  with the model API key the owner supplied at run time as an environment variable of the tester's
  shell (D-3, M4-C-4). The record names the account class (for example "owner's DeepSeek API account")
  and the kind `owner-runtime-key`; the key itself never appears in a record, log, file, configuration
  layer, child environment or CI secret (SP-11, EN-3). On any other stage or venue this kind is a
  violation.

This is the kind that actually ran, so it may differ from the index's `credential:` line: an
owner-runtime-key entry is indexed `credential: none` and records `owner-runtime-key` only on its
DH-S-32/DH-S-39 run. A real-model run never records `none` (M3-C-6), and keyless replay never counts
as an acceptance pass (M4-C-20).

### Results
Pass or fail per test and scenario, with the diagnostic of each failure. Skipped, blocked and not run
count as open, except `not run (macos-return-stage)`.

### Manual checks
What was done, what was seen, by whom, at which commit, marked `manual`; one row each in the Manual
checks register above.

### Cleanup evidence
Cleanup proof: the before-and-after comparison the stage names (a home listing, a repository state, an
access-control listing, a process list), or what was retained because cleanup failed.

### Open items
Held-open items (H-n) of the stage, deliverables waiting on a later scenario, rows left open and why.
```

## Owner defaults to answer before a stage starts (M4-C-10)

The [impl.md sec. 9.1](../../../harness/impl.md#91-defaults-the-owner-has-not-confirmed) defaults whose
"Confirm before" is an M4 stage. Each needs an owner answer (confirmed as written, or the holding document
changed) before its stage starts; the stage's record copies the row into its Owner defaults table with
the answer, who gave it and the commit.

| Stage | Default (impl.md sec. 9.1) | Raised in | Owner answer |
| --- | --- | --- | --- |
| DH-S-23 | A fork remembers its origin in two header fields; provider display names | I1 Q2; U-K2-11 | pending |
| DH-S-23 | Export carries committed events only, and the quote recogniser has the stated limits | session-views specification | pending |
| DH-S-25, DH-S-36 | The terminal-location context stays at P2 and off; the Office skill text is rewritten | I1 Q9 | pending |
| DH-S-26, DH-S-27 | Jobs and terminals end with the host; no supervisor process | core sec. 6.3, host sec. 5.3 | pending |
| DH-S-28 | The stream multiplexer for SSH is `yamux`, MPL-2.0 | I2 Q9 | pending |
| DH-S-29 | Subagent slots; a child cannot run on a remote machine | I1 Q10, core sec. 6.2 | pending |
| DH-S-30 | Schedule wake cap, job and goal caps | I1 Q10 | pending |
| DH-S-33 | MCP prompt templates become commands, subscriptions later; a fetched PDF is saved; search controls are optional; the two web tools keep minimal arguments; vendor command-line plugins get a contract and no first registrant | U-K1-7, U-K1-8, U-K1-9; core sec. 6.2; connector specification | pending |
| DH-S-35 | No compatibility version is declared to the vendor's gate; the telemetry exporter has no default destination; withdrawn by [DH-ADR-41](../../../harness/design.md#dh-adr-41): vendor account requests carrying the client version and language during a user-started sign-in (there is no such sign-in) | I1 Q6; I2 Q13; interaction specification (I2 Q8) | pending |
| DH-S-36 | No PDF rasteriser is embedded: page images need LibreOffice | I2 Q12 | pending |
| DH-S-37 | ACP offers no `session/load` | I3 Q6 | pending |
| DH-S-41 | A half-typed answer stays in the browser | host sec. 5.3 | pending |
| DH-S-42 | The session panel docks; arrow keys in the session list | U-K2-7; U-K2-9 | pending |
| DH-S-44 | A read-only team timeline; starting and renaming a member stay out of scope | U-K2-6 | pending |
| DH-S-45 | The product installs no per-user service | web-application specification | pending |
| DH-S-45 | An installable web app manifest without a service worker | I3 Q7 | pending |
| DH-S-47 | The remaining scope boundaries of both registers that gained a sentence or a small decision, published as known limits | core sec. 6.2, host sec. 5.2 | pending |

The other M4 stages (DH-S-24, -31, -32, -34, -38, -39, -40, -43, -46, -48) have no sec. 9.1 default.
