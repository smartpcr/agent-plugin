# harness:DSH-M5 evidence

Evidence of story `harness:DSH-M5` (impl.md stages DH-S-49 to DH-S-59;
[architecture](../architecture.md), [tech-spec](../tech-spec.md),
[implementation-plan](../implementation-plan.md)). Each stage closes on one record, `DH-S-<n>.md` in
this directory, in the form of [impl.md sec. 7.3](../../../harness/impl.md#73-the-evidence-record)
plus the M5 fields below. The per-feature, per-platform enabling table is [enabling-table.md](enabling-table.md) in this
directory (M5-W-9; written by implementation-plan Stage 1.2, filled by Stage 11.7).

| Stage | Kind | Record |
| --- | --- | --- |
| DH-S-49 | build | [DH-S-49.md](DH-S-49.md) |
| DH-S-50 | build, guarded batch 50.9 | [DH-S-50.md](DH-S-50.md) |
| DH-S-51 | build | [DH-S-51.md](DH-S-51.md) |
| DH-S-52 | build, guarded batch 52.14 | [DH-S-52.md](DH-S-52.md) |
| DH-S-53 | build | [DH-S-53.md](DH-S-53.md) |
| DH-S-54 | build, guarded batch 54.7 | [DH-S-54.md](DH-S-54.md) |
| DH-S-55 | build | [DH-S-55.md](DH-S-55.md) |
| DH-S-56 | build, guarded batch 56.10 | [DH-S-56.md](DH-S-56.md) |
| DH-S-57 | build | [DH-S-57.md](DH-S-57.md) |
| DH-S-58 | acceptance (46 scenarios, steps 58.1..58.19) | [DH-S-58.md](DH-S-58.md) |
| DH-S-59 | build (needs DH-S-58 closed) | [DH-S-59.md](DH-S-59.md) |

The scenario lists match [test/harness/acceptance-index.yaml](../../../../test/harness/acceptance-index.yaml):
15 guarded scenarios under DH-S-50, -52, -54 and -56 (5, 4, 5, 1) and 46 under DH-S-58;
`acceptance.CheckM5Index` holds the index to these lists in the `scenario-index` gate.

## Entry and closure rules the gate enforces

- **D-M5-1 (build now, close later).** Every build step and its `gate` rows may be built and merged
  before DH-S-48 closes. While `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` reads
  `Closure status: open`, the gate refuses every M5 stage closure record, every guarded record marked
  `Run kind: counted`, and any DH-S-58 or DH-S-59 run (`harness-gate records --story harness:DSH-M5`).
  A guarded run before then is marked `Run kind: rehearsal`, is recorded with its cleanup proof
  (M5-DOD-2), and never counts; it is re-run after DH-S-48 closes.
- **Skeletons.** Stage 1.2 opened every record with `Closure status: open`, a Steps row per owed step
  with no commit, and each scenario `pending`. `pending` is not an outcome: it records no run, so a
  DH-S-58 or DH-S-59 skeleton holds none, and a judged row reading `pending` keeps its stage open.
- **Venues.** `guarded` rows run in their build stage's batch (50.9, 52.14, 54.7, 56.10); `acceptance`
  rows run at their DH-S-58 step; a `later` row is a scenario a build stage authors (M5-W-5) whose
  result is recorded at its DH-S-58 step in [DH-S-58.md](DH-S-58.md). `gate` rows (in-process, golden,
  TEC-2 services) are admitted at any time.
- **Authoring.** Every indexed scenario is authored, as a `//dsh:scenario <id>` test under
  `//go:build scenario` that reaches a preflight and a cleanup call, by its owning build stage
  before its batch or run starts (M5-W-5). The test calls each in its own body or through functions
  of its own package, in any test file of that directory (P-285 (4)).

## Outcome vocabulary (architecture.md sec. 0.1)

| Outcome | When | Counts toward DH-S-58 closure | Feature |
| --- | --- | --- | --- |
| `passed` | the preflight passed and every Then holds | yes | enabled on that platform |
| `fail` / `fail (preflight: <service>)` | a Then fails, or the preflight of an environment that was obtained fails | blocks closure until re-run | disabled |
| `dropped (environment unavailable: <service>)` | D-M5-5: the environment could not be obtained; the row links its preflight record | removed from the exit set | disabled, listed in the enabling table |
| `open (credential policy)` | D-M5-3: only `DH-E-LLM-7`, `-8`, `-9`, `DH-E-STORE-4`, `DH-E-CONNECT-8` | removed from the exit set; carried as an open ledger row | disabled |
| `not run (macos-return-stage)` | D-M5-2: the macOS part of a scenario | removed from the exit set | disabled on macOS |

`skip` is never an outcome. Only `passed` enables a feature, and only on the platform where it passed.
An excluded row leaves the exit set but marks every deliverable it proves `built, not done` on that
platform.

## Record template (impl.md sec. 7.3 and the M5 fields)

Fill a record in place; keep the headings and table columns, the gate reads them. A guarded record
adds the `Run kind:` line; a skeleton and a build-only record have none. The M5 fields are:

- **Run kind** (`rehearsal | counted`), one line per guarded record (D-M5-1).
- **Outcome**: the Result column, from the vocabulary above.
- **Preflight record link**: in Artifacts, required for `dropped` and `fail (preflight: ...)`.
- **External program versions**: the Versions column (browser, `tmux -V`, `soffice --version`, ...).
- **Account class**: the Account class column, for example "signed-in Claude Code session"; never a
  credential, token or key (SP-11).
- **Lane, Run kind and Record** (guarded rows): the lane that ran the row (`wsl`, `windows` or
  `macos`), the run kind of the runner record the row was copied from, and that record's path under
  `runs/`. A step may be recorded by several runner records; where the columns exist a row counts only
  when its own Run kind reads `counted`. `DH-E-ELECTRONUPDATER-2` counts for step 50.9 only with a
  counted row on each of `wsl` and `windows`, each naming that lane's batch `50.9u` record
  (`runs/DH-S-50-guarded-50.9u-<lane>-<sha7>.txt`).
- **Cleanup proof**: under Cleanup evidence, the before-and-after comparison the scenario names.

```markdown
# DH-S-<n> evidence

Closure status: open

Run kind: rehearsal | counted

Evidence record of impl.md DH-S-<n> for story `harness:DSH-M5`.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| <n>.1 | DH-D-... | <merge commit> | |

## Scenarios

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class | Lane | Run kind | Record |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-... | <n>.<m> | Linux (WSL) | guarded / acceptance / later | <environment id> | <commit> | passed / fail (<diagnostic>) / fail (preflight: <service>) / dropped (environment unavailable: <service>) / open (credential policy) | <log link>, <preflight record link> | <program> <version> | <account class> | wsl / windows | rehearsal / counted | <runner record under runs/> |
| DH-E-... | <n>.<m> | macOS | guarded / acceptance | | | not run (macos-return-stage) | | | | macos | rehearsal / counted | <runner record under runs/> |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| <n>.1 | <what was done> | <what was seen> | <who> | <commit> | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source commit; Go version, the binary's SHA-256 and embedded version.

### Environment and fixture
Environment id (impl.md sec. 7.1), OS and version, sandbox backend, browser and version, external
program versions (also per row in Versions), fixture or recorded session.

### Exact tests and commands
Gate runner output; the exact `go test` lines; the value of `DSH_REQUIRE_SCENARIOS`; the preflight
command of each TEC-3 service and a link to its preflight record.

### Run identifiers
CI run and job id, or the local run-record id and its SHA-256; scenario ids; session ids; provider
request ids; per scenario run its credential kind and account class, never a credential value.

### Results
The outcome of each test and scenario from the vocabulary above, with the diagnostic of each failure.

### Manual checks
What was done, what was seen, by whom, at which commit, marked `manual`; one row each in the Manual
checks register above.

### Cleanup evidence
Cleanup proof: the before-and-after comparison the scenario names (a home listing, a process list, a
deleted profile or upload), or what was retained because cleanup failed.

### Open items
Rows left open and why (`open (credential policy)`, `dropped`, `not run`), with the deliverables they
leave `built, not done`.

## ClosureRecord
```
