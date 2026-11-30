---
title: "dsh M3 -- the web UI, a first working harness"
storyId: "harness:DSH-M3"
---

> **Livedoc.** Tick a box only when the work it names has merged (steps) or the proof it names has passed and is recorded (scenarios). This plan executes [impl.md](../../harness/impl.md) stages [DH-S-19](../../harness/impl.md#dh-s-19) to [DH-S-22](../../harness/impl.md#dh-s-22) in impl.md's order, with impl.md's step ids (19.1..22.12), under the contract of [tech-spec.md](tech-spec.md) (scope sec. 3, constraints M3-C-1..15, operator decisions M3-DEC-1..7, definition of done M3-DOD-1..7) and the design of [architecture.md](architecture.md) (components C58..C86, routes sec. 5.3, Test & Environment Contract rows TC-01a..TC-26m, `service:*` names). Scenario scripts are owned by [e2e-scenarios.md](e2e-scenarios.md). M1 and M2 decisions ([../harness-DSH-M1/decisions.md](../harness-DSH-M1/decisions.md)) stay in force; a step that follows one cites it by name.
>
> **Reading the tags.** Every step names its impl.md step id, its deliverable (`DH-D-*`) and component (`C*`). Every scenario carries `[proof: ...; deps: ...]` with the four proof kinds of architecture.md's contract: `in-process` (logic, zero external I/O), `golden` (a committed snapshot is the oracle), `service:<name>` (an ephemeral gate-host service -- `sqlite-embedded`, `loopback-http`, `tempfs`, `dsh-process`, `go-toolchain` -- or a provided service reached only through its preflight -- `chromium`, `model-route-claude-code`, `linux-scratch-home`, `windows-host`, `second-machine`, `trusted-tls-proxy`, `firefox-geckodriver`), `lab` (not used: M3 has no lab row). Persisted or external state is never `in-process`. Only `in-process` and `golden` rows are proved inline by the implementing step (architecture.md "Rules for downstream documents" rule 1).
>
> **Two orders (M3-DEC-1, operator decision `m3-entry-records`).** *Code* of Phases 2 to 4 may be written and merged now, against the M2 contracts in the tree, in the dependency order below. *Records and runs* -- creating or filling any live record under `docs/stories/harness-DSH-M3/evidence/` (Stage 1.4), any step tick, guarded batch (Stages 2.11, 4.14), manual check (Stages 2.12, 3.14, 4.15) and every Phase 5 run -- wait for `harness-gate entry --story harness:DSH-M3` (Stage 1.3) to pass; until then gate work uses immutable fixtures under `tools/harness-gate/testdata/` only. Merged code is not "built"; "built" is decided by `harness-gate ready --story harness:DSH-M3 --stage DH-S-n --built`, never by code in the tree. Every gate command in this plan names `--story harness:DSH-M3`, because `closure.DefaultStory` stays `harness:DSH-M2`. *Built* and *done* are never merged (M2-C-3).
>
> **Venues (M3-C-15).** `gate` (`tools/harness-gate/lanes/win.ps1`, `lanes/wsl.sh`, hosted CI; Go `1.27.4`) runs only `in-process`, `golden` and ephemeral `service:*` rows and never needs a browser. `browser-lane` is a separate required hosted CI job on `ubuntu-latest` and `windows-latest` (Stage 4.13). `guarded` and `acceptance` run on the lane machines with `DSH_BROWSER` pointing at a pinned Chrome for Testing. Every Chromium venue calls `browser.Preflight` first (Stage 1.5), which fails the run and never skips.
>
> **Outcome of this plan (M3-DEC-2, M3-DOD-7).** Step 22.12 stays open (Firefox `manual`, Safari `not run`), so this plan ends with "S22 steps 22.1 to 22.11 passed; 22.12 open; M3 reached: no". No box in this document claims S22 or M3 closed.

# Phase 1: M3 Entry and Evidence Scaffolding

## Dependencies
- _none -- start phase_

## Stage 1.1: Acceptance Index Evidence Kind Field

### Implementation Steps
- [ ] Extend the line parser in `tools/harness-gate/acceptance/index.go` with one optional, typed per-entry key `evidence:` (indent 6, like `credential:`), parsed by a new `ParseEvidence` into `acceptance.Evidence` with exactly three values `replay`, `real-model`, `no-model` (tech-spec sec. 4.2 "three kinds of evidence"); add `Evidence Evidence` to `acceptance.Entry`. An entry without the key keeps parsing as today and reports `Evidence() == ""` ("unstated"), so every M1 and M2 entry of `test/harness/acceptance-index.yaml` loads unchanged; a second `evidence:` line or an unknown value is a line-numbered error like a second `credential:`.
- [ ] Add the focused validation in the same file: `evidence: real-model` requires `credential:` other than `none`; `evidence: replay` and `evidence: no-model` require `credential: none` (M3-C-6, M3-DEC-5); the error names the line and the entry id.
- [ ] Extend `tools/harness-gate/acceptance/acceptance_test.go` with table cases for the new key (accepted values, unknown value, duplicate key, credential mismatch, entry without the key) and a regression case that loads the committed index byte-for-byte as it is before this stage.
- [ ] Only after the parser change merges, extend `test/harness/acceptance-index.yaml` (C86): keep the existing `DH-S-19` (STORAGE-1), `DH-S-21` (BOOT-2) and `DH-S-22` (BOOT-1, HUMAN-6, HOST-1, HOST-2, BUNDLE-3) entries; add `DH-S-21` DH-E-HUMAN-2 and the missing `DH-S-22` entries DH-E-WEBAPP-5, DH-E-API-1, DH-E-API-2, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2, DH-E-UICORE-1, -2, -3, DH-E-UIKIT-1, -2, -5, DH-E-UICONV-1, DH-E-UICHAT-5, DH-E-HUMAN-1, DH-E-HUMAN-7; add the authored-here, run-later entries DH-E-UICONV-2 and DH-E-API-5 under `DH-S-48`, DH-E-UICONV-4 under `DH-S-39`, DH-E-UICONV-5 under `DH-S-32`; give every M3 entry `evidence:` copied from tech-spec sec. 4.2 and a YAML comment naming its TC row and venue; `built-through` stays `DH-S-11`.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Evidence key parsed and validated -- Given in-memory index texts with `evidence: replay` plus `credential: none`, `evidence: real-model` plus `credential: none`, `evidence: browser` and an entry with no `evidence:` line, When `acceptance` parses each, Then the first parses with `Evidence` `replay`, the second and third fail with a line-numbered error naming the entry, and the fourth parses with an unstated evidence kind [proof: in-process; deps: none -- index texts are string fixtures]
- [ ] Scenario: Pre-M3 index still loads -- Given the committed copy of `test/harness/acceptance-index.yaml` as it stood before this stage, saved as `tools/harness-gate/acceptance/testdata/index_m2.yaml`, When the parser loads it, Then it succeeds with the same entries and `built-through` as before (backward compatibility) [proof: golden; deps: committed fixture copy is the input, committed `index_m2.golden` listing is the oracle]
- [ ] Scenario: Live index lists every M3 scenario -- Given the committed `test/harness/acceptance-index.yaml` after the extension, When the index test loads it, Then each of the 23 scenarios of tech-spec sec. 4.2 and the 4 of sec. 4.5 appears exactly once under the stage tech-spec names, each M3 entry states `evidence:`, and `built-through` is unchanged at `DH-S-11` [proof: golden; deps: the committed index file is both input and oracle; no service]

## Stage 1.2: M3 Story Registration in the Closure Gate

### Implementation Steps
- [ ] Register `harness:DSH-M3` in `closure.Stories` (`tools/harness-gate/closure/shape.go`), leaving the `harness:DSH-M2` value and `DefaultStory = "harness:DSH-M2"` byte-for-byte unchanged: `Stages` DH-S-19..DH-S-22; `BuildStages` DH-S-19, DH-S-20, DH-S-21 (DH-S-22 is an acceptance stage); `Deliverables` the 33 of tech-spec sec. 3.2 with `P0: 28, P1: 5` (API-6, HOST-10, UICORE-5, UICORE-6, UIKIT-3 are P1); `BuiltIn` from the "Deliverables built" column; `DoneCandidates` and `Finishing` from the three "done" classes of sec. 3.2 (3 done when built at their build stage, 7 at DH-S-22, 7 at DH-S-22 only with 22.12); `HeldOpen` H-5, H-6, H-8, H-9, H-22.
- [ ] Add `m3Obligations` in `tools/harness-gate/closure/obligations.go`: `DH-S-19` steps 19.1..19.7, manual checks (19.x SSE reconnect walk; forgery walk), owner default "the six continuation failure codes", scenario row DH-E-STORAGE-1 (variant `Linux (WSL)`, venue `guarded`, leg `required` -- exactly the row `guardedrun.go` prints for the WSL lane, as M2's `DH-E-STORE-1` obligations do); `DH-S-20` steps 20.1..20.15, manual check (20.15 gallery walk), owner defaults "on-screen name `dsh` with a neutral mark", "phones best effort", "F-5 import-map hash sources"; `DH-S-21` steps 21.1..21.13, the two manual checks of impl.md DH-S-21, scenario rows DH-E-HUMAN-2 and DH-E-BOOT-2 (each variant `Linux (WSL)`, venue `guarded`, leg `required`); `DH-S-22` one scenario row per 22.x scenario of tech-spec sec. 4.2, with `Variant` naming the browser, except the two OS-legged scenarios whose `Variant` names the OS (each leg `required`): DH-E-WEBAPP-5 owes `Linux` (hosted `ubuntu-latest`) and `Windows` (hosted `windows-latest`) rows, and DH-E-BOOT-1 owes `Windows 11` and `Linux` rows (Stage 5.4); for the rest, so DH-E-UICONV-1 owes `chromium`, `firefox` and `safari` rows (M3-DEC-4) and each engine-sensitive scenario of M3-DEC-3 owes `firefox` and `safari` rows at 22.12.
- [ ] Generalise `closure.Milestone` in `milestone.go` with `GuardedBy map[string][]string` (stage -> guarded scenarios) and make `Story.Check` read it when set, else the existing `GuardedStage`/`Guarded` pair, so M2's predicate and its tests are unchanged. Set the M3 milestone: `Name: "M3"`, `Closed: ["DH-S-22"]`, `GuardedBy: {"DH-S-19": ["DH-E-STORAGE-1"], "DH-S-21": ["DH-E-HUMAN-2", "DH-E-BOOT-2"]}` (M3-DOD-7).
- [ ] Add the evidence-kind judgment to `closure.Ready` (`closure.go`, `scenarioBlockers`): when the index entry reads `evidence: real-model`, a `passed` row whose `evidence` column reads `replay` does not count and yields the blocker `<id>: replay evidence cannot close a real-model row (M3-C-6)`; `manual` and `not run` rows never count as passed (M3-C-7; the existing `executed`/`judge` rules, extended with `manual`).
- [ ] Add `--story` to `harness-gate guarded` (`tools/harness-gate/guardedrun.go`, default `closure.DefaultStory`) store it on `guardedRun` (new `story` field) and change the seam to `guardedEntry(root, story string, w io.Writer)` reading `closure.Entries[story]` instead of the default story; the `entry` gate stays first in `(*guardedRun).gates`, which needs only `Config.Root` (no toolchain), so tests drive the entry refusal through `gates(&Config{Root: tree})[0]` without `NewConfig`'s module and go-floor bootstrap; so `harness-gate guarded --story harness:DSH-M3 --stage DH-S-19` checks the M3 entry; M2's invocation without `--story` behaves as today.
- [ ] Commit immutable fixtures under `tools/harness-gate/testdata/closure/m3/` -- `real_model_replay/`, `manual_row/`, `multi_browser/` (a DH-S-22 record whose DH-E-WEBAPP-5 has only its `Linux` row), `boot1_one_leg/` (DH-E-BOOT-1 with only its `Linux` row), `guarded_missing/`, `guarded_bad_leg/` (a DH-E-STORAGE-1 row with leg `linux`), `ready_open/` (a DH-S-19 record that passes `ready --built` but still reads `Closure status: open`) -- each a tree with an index and `docs/stories/harness-DSH-M3/evidence/` records, plus `expected.golden` with each tree's exit code and stdout. Tests read these fixtures only, never live records.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-acceptance-index-evidence-kind-field

### Test Scenarios
- [ ] Scenario: Replay row never passes a real-model entry -- Given an in-memory index listing DH-E-HUMAN-1 under `DH-S-22` with `evidence: real-model` and an in-memory record whose only DH-E-HUMAN-1 row reads `evidence: replay, result: passed`, When `Stories["harness:DSH-M3"].Ready` evaluates `DH-S-22` without `built`, Then it returns the blocker "replay evidence cannot close a real-model row" for DH-E-HUMAN-1; with a second row `evidence: real-model, result: passed` it returns none for that scenario (M3-C-6) [proof: in-process; deps: none -- index and record are string fixtures]
- [ ] Scenario: Manual and per-browser rows block -- Given an in-memory DH-S-22 record where DH-E-UIKIT-5 [firefox] reads `manual` and DH-E-UICONV-1 has only a `chromium` row `passed`, When the M3 story's `Ready` runs, Then DH-E-UIKIT-5 is reported not passed and DH-E-UICONV-1 [firefox] and [safari] are reported as owed rows with no row (M3-C-7, M3-DEC-4) [proof: in-process; deps: none]
- [ ] Scenario: M2 behaviour preserved -- Given the existing `closure_test.go`, `milestone_test.go` and `stageclose_test.go` suites, When they run after the change, Then they pass unchanged, and `harness-gate ready --stage DH-S-16 --built` with no `--story` still reads the M2 story [proof: in-process; deps: none -- existing string fixtures]
- [ ] Scenario: Subcommands over the M3 fixtures -- Given the committed trees under `testdata/closure/m3/`, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>`, `harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built --root <tree>` and `harness-gate milestone --story harness:DSH-M3 --root <tree>` run on each, Then exit codes and stdout equal `expected.golden`; on `guarded_missing/` the milestone check names DH-E-STORAGE-1 [Linux (WSL)]; on `guarded_bad_leg/` `ready --stage DH-S-19 --built` reports `leg "linux" is neither required nor recorded` [proof: golden; deps: committed immutable fixture trees are the input, the committed golden is the oracle]

## Stage 1.3: M2 Closure Entry Check for M3

### Implementation Steps
- [ ] Add `closure.Entries["harness:DSH-M3"]` in `tools/harness-gate/closure/entry.go` (M3-DEC-1; tech-spec sec. 3.1 table (b), first row: "M2 closed: DH-S-17, DH-S-18 `closed`; 16.8 guarded batch passed (needs M1 closed)"): `Prior: "harness:DSH-M2"`, `PriorStages` DH-S-12..DH-S-18, `BuiltThrough: "DH-S-18"`, `Deliverables` the 35 keys of `m2Deliverables` in M2 tech-spec order. The existing `Entry.Check` (closed status lines, complete deliverable table, built-through) is necessary but not sufficient, so extend `Entry` with two fields that are zero in the M2 entry value (M2 behaviour unchanged): `Requires []string` -- entries that must themselves pass first, here `["harness:DSH-M2"]`, so `Entries["harness:DSH-M2"].Check` over the M1 records and M1 closure record runs (M1 closed); and `PriorMilestone bool` -- `Check` also requires `Stories[Prior].Check` to report the M2 milestone met (DH-S-17 and DH-S-18 closed in their modes, every DH-S-16 guarded row of 16.8 `passed` with evidence) and the M2 closure record's declaration to read `M2 reached: yes` with no `DeclarationProblems`. `EntryInputs` gains the M1 inputs and the M2 index view; conditions are reported in a fixed order: M1 entry, M2 records, M2 closure table, M2 milestone, M2 declaration, built-through.
- [ ] Add the stage entry as a scheduled CLI extension: `harness-gate entry --story harness:DSH-M3 --stage DH-S-22` (new `--stage` flag in `tools/harness-gate/entry.go`) additionally requires `Stories["harness:DSH-M3"].Ready(x, "DH-S-21", rec, true)` to return no blocker (so the 21.13 rows DH-E-HUMAN-2 and DH-E-BOOT-2 are `passed`) and the M2 `DH-S-17` record to read closed (impl.md DH-S-22 "Entry"). Without `--stage` the command checks the story entry only; `--stage` with any other value is a usage error.
- [ ] Commit immutable fixtures `tools/harness-gate/testdata/entry/m3/m2_open/` (seven M2 records with DH-S-17 open, M2 closure without every deliverable, `built-through: DH-S-11`), `m2_status_only/` (seven M2 records reading closed, a complete M2 deliverable table and `built-through: DH-S-18`, but one M1 record open, the M2 declaration `M2 reached: no` and the DH-S-16 DH-E-STORE-1 [Linux (WSL)] guarded row `not run`), `m2_closed/` (eleven closed M1 records with a complete M1 closure record, seven closed M2 records, every DH-S-16 guarded row `passed`, a complete M2 closure record declaring `M2 reached: yes`, `built-through: DH-S-18`) and `m2_closed_s21_open/` (as `m2_closed` plus an M3 `DH-S-21.md` whose 21.13 rows read `not run`), with goldens `m2_open.golden`, `m2_status_only.golden` and `m2_closed_s21_open.golden`.
- [ ] Make `harness-gate records`, `ready` and `close` for `--story harness:DSH-M3` (in `tools/harness-gate/stageclose.go`) first evaluate `closure.Entries[story].Check` whenever any file exists under `docs/stories/harness-DSH-M3/evidence/`, and report each unmet entry condition as a blocker naming the offending record (records may not precede entry); for `--story harness:DSH-M2` (the default) the commands behave as today, proven by the existing M2 goldens.
- [ ] Document in `tools/harness-gate/README.md` that `harness-gate entry --story harness:DSH-M3` is the mandatory first command of opening the live records (Stage 1.4), the guarded batches (`harness-gate guarded --story harness:DSH-M3`, Stages 2.11 and 4.14), the S19, S20 and S21 manual checks and stage records (Stages 2.12, 3.14, 4.15) and, with `--stage DH-S-22`, of every Phase 5 run; the gate venue (`verify`) never calls it.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-story-registration-in-the-closure-gate

### Test Scenarios
- [ ] Scenario: Entry refused while an M2 record is open -- Given seven in-memory M2 records of which `DH-S-17` reads `Closure status: open`, When `Entries["harness:DSH-M3"].Check` runs, Then it fails naming `DH-S-17`; with all seven closed, a complete M2 closure record and `built-through: DH-S-18` but an open M1 record, or `M2 reached: no`, or a DH-S-16 guarded row `not run`, it still fails naming that one condition; only with all of them met does it return none [proof: in-process; deps: none -- records are string fixtures]
- [ ] Scenario: Closed status lines do not satisfy entry -- Given the committed fixture tree `testdata/entry/m3/m2_status_only/`, When `harness-gate entry --story harness:DSH-M3 --root <tree>` runs, Then it exits 1 and its output equals `m2_status_only.golden`, naming the open M1 record, the M2 milestone refusal for DH-E-STORE-1 [Linux (WSL)] and the declaration `M2 reached: no`, and no M2 status-line condition [proof: golden; deps: committed immutable fixture tree and golden]
- [ ] Scenario: S22 entry needs DH-S-21 built with 21.13 passed -- Given the committed fixture tree `testdata/entry/m3/m2_closed_s21_open/`, When `harness-gate entry --story harness:DSH-M3 --stage DH-S-22 --root <tree>` runs, Then it exits non-zero with output equal to `m2_closed_s21_open.golden` naming DH-E-HUMAN-2 and DH-E-BOOT-2; on `m2_closed/` without `--stage` it exits 0 [proof: golden; deps: committed immutable fixture trees are the input, committed goldens are the oracle]
- [ ] Scenario: Records refused while entry is unmet -- Given the fixture tree `testdata/entry/m3/m2_open/` plus one M3 record, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built --root <tree>` runs, Then it exits non-zero naming the unmet entry; `harness-gate ready --stage DH-S-16 --built` on the M2 fixture tree still equals its existing golden [proof: golden; deps: committed fixture trees and goldens]
- [ ] Scenario: Live entry result agrees with live records -- Given the repository's current `docs/stories/harness-DSH-M2/evidence/` and index (whatever their state), When `harness-gate entry --story harness:DSH-M3` runs, Then it exits 0 if and only if the M2 entry passes (M1 closed), all seven M2 records read closed, the M2 closure lists every M2 deliverable, the M2 milestone predicate holds with `M2 reached: yes` and `built-through` is at least `DH-S-18`, and otherwise names exactly the unmet conditions [proof: golden; deps: committed live M2 records and index are both input and oracle; state-relative, so it stays valid as M2 closes]

## Stage 1.4: M3 Live Evidence Records Opened at Entry

### Implementation Steps
- [ ] Gate: run `harness-gate entry --story harness:DSH-M3`; do nothing else in this stage until it exits 0 (M3-DEC-1, tech-spec sec. 3.1 table (b)). Before that, no file exists under `docs/stories/harness-DSH-M3/evidence/`.
- [ ] Create `docs/stories/harness-DSH-M3/evidence/DH-S-19.md`, `DH-S-20.md`, `DH-S-21.md`, `DH-S-22.md` in the impl.md sec. 7.3 form used by `docs/stories/harness-DSH-M2/evidence/DH-S-12.md` (headings `StepsHeading`, `ManualChecksHeading`, `OwnerDefaultsHeading`, `ScenariosHeading` of `closure/record.go`), each starting `Closure status: open`, with exactly the rows `m3Obligations` owes, each reading `not built` / `not run`, the owner-default rows citing `m3-unconfirmed-defaults`, and the pasted `harness-gate entry` output with its commit SHA as the first entry evidence.
- [ ] Create `docs/stories/harness-DSH-M3/evidence/closure.md` with the `## Deliverables` table of the 33 M3 deliverables, each `not built` with the step that builds it as its reason (entry proves M2 closed, not that any M3 code is built; a row becomes `built` only in Stages 2.12, 3.14 and 4.15 after `close` accepts the stage that builds it, and `done` only per the done classes of tech-spec sec. 3.2), the five earlier deliverables this story finishes (STORAGE-7, HUMAN-1, BOOT-7, HUMAN-5, HOST-1), the five held-open rows (H-5, H-6, H-8, H-9, H-22) with their closing steps (23.13, 25.8, 41.10, 34.8, 43.2), and the declaration `M3 reached: no` naming every open step.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3

### Test Scenarios
- [ ] Scenario: Live records match the obligations -- Given the committed `docs/stories/harness-DSH-M3/evidence/` after this stage, When `harness-gate records --story harness:DSH-M3` runs, Then it reports no missing owed row and no shape problem, and every record reads `Closure status: open` [proof: golden; deps: committed live records are the input; the obligations compiled into the gate are the oracle]
- [ ] Scenario: Declaration shape valid while M3 is unattained -- Given the committed `closure.md` reading `M3 reached: no`, When `harness-gate records --story harness:DSH-M3` runs, Then it exits 0 with no declaration problem (the `no` line is valid shape, `DeclarationProblems` via `CheckRecords`); and when `harness-gate milestone --story harness:DSH-M3` runs, Then it exits 1 printing `harness-gate milestone: harness:DSH-M3 M3: REFUSED` followed by DH-S-22 and the three guarded scenarios as unmet blockers (runMilestone returns 1 for an unmet milestone; exit 0 only when reached) [proof: golden; deps: committed live record and index; both outputs compared with committed `testdata/closure/m3/unattained_{records,milestone}.golden`; state-relative]
- [ ] Scenario: Premature yes declaration refused -- Given the fixture tree `testdata/closure/m3/premature_yes/` whose `closure.md` reads `M3 reached: yes` while DH-S-22 is open, When `harness-gate records --story harness:DSH-M3 --root <tree>` runs, Then it exits 1 with exactly one declaration problem naming the `M3 reached: yes` line, and `harness-gate milestone --story harness:DSH-M3 --root <tree>` exits 1 (REFUSED) [proof: golden; deps: committed fixture tree; `expected.golden` is the oracle]
- [ ] Scenario: No live record before entry -- Given the fixture tree `testdata/entry/m3/m2_open/` with an added `docs/stories/harness-DSH-M3/evidence/DH-S-19.md`, When `harness-gate records --story harness:DSH-M3 --root <tree>` runs, Then it fails naming the record and the unmet M3 entry (records may not precede entry) [proof: golden; deps: committed fixture tree and golden]

## Stage 1.5: Chromium Driver and Preflight

### Implementation Steps
- [ ] Add `github.com/chromedp/chromedp` (pinned to the version chosen by `docs/harness/libs/playwright.md` DH-ADR-PLAYWRIGHT-1) to `src/harness/go.mod` with the comment `// test-only: DH-D-WEBAPP-6 keyless browser lane (C85)` (M3-C-11); `CGO_ENABLED=0 go build ./cmd/dsh` stays green.
- [ ] Create `src/harness/internal/testkit/browser` (C85), the only chromedp importer: `browser.New(ctx, profileDir)` starts headless Chromium with a fresh profile over the DevTools pipe and returns a handle that records console errors, `securitypolicyviolation` events and the request log for evidence.
- [ ] Add `browser.Preflight(ctx) (Info, error)`: resolves the binary from `DSH_BROWSER`, else the hosted runner's preinstalled Chrome; checks the version is at or above the pinned major; starts headless within 10s; returns `browser/unavailable`, `browser/too-old` or `browser/start-timeout`; a helper `browser.Require(t)` calls `t.Fatal` on any error and never `t.Skip` (M3-C-15).
- [ ] Add archtest rule 9 to `src/harness/internal/archtest` (architecture.md sec. 3.4): `github.com/chromedp/...` is imported only by `internal/testkit/browser`, and `go list -deps ./cmd/dsh` contains no chromedp path (M3-C-5).
- [ ] Add a stub browser binary under `internal/testkit/browser/testdata/stubbrowser` (prints a version, optionally hangs) built by `testkit/dshbin` for the preflight tests.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Missing browser fails, never skips -- Given a lookup function that finds no binary and `DSH_BROWSER` unset, When `browser.Require(t)` runs inside a recorded `testing.TB` fake, Then the fake records `Fatal` with `browser/unavailable` and no `Skip` call [proof: in-process; deps: none -- fake lookup and fake TB]
- [ ] Scenario: Version floor and start timeout -- Given the stub browser binary built by `testkit/dshbin` printing a major one below the pin, then one printing the pin but hanging on start, When `browser.Preflight` runs on each, Then it returns `browser/too-old` and then `browser/start-timeout` within 11s [proof: service:dsh-process; deps: ephemeral stub binary started as a child process on the gate host]
- [ ] Scenario: chromedp stays out of the product -- Given the repository tree, When the archtest rule 9 test loads packages and runs `go list -deps ./cmd/dsh`, Then only `internal/testkit/browser` imports chromedp and the product dependency list has no `chromedp` entry; a seeded fixture importing chromedp from `internal/ui` fails the rule (TC-10s) [proof: service:go-toolchain; deps: ephemeral, the `go` command on every lane]

# Phase 2: DH-S-19 Routes Access Event Stream and Conversation API

## Dependencies
- _none -- start phase_

## Stage 2.1: Access Rule Contract and Principal Rename

### Implementation Steps
- [ ] impl.md 19.2 / DH-D-API-3 (C59), part 1 -- principal migration (architecture.md sec. 4.2, M3-C-13): rename the existing principal constructor `access.Owner()` in `src/harness/internal/host/access/access.go` to `access.OwnerPrincipal()` and, in the same commit, update every caller: `host/auth/auth.go` (`a.create(..., access.Owner(), ...)`) and the fakes in `host/auth/auth_test.go`, `host/web/web_test.go`, `host/listen/listen_test.go`, `host/access/component_test.go`. `Principal{Kind, ID}`, `KindOwner`, `IsOwner()`, `Decide` and `Allows` keep their M2 shape.
- [ ] Add the rule types: `access.Rule` with constructors `Owner()`, `On(from ...From)`, `Admitted()`, `Public(class, reason)` (class is A18's `anonymous` or `callback`; an empty class or reason is a construction error) and `Rule.IsZero()`; `access.From` with `Session(param)`, `Workspace(param)`, `Opaque(param)`; `access.Resource` kinds `session`, `workspace`, `directory`, `interaction`, `grant`.
- [ ] Unit tests for the constructors and the zero rule (TC-03a); keep the M2 test packages of `host/{auth,listen,launch,assets,web,access}` green in the same CI run.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Owner rule and owner principal are distinct -- Given `access.Owner()` and `access.OwnerPrincipal()`, When the test inspects them, Then the first is a non-zero `Rule` and the second is a `Principal` with `IsOwner()` true and an empty `ID`; `var r access.Rule` reports `IsZero()` true (TC-03a) [proof: in-process; deps: none]
- [ ] Scenario: Public needs a class and a reason -- Given `access.Public("anonymous", "")` and `access.Public("", "sign-in link")`, When each is constructed, Then each returns a construction error naming the missing part; `access.Public("callback", "auth callback")` succeeds (TC-03a) [proof: in-process; deps: none]
- [ ] Scenario: M2 host groups still pass after the rename -- Given the migrated tree, When `go test ./internal/host/...` runs on both lanes, Then every M2 test package passes, including the listener tests that bind `127.0.0.1:0` (M3-C-13; TC-01s) [proof: service:loopback-http; deps: ephemeral loopback sockets opened by the M2 listener tests]

## Stage 2.2: Route Contract and Request Pipeline

### Implementation Steps
- [ ] Create the root contract package `src/harness/internal/ui` with only what the host needs before S20: `ui.SafeHTML` (no public string constructor), `ui.Req`, `ui.View[T]` and an unexported constructor seam that Stage 3.2 and Stage 4.1 fill; it imports no `host/*` package (architecture.md sec. 3.4 rule 6).
- [ ] impl.md 19.1 / DH-D-API-2 (C58): replace the interim `web.Route{Name, Method, Pattern, Effect, Params, Serve}` in `src/harness/internal/host/web/web.go` with `Route{Name, Method, Pattern, Access, Activation, Kind, Policy, Form, Limits, Handle}`; `Routes.Handle` rejects a zero `Access` (rule 4) and a method that contradicts `Kind` (`Page`/`List`/`Fragment`/`Download`/`Stream` are GET; `Action`/`Upload` are POST, PUT or DELETE); the atomic table swap, the group lifetime and `Streams(req)` stay as written.
- [ ] Add the closed `web.Response` set `View`, `NoContent`, `Go` (303 or `HX-Redirect`), `Problem`, `Bytes`, `Hijack` (unexported marker method) and `web.Problem{Status, Code, Detail, RequestID, RetryAfter}` rendered as a fragment into `#notices` for htmx, a page for navigation, `application/problem+json` for `Accept: application/json`; codes limited to tech-spec sec. 7.3.
- [ ] Add the pipeline: match -> forgery check (same origin plus `_token` equal to `Peer.FormToken()` for every `Action`/`Upload`; refusal `web/forgery`) -> access (Stage 2.3 decision; until then an owner-only stub) -> strict form decode against `Route.Form` (`web/bad-request`, 422) -> activation (`None`/`LiveOnly`/`MayResume`) -> `Handle`; limits `MaxFormBytes` 1 MiB (413) and `HandlerTimeout` 60s; `web.Config` defaults of architecture.md sec. 4.1.
- [ ] Make `host/web` the only header writer (rule 3): CSP from `ui.BasePolicy` with no nonce and no `unsafe-inline`, composed at table swap (island hashes join in Stage 3.4), `X-Content-Type-Options`, `Referrer-Policy`, COOP, CORP, `Permissions-Policy`; commit `host/web/testdata/csp.golden`.
- [ ] Migrate the M2 route registrants in `host/listen`, `host/launch`, `host/auth` (`/auth/`) and `host/assets` (`/assets/`) to the full `Route` without changing their patterns (architecture.md R-02), in the same commit as the contract change.
- [ ] Add archtest rules 3 and 4: no package outside `host/web` writes the six header names; a route literal without `Access` fails to register (DH-T-API-1, -2).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-access-rule-contract-and-principal-rename

### Test Scenarios
- [ ] Scenario: A route with no rule cannot register -- Given a route `test.noaccess` with a zero `Access` and a route `test.badmethod` of `Kind: Action` on `GET`, When `Routes.Handle` is called with each, Then each is rejected with an error naming the route and the table is unchanged (DH-S-19 exit evidence; TC-01a) [proof: in-process; deps: none -- routes built in memory, `httptest.NewRecorder`]
- [ ] Scenario: Forgery refused before access and handler -- Given an `Action` route whose handler counts calls, When a POST with no `_token` and then one with a token for another peer are driven through the pipeline, Then both answer 403 `web/forgery` as a Problem and the handler count stays 0 (TC-02a) [proof: in-process; deps: none -- recorder only]
- [ ] Scenario: Cross-origin form and oversize body on a socket -- Given the host on `127.0.0.1:0`, When a form POST carries `Origin: http://evil.example` and then a 2 MiB body with a valid token, Then the first answers 403 `web/forgery` and the second 413, each with a request id in the Problem (TC-02s) [proof: service:loopback-http; deps: ephemeral listener on loopback]
- [ ] Scenario: Header set and CSP pinned -- Given the route table after a swap with the M2 groups, When a page response is recorded, Then its headers equal `host/web/testdata/csp.golden` and the CSP has no `unsafe-inline` and no nonce (M3-C-3; TC-02g) [proof: golden; deps: committed `csp.golden`]
- [ ] Scenario: M2 groups answer after migration -- Given the migrated `/assets/` and `/auth/` routes on a loopback listener, When `GET /assets/<hash>-favicon.svg` and the sign-in callback are requested, Then they answer as in M2, and an in-flight handler is cancelled when its group unloads (DH-T-API-3; TC-01s) [proof: service:loopback-http; deps: ephemeral]
- [ ] Scenario: Only host/web writes security headers -- Given the repository tree, When archtest rule 3 runs, Then no package other than `internal/host/web` sets `Content-Security-Policy` or the five other header names; a seeded fixture that sets CSP from `internal/ui` fails (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader]

## Stage 2.3: Access Decisions Resolution and Filters

### Implementation Steps
- [ ] impl.md 19.2 / DH-D-API-3 (C59), part 2: resolve a rule's `From` to `Resource`s with resolvers over `session/query` (session exists and belongs to a workspace) and `storage/workspace` (`Registry.List`); `Opaque` params are readable only through `rq.Param`; an unresolvable resource answers 404 before any decision.
- [ ] Keep the owner-only decision as the only path: owner allowed with reason `access/owner`; any other principal denied `access/no-policy` (no policy registered in M3, architecture.md sec. 1.3); a denial renders 403 `access/denied`.
- [ ] Add `Filter(ctx, p, kind)` for list routes, `RegisterKind`, `RegisterPolicy` (surface only; nothing registered), `Invalidate(p)` raising `access.Changed`; the stream hub (Stage 2.5) re-checks open streams on `access.Changed`.
- [ ] Wire the decision into the C58 pipeline in place of the stub; tests DH-T-API-11, -12, -13 (TC-03a, TC-03s).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-route-contract-and-request-pipeline

### Test Scenarios
- [ ] Scenario: Non-owner denied with no policy -- Given a principal `{Kind: "share", ID: "p1"}` and a route with `On(Session("sid"))` resolved by a fake resolver, When the pipeline decides, Then it answers 403 `access/denied` with decision reason `access/no-policy`; the owner principal is allowed with `access/owner` (DH-T-API-11; TC-03a) [proof: in-process; deps: none -- fake resolvers]
- [ ] Scenario: Unknown session answers 404 before deciding -- Given a fake session resolver that knows `s1` only, When `GET /sessions/s2` is driven through the pipeline, Then it answers 404 and `Decide` is not called (DH-T-API-12; TC-03a) [proof: in-process; deps: none]
- [ ] Scenario: Filter over a stored session list -- Given a session store in `t.TempDir()` holding three sessions in two workspaces, When `Filter(ctx, OwnerPrincipal(), "session")` is applied to `query.List`, Then all three are returned for the owner and none for a non-owner principal (DH-T-API-13; TC-03s) [proof: service:sqlite-embedded; deps: ephemeral `modernc.org/sqlite` file via `testkit/temphome`]

## Stage 2.4: Agent StreamFrame Notice

### Implementation Steps
- [ ] Pulled-forward part of DH-D-AGENT-1 (C65; architecture.md R-03, Q `m3-streamframe-gap`): add `agent.StreamFrame{Session, Turn, Attempt, Kind(Start/Chunk/End), Seq, Text, Reasoning}` beside the notices in `src/harness/internal/agent/events.go`; the driver emits `Start`, one `Chunk` per provider delta and `End` per attempt, with `Seq` strictly increasing within an attempt.
- [ ] Never journal it: the notice goes to observers only; with no observer it is dropped without queueing; a retry starts a new `Attempt` with `Seq` reset to 0.
- [ ] Tests over the in-memory replay model of `internal/testkit/model`, plus one store-backed test that the journal holds no frame record.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Frames arrive in order per attempt -- Given a replay recording with one retried attempt of three deltas each, When an observer collects `agent.StreamFrame` notices, Then it sees `Start, Chunk x3, End` for attempt 1 and for attempt 2, with `Seq` 0..4 in each, and the settled message text equals attempt 2's chunks joined [proof: in-process; deps: none -- in-memory replay model and fake clock]
- [ ] Scenario: Frames are never journaled -- Given a session run on a store in `t.TempDir()` with an observer attached, When the turn settles and the log is read back, Then no stream-frame record exists and the assistant message is present once [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]

## Stage 2.5: Stream Hub Tabs and Interests

### Implementation Steps
- [ ] impl.md 19.3 / DH-D-API-4 (C60), part 1 in `src/harness/internal/host/stream`: `Source` gains `Access access.Rule`, `Open(sub) error` and the `Journal` class beside `State` and `Notice`; `Subscription{Replace(region, render), Notify(event)}` with one writer per region.
- [ ] Add `stream.Tab` (id minted into the page at first render, carried by the `X-Dsh-Tab` header or the `tab=` query; architecture.md I-6), `Interest{Topic, Key}` added only server side by `rq.Tab().Watch` and removed by `Unwatch`, cap `InterestsPerTab` 128, tab dropped `TabGrace` 2m after its last stream closed; an unknown tab id gets `reset` first.
- [ ] Add `stream.Connection` accounting: at most `StreamsPerPeer` 4 session and shell streams per peer on plain HTTP (unlimited under TLS); one more sends `park` to the longest-open stream and closes it; the attention stream counts but is never parked; a reconnect burst over 10 in 10s answers 429 with `Retry-After`.
- [ ] Add `stream.Renderer{Events(env, []Event) ui.SafeHTML; Live(env, sid, stream.LiveTail) ui.SafeHTML}`, `Hub.SetRenderer`, and a fallback placeholder when the renderer errors so the cursor never stalls; `stream.LiveTail` is built from C65 frames coalesced at `LiveMinInterval` 50ms, with `Baseline` and `Ended` (architecture.md sec. 4.3, I-7).
- [ ] Add archtest rule 6: the import graph of `host/stream` contains `internal/ui` and no other `internal/ui/` path, and `internal/ui` does not import `host/stream`.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-access-decisions-resolution-and-filters
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-agent-streamframe-notice

### Test Scenarios
- [ ] Scenario: Events once and in order with slot replacement -- Given a fake `Follower` yielding seq 1..5 where seq 3 replaces region `#main` twice, When the hub writes to an in-memory writer, Then the writer receives ids `s1:1`..`s1:5` once each in order and only the last `#main` replacement for seq 3 (DH-T-API-14, -15; TC-04a) [proof: in-process; deps: none -- fake follower, fake clock, in-memory writer]
- [ ] Scenario: Fifth stream parks the oldest -- Given one plain-HTTP peer with four open session streams and an attention stream, When a fifth session stream connects, Then the longest-open session stream receives a `park` event and closes, the attention stream stays open, and the parked count is 4 (DH-T-API-16; TC-04a) [proof: in-process; deps: none]
- [ ] Scenario: Renderer failure never stalls the cursor -- Given a renderer that errors for seq 2, When seq 1..3 are delivered, Then seq 2 is written as the fallback placeholder with id `s1:2` and seq 3 follows (DH-T-API-17; TC-04a) [proof: in-process; deps: none]
- [ ] Scenario: Interest cap and tab grace -- Given a tab with 128 interests and a fake clock, When a 129th `Watch` is called, and then the last stream closes and the clock advances 2m1s, Then the 129th is refused and the tab is dropped, so its next stream gets `reset` first (DH-T-API-18, -19; TC-04a) [proof: in-process; deps: none]
- [ ] Scenario: Stream imports only the root UI contract -- Given the tree, When archtest rule 6 runs, Then `internal/host/stream` imports `internal/ui` and no `internal/ui/<feature>` path; a seeded fixture importing `internal/ui/shell` fails (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader]

## Stage 2.6: Stream Resume Reset and Restart

### Implementation Steps
- [ ] impl.md 19.3 / DH-D-API-4 (C60), part 2: register `stream.events` (`GET /events?tab=`), `session.follow` (`GET /sessions/{sid}/live?after=&tab=`) and `stream.attention` (`GET /events/attention`) as `Kind: Stream` with the access rules of architecture.md sec. 5.3.
- [ ] Journal class over `session/query` `Service.Follow(ctx, sid, from)`: event id `<sid>:<seq>`; resume from `Last-Event-ID` or `after=`; more than `ReplayLimit` 2000 missed events, an unknown tab or a cursor beyond the log sends `reset` first. Tabs are memory only, so after a host restart the old tab id is unknown: its stream gets `reset` first, the page's live regions re-request themselves on a new tab (re-registering interests), and `session.follow` with `after=<cursor>` then resumes losslessly from the store (architecture.md F5 step 3).
- [ ] Liveness: heartbeat every 15s, `WriteTimeout` 10s closes a stuck writer, `MaxAge` 30m closes for a clean reconnect; headers `Cache-Control: no-store` and `X-Accel-Buffering: no` (architecture.md R-05); `#stream-cursor` is the cursor the page carries.
- [ ] Add the new stream config keys to the `host.stream` entry already in `boot/profile/bundles/web.yml`; regenerate `boot/profile/testdata/composed.golden` in this step only and review the diff.
- [ ] Tests DH-T-API-20, -21 on loopback with a real store (TC-04s).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-hub-tabs-and-interests

### Test Scenarios
- [ ] Scenario: Resume by Last-Event-ID misses nothing and repeats nothing -- Given a host on `127.0.0.1:0` over a store in `t.TempDir()` with a session at seq 10, When an SSE client reads to `s1:6`, the connection drops, the session appends seq 11..14, and the client reconnects with `Last-Event-ID: s1:6`, Then it receives seq 7..14 exactly once each in order (DH-T-API-20; TC-04s) [proof: service:loopback-http; deps: ephemeral loopback listener plus service:sqlite-embedded store via `testkit/temphome`]
- [ ] Scenario: Resume after a host restart -- Given the same store and a client cursor `s1:12`, When the in-test host is stopped, a new host starts on the same home and the client reconnects with `after=12`, Then the stream for the old tab `T1` (`/events?tab=T1`) receives `reset` as its first event; after the client registers its interests on a new tab `T2`, `GET /sessions/s1/live?after=12&tab=T2` receives seq 13 onward exactly once each in order; with `after=0` against 2500 events it receives `reset` first (DH-T-API-21; TC-04s) [proof: service:sqlite-embedded; deps: ephemeral store file reopened across two in-test hosts on service:loopback-http]
- [ ] Scenario: Burst answers 429 with Retry-After -- Given one peer on loopback, When it opens and closes `/events` 11 times within 10s, Then the 11th answers 429 with a `Retry-After` header and a Problem body (TC-04s) [proof: service:loopback-http; deps: ephemeral]
- [ ] Scenario: Composed web profile pins the stream entry -- Given the updated `web.yml`, When the profile composition test runs, Then its output equals the regenerated `boot/profile/testdata/composed.golden` (TC-14g) [proof: golden; deps: committed `composed.golden`]

## Stage 2.7: Conversation Commands

### Implementation Steps
- [ ] impl.md 19.4 / DH-D-API-5 (C61) in new `src/harness/internal/host/conversation`: `Commands{Create, Prompt, Continue, Fork}` over `agent.Inbox.Send`, `session/store`, `session/query`, `boot/agentpreset` and the session title service of step 16.9.
- [ ] Persist the `continuation` fold `{Session, Workspace, Preset, Model, LastSeq, Blank, Lease}`: `Create` reuses a blank session of the same workspace under its lease instead of creating a second one; `Prompt` on a closed session resumes it first (`MayResume`).
- [ ] Idempotence: the request id is the message id; a repeat returns the first `Receipt` with `Duplicate: true` (`agent/duplicate-message`), concurrently, after the claim and after a store reopen.
- [ ] Map the six continuation failure codes confirmed by `m3-unconfirmed-defaults` (impl.md sec. 9.1; M3-C-10) to Problems; history paging `PageMinMessages` 50, `PageMinTurns` 2, `PageMaxMessages` 500.
- [ ] Held open (H-5, H-6): `session.model` accepts only the one provider's models the M2 routes offer; the `skill` completion kind answers an empty list; both are drawn "not available yet" (tech-spec sec. 4.6).
- [ ] Mount `host.conversation` in `web.yml`; regenerate `composed.golden` in this step.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-access-decisions-resolution-and-filters

### Test Scenarios
- [ ] Scenario: Concurrent duplicate prompts give one message -- Given a session on a store in `t.TempDir()` and replay recordings from `embed.FS`, When two goroutines call `Prompt` with the same request id, Then the log holds one user message, both receipts carry the same `Seq`, and exactly one reads `Duplicate: true` (DH-T-API-5; TC-05s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: Duplicate after store reopen -- Given a prompt accepted with request id `r1`, When the store is closed and reopened and `Prompt(r1)` is repeated, Then the first receipt is returned and no second message is appended (DH-T-API-7; TC-05s) [proof: service:sqlite-embedded; deps: ephemeral store file reopened in-test]
- [ ] Scenario: Blank session reused under lease -- Given a workspace with one blank session holding the lease, When `Create` runs twice for that workspace, Then both return the blank session's id and the store holds one session (DH-T-API-25; TC-05s) [proof: service:sqlite-embedded; deps: ephemeral]
- [ ] Scenario: Fork and continue -- Given a session with two completed turns, When `Fork(sid, at=last completed)` and then `Continue(child)` run, Then the child's log starts with the parent's events up to that seq and its `continuation` fold names the parent's preset and model (DH-T-API-26; TC-05s) [proof: service:sqlite-embedded; deps: ephemeral]
- [ ] Scenario: Failure codes map to Problems -- Given each of the six confirmed continuation failure codes as a fake command error, When the mapper runs, Then each yields its documented status and code with an en and a zh detail key (M3-C-10) [proof: in-process; deps: none]

## Stage 2.8: Session Routes

### Implementation Steps
- [ ] C62 in new `src/harness/internal/host/routes/sessions`: register `home` (`GET /`), `session.list`, `session.create`, `session.open`, `session.history`, `session.prompt`, `session.cancel`, `session.queue` (`PUT`/`DELETE /sessions/{sid}/inbox/{mid}`), `session.rename`, `session.model`, `session.fork`, `session.delete`, `session.upload`, `session.attachment`, `session.complete` exactly as architecture.md sec. 5.3 (pattern, kind, access, activation); `session.follow` stays with Stage 2.6.
- [ ] M3-C-1 guard: until Stage 4.1 merges, `home`, `session.open` and `session.history` render through a placeholder `ui.View` that draws only event kind, seq and time, never model or tool text; a test asserts the placeholder's data type has no body field.
- [ ] Commit `host/routes/sessions/testdata/routes.golden`: name, method, pattern, kind, access and activation of every route this package registers.
- [ ] Author DH-E-API-5 (runs at DH-S-48) under `internal/testkit/scenarios` with `//go:build scenario`; it compiles and is listed under `DH-S-48` in the index (tech-spec sec. 4.5); it is not run.
- [ ] Mount `host.routes.sessions` in `web.yml`; regenerate `composed.golden` in this step.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-conversation-commands
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-resume-reset-and-restart

### Test Scenarios
- [ ] Scenario: Session route table pinned -- Given the registered package, When the table is listed, Then it equals `routes.golden`, every `Action` route requires the forgery check, and `session.prompt`, `session.queue`, `session.rename`, `session.model` read `MayResume` (M3-C-2) [proof: golden; deps: committed `routes.golden`]
- [ ] Scenario: Prompt over HTTP is idempotent -- Given the host on loopback with a store in `t.TempDir()`, a signed-in cookie and a form token, When `POST /sessions/{sid}/prompt` is sent twice with the same request id, Then both answer the same receipt and the log holds one user message (TC-05s) [proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store]
- [ ] Scenario: No model text before safe rendering -- Given a session whose assistant message contains `<script>alert(1)</script>`, When `GET /sessions/{sid}` is recorded with the placeholder view, Then the body contains no part of the message text (M3-C-1) [proof: in-process; deps: none -- fake query service and recorder]
- [ ] Scenario: Skill completions held open -- Given `GET /sessions/{sid}/completions/skill?q=a`, When it is recorded, Then it answers an empty list fragment with the "not available yet" key, while `completions/file` answers candidates from a fake file source (H-6) [proof: in-process; deps: none]

## Stage 2.9: Host Directory Browser

### Implementation Steps
- [ ] impl.md 19.5 / DH-D-HOST-8 (C63): new `src/harness/internal/host/dirbrowse` with the `Browser` contract (`List(ctx, path, Window)`, `Create(ctx, parent, name)`, `Roots()`), `Window` (bounded; directories sorted case-folded) and typed errors (`dirbrowse/outside-roots`, `dirbrowse/not-found`, `dirbrowse/exists`, `dirbrowse/denied`).
- [ ] New `dirbrowse/local` over the OS filesystem: configured roots (home and the workspace roots); `..` and symlink escape refused after `filepath.EvalSymlinks`; `Create` refuses an existing name and a name containing a separator.
- [ ] Mount `dirbrowse.local` in `web.yml` (the entry its header comment names); regenerate `composed.golden` in this step.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Window is bounded and sorted -- Given an `fstest.MapFS` with 300 entries mixing files and directories, When `List` asks for a window of 100 from offset 50, Then it returns 100 directory entries in case-folded order and a `More` marker (TC-06a) [proof: in-process; deps: none -- `fstest.MapFS`]
- [ ] Scenario: Symlink and dot-dot escape refused -- Given a root `t.TempDir()/root` containing a symlink to `t.TempDir()/outside`, When `List` is called on the symlink and on `root/../outside`, Then both return `dirbrowse/outside-roots`, and `Create(root, "new")` makes the directory on disk (TC-06s) [proof: service:tempfs; deps: ephemeral `t.TempDir()` with created directories and symlinks]

## Stage 2.10: Workspace Archive and Interaction Routes

### Implementation Steps
- [ ] impl.md 19.6 / DH-D-API-6 (P1, pulled forward; C64) in new `src/harness/internal/host/routes/workspaces`: `workspace.list`, `workspace.add`, `workspace.default`, `workspace.title`, `workspace.remove`, `workspace.order`, `workspace.sessions-order` over `storage/workspace` `Registry`; `workspace.Changed` re-renders the `shell` source.
- [ ] Session archive and pin: `POST /sessions/{sid}/archive` answers 409 listing running work, and with `stop=1` stops it first and then archives; `DELETE /sessions/{sid}/archive` unarchives; `PUT`/`DELETE /sessions/{sid}/pin`.
- [ ] `directory.browse` (`GET /directories?path=`) and `directory.create` (`POST /directories`) over `dirbrowse.Browser` (Stage 2.9).
- [ ] `interaction.answer` (`POST /interactions/{iid}`) to `human.Registry.Answer` (a settled item answers 409); `grant.list` and `grant.revoke` over `human/approval` `Grants.List` and `Revoke`.
- [ ] Add archtest rule 7 (`routes/sessions` and `routes/workspaces` do not import each other); commit `host/routes/workspaces/testdata/routes.golden`; mount the entry in `web.yml` and regenerate `composed.golden` in this step.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-host-directory-browser
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-access-decisions-resolution-and-filters

### Test Scenarios
- [ ] Scenario: Archive with running work -- Given a host on loopback over a store in `t.TempDir()` with a session whose replay turn is running, When `POST /sessions/{sid}/archive` is sent, Then it answers 409 listing the running turn; with `stop=1` the turn ends `cancelled` and the session reads archived; `DELETE` unarchives it (TC-13s) [proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store]
- [ ] Scenario: Settled interaction answers 409 -- Given a fake `human.Registry` whose item `i1` is already answered, When `POST /interactions/i1` is driven with a valid token, Then it answers 409 and `Answer` is not called again (TC-13a) [proof: in-process; deps: none -- fake registry]
- [ ] Scenario: Grant revoke over the store -- Given a live session with one directory grant persisted in `t.TempDir()`, When `DELETE /sessions/{sid}/grants/{gid}` is sent and `GET /sessions/{sid}/grants` follows, Then the list is empty and the grant's `Ended` and `Reason` are recorded (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store plus service:loopback-http]
- [ ] Scenario: Route packages stay independent -- Given the tree, When archtest rule 7 runs, Then neither route package imports the other, and the registered table equals the committed `routes.golden` (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader; the committed golden is the table oracle]

## Stage 2.11: Guarded Shared Machine State Scenario

### Implementation Steps
- [ ] impl.md 19.7: retarget the DH-E-STORAGE-1 scenario in `internal/testkit/scenarios` (`//go:build scenario`, extending `storage_workspace_scenario_test.go`) to drive the C64 HTTP routes: web host A adds a workspace with `POST /workspaces`; command-line run B (`dsh headless` via `testkit/launcher`) starts a session in it; A archives B's session (409 while running, then `stop=1`) and unarchives it; both processes list the registry.
- [ ] Run it as the guarded batch on the WSL lane: `harness-gate guarded --story harness:DSH-M3 --stage DH-S-19 --lane wsl --evidence docs/stories/harness-DSH-M3/evidence/runs/DH-S-19-guarded-<sha7>.txt` -- a new raw gate-run artifact that `Config.RunEvidence` writes in full, never the Markdown livedoc (the `--story` flag of Stage 1.2), which checks the M3 entry first, then the M2 signed-in preflight (`llm/manual_signedin_test.go`), then runs the scenario on a disposable ext4 home (M3-C-8).
- [ ] Commit the run artifact, then insert the `row:` line it printed into the `## Scenarios` table of `evidence/DH-S-19.md` (opened by Stage 1.4) by a targeted edit that leaves every other row unchanged, with the artifact path in the Artifacts column: the DH-E-STORAGE-1 row with `evidence: real-model`, commit, result, the scratch home listed before and after, both processes' views of the workspace registry (exit evidence); update the STORAGE-1 and STORAGE-7 rows of `closure.md` from the result.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-live-evidence-records-opened-at-entry
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes

### Test Scenarios
- [ ] Scenario: Web host and command line share machine state -- Given a Linux scratch home under WSL and the signed-in Claude Code route, When host A adds workspace `w1`, B starts a real-model session in it, and A archives with `stop=1` and then unarchives, Then B's turn ends `cancelled`, both A's `GET /workspaces` and B's registry listing show `w1` with the session unarchived, and the home after cleanup is empty (DH-E-STORAGE-1; TC-07b) [proof: service:linux-scratch-home; deps: provided WSL lane home with its preflight, plus service:model-route-claude-code through the M2 signed-in preflight; a replay run never counts]
- [ ] Scenario: Guarded batch refuses to start before entry -- Given the committed records-only fixture tree `testdata/entry/m3/m2_open/` and `run := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-19", lane: guarded.WSL}`, When the test takes `gs := run.gates(&Config{Root: tree})` and runs `gs[0].Run(ctx, &buf)`, Then `gs[0].Name` is `entry` (so `RunEvidence`, which stops at the first failing gate, never reaches `require`, `inputs`, `build` or `scenarios`), the call returns a non-nil error naming DH-S-17 and `M2 reached`, and `buf` equals `tools/harness-gate/testdata/guarded/m3_refused.golden`; the same call over `testdata/entry/m3/ok/` returns nil -- the refusal is the entry check, not a configuration failure (`NewConfig` is never called) [proof: golden; deps: committed fixture trees are the input, committed golden is the oracle]

## Stage 2.12: DH-S-19 Manual Checks and Stage Record

### Implementation Steps
- [ ] Before any record work, run `harness-gate entry --story harness:DSH-M3` and paste its output into `evidence/DH-S-19.md` (opened by Stage 1.4); stop if it fails (M3-DEC-1). This stage starts only after the guarded batch of Stage 2.11 has written its DH-E-STORAGE-1 row, because `closure.Ready` counts the indexed guarded scenario and M3-DOD-2 requires 19.7.
- [ ] Manual check 1 (TC-26m, impl.md DH-S-19 "Manual checks"): on a lane machine run `browser.Preflight` with `DSH_BROWSER`, then with `curl` and a valid cookie open `/sessions/{sid}/live`, drop the connection, reconnect with the last event id, and record that no event id is missing or repeated; repeat in Chromium; record `manual` with both event id lists.
- [ ] Manual check 2 (TC-26m): send a state-changing request without `_token` and one with a foreign `Origin`; record both `web/forgery` refusals as `manual`.
- [ ] Fill `evidence/DH-S-19.md` for steps 19.1..19.7: merge commit SHAs (19.7: the scenario commit and the Stage 2.11 run), local test names, coverage of every touched package at or above 85% (QG), the registration test proving that a handler with no rule cannot register (exit evidence), and the owner-defaults row citing `m3-unconfirmed-defaults` (M3-DOD-5).
- [ ] When `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built` exits 0 (it requires the `passed` real-model DH-E-STORAGE-1 row), edit the record's status line to `Closure status: closed at <sha>` (the commit `ready` ran on) in a commit of its own, then run `harness-gate close --story harness:DSH-M3 --stage DH-S-19 --built`, which re-reads the committed record and refuses `not-yet-closed` while the line still reads open; if close refuses, revert the line to `Closure status: open` and fix the blocker. Only after close exits 0, set the DH-S-19 rows of `evidence/closure.md` to `built` with their reason and tick the impl.md pointer lines 19.1..19.7 only (DC-2 `impl-md-pointer-lines-only`).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-live-evidence-records-opened-at-entry
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-guarded-shared-machine-state-scenario

### Test Scenarios
- [ ] Scenario: Close refuses a record still open -- Given the fixture tree `testdata/closure/m3/ready_open/`, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built --root <tree>` and then `harness-gate close` with the same flags run, Then ready exits 0 and close exits non-zero with `not-yet-closed`; after the fixture's status line reads `Closure status: closed at <sha>` close exits 0 [proof: golden; deps: committed fixture tree and `expected.golden`]
- [ ] Scenario: Reconnect walk recorded -- Given `browser.Preflight` passed on the lane machine and a signed-in `dsh web` on a scratch home, When the operator performs manual check 1, Then `evidence/DH-S-19.md` holds a `manual` row with the event ids before and after the cut, contiguous and without repeats (TC-26m) [proof: service:chromium; deps: provided, lane machine Chrome for Testing via `DSH_BROWSER`; preflight fails the run when absent]
- [ ] Scenario: Forgery walk recorded -- Given the same host, When manual check 2 runs, Then the record holds two rows each showing status 403 and code `web/forgery` (TC-26m) [proof: service:chromium; deps: provided, as above]
- [ ] Scenario: Built check over the live record -- Given the committed `evidence/DH-S-19.md` and index, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built` runs, Then it exits 0 if and only if steps 19.1..19.7 each carry a commit SHA, DH-E-STORAGE-1 reads `passed` with real-model evidence, coverage and manual checks are recorded, the owner-defaults row cites `m3-unconfirmed-defaults` and the M3 entry passes; otherwise it names each blocker [proof: golden; deps: committed live record and index are input and oracle; state-relative]

# Phase 3: DH-S-20 UI Shell and Design System

## Dependencies
- _none -- start phase_

## Stage 3.1: Message Catalogue in English and Chinese

### Implementation Steps
- [ ] impl.md 20.1 / DH-D-UICORE-7 (C66): new `src/harness/internal/ui/msg` with a typed key per string, an `en` and a `zh` catalogue compiled in through `embed.FS`, `T(req, key, args)` choosing the language per request from `ui.Req.Lang` (cookie preference, then `Accept-Language`, then `en`).
- [ ] Move the Problem detail keys of Stages 2.2..2.10 and the continuation failure codes into the catalogue; a missing `zh` entry fails the catalogue test (M3-C-12).
- [ ] Wire `ui.Req` resolution on the host in the C58 pipeline (DH-ADR-GOUISTACK-8): `Lang`, `Dir`, `Zone`, `Theme`, `Principal`, `Tab`, `Platform`, `Partial` (from `HX-Request`).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-route-contract-and-request-pipeline
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-access-decisions-resolution-and-filters
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-resume-reset-and-restart

### Test Scenarios
- [ ] Scenario: Every key has both languages -- Given the compiled catalogue, When the completeness test enumerates the typed keys, Then each has a non-empty `en` and `zh` value and no catalogue entry is orphaned (DH-T-UICORE; TC-08a) [proof: in-process; deps: none -- `embed.FS`]
- [ ] Scenario: Language chosen per request -- Given requests with `Accept-Language: zh-CN`, with a `lang=en` preference cookie and with neither, When `ui.Req` is resolved, Then `Lang` reads `zh`, `en` and `en`, and a Problem for `web/forgery` renders its detail in that language (TC-08a) [proof: in-process; deps: none -- recorder only]

## Stage 3.2: UI Root Contract and Page Shell

### Implementation Steps
- [ ] impl.md 20.2 / DH-D-UICORE-1 (C67): complete `src/harness/internal/ui`: the `View[T]` registry (registered once, name unique), buffered `Render` that writes nothing on error, `SafeHTML` built only by registered views and the sanitizer seam (`FromSanitizer`, filled by Stage 4.1); archtest rule 2 (no `html/template.HTML` conversion outside `ui`).
- [ ] Extend `src/harness/internal/ui/shell/shell.go`: `Env`, `Page{Title, Main, Session, Cursor}`, `Render`, phases, keyed scope, the layout with landmarks `#notices #nav #header #main #aside #dialogs #announce #ui-state #ui-keys`, the `#ui-state` epoch, `hx-headers` on `<body>` carrying `X-Dsh-Tab`; the existing `Region`, `Contribution`, `Declare`, `Contribute`, `Epoch` mechanics are kept.
- [ ] Every page is one complete document that works without script (M3-C-4): the S19 page routes (`home`, `session.open`) render through `shell.Render`; the `HX-Request` variant returns only `#main`.
- [ ] Commit the shell goldens (no-script page, partial variant) in en and zh under `ui/shell/testdata` (DH-T-UICORE-8..-13).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-message-catalogue-in-english-and-chinese

### Test Scenarios
- [ ] Scenario: Render writes nothing on error -- Given a view whose template fails halfway, When `ui.Render` writes to a recorder, Then the recorder body is empty and a Problem `web/internal` is returned instead (DH-T-UICORE-1..-7; TC-08a) [proof: in-process; deps: none]
- [ ] Scenario: No-script page is one complete document -- Given `GET /` for the owner in `en` and in `zh`, When the page is rendered, Then each equals its committed golden, contains every landmark once, has no inline script and carries `X-Dsh-Tab` in `hx-headers` (TC-08g) [proof: golden; deps: committed `ui/shell/testdata/*.golden`]
- [ ] Scenario: SafeHTML cannot be forged -- Given the tree, When archtest rule 2 runs, Then no package outside `internal/ui` converts a string to `SafeHTML` or `template.HTML`; a seeded fixture doing so in `internal/ui/nav` fails (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader]

## Stage 3.3: Asset Tree Stream Script and Connection State

### Implementation Steps
- [ ] impl.md 20.3 / DH-D-UICORE-3 (C68): new `src/harness/internal/ui/assets` holding the embedded tree served by `host/assets` under `/assets/<hash>-<name>`: htmx 2.0.11 vendored with eval disabled, and a manifest row per file (`Path`, `Hash`, `Bytes`, `Source`, `Version`, `Licence`); no `package.json`, no generated JS (rule 8, NG-M3-1).
- [ ] Write the stream script on `EventSource`: the eight connection states shown in `#ui-state` (connecting, live, reconnecting, stalled, parked, reset, offline, stopped), resume with the last event id; reconnects use growing delays (doubling from 1 s, capped at 30 s) and after `web.Config.ReconnectGiveUp` = 8 consecutive failed attempts (value rendered into the shell as `data-reconnect-give-up`) the state becomes `stalled`: the page shows "not live, reload" with a "try again" button and issues no further stream request by itself; each "try again" makes exactly one attempt, and a successful one resumes from the cursor and returns to `live` (architecture.md F5); `park` handling (stays parked until focus), `reset` reloads `#main`, `Retry-After` honoured; unsent composer text is never lost across a reconnect.
- [ ] Wire the shell source: a change of `Epoch` re-renders regions through the stream (`shell` event).
- [ ] Compute the reconnect schedule in Go, not in script: `assets.ReconnectPlan(giveUp int) []time.Duration` (doubling from 1 s, capped at 30 s, `giveUp` entries), rendered by the shell into `data-reconnect-delays` and `data-reconnect-give-up`; the stream script only reads those attributes (no JS test toolchain, NG-M3-1). A test-build-only `DSH_TEST_RECONNECT_SCALE` multiplies the delays for browser scenarios; release builds ignore it.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-hub-tabs-and-interests
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight

### Test Scenarios
- [ ] Scenario: Manifest covers the tree -- Given the embedded asset tree, When the manifest test walks it, Then every file has exactly one manifest row with matching hash and size and a licence, and htmx's row reads version `2.0.11` (TC-14a) [proof: in-process; deps: none -- `embed.FS`]
- [ ] Scenario: Reconnect gives up after the limit -- Given `web.Config.ReconnectGiveUp` = 8, When `assets.ReconnectPlan(8)` is computed and the shell is rendered, Then the plan is exactly 8 delays 1 s, 2 s, 4 s, 8 s, 16 s, 30 s, 30 s, 30 s, the shell's `data-reconnect-delays` attribute lists them in that order, and `data-reconnect-give-up` reads `8` (F5) [proof: in-process; deps: none]
- [ ] Scenario: Exhausted retries reach stalled in a browser -- Given the shell page and the Stage 2.5 `host/stream` hub served by an in-test `httptest` server behind `testkit/faultserver` configured to end every stream at once, `ReconnectGiveUp` 8 and the delay plan scaled by the test-build flag `DSH_TEST_RECONNECT_SCALE=0.01`, When Chromium loads a session page and the driver counts stream requests at the fault server, Then exactly 1 + 8 stream requests are made, `#ui-state` reads `stalled` with "not live, reload", no further request arrives in the next 5 s; one "try again" makes exactly one request (still `stalled`); after the fault is removed the next "try again" returns `#ui-state` to `live` with no gap in event ids (F5; DH-E-UICORE-2 step 7) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`, preflight first; fault server is ephemeral in-test]
- [ ] Scenario: Connection states rendered without script -- Given the shell page for each of the eight `#ui-state` values (including `stalled` with its "try again" button), When it is rendered, Then each equals its committed golden with the state label in en and zh (TC-08g) [proof: golden; deps: committed `ui/assets/testdata/state-*.golden`]

## Stage 3.4: Islands and Import Map

### Implementation Steps
- [ ] impl.md 20.4 / DH-D-UICORE-4 (C68): `shell.Island{Tag, Module, Stylesheet, Policy, Fallback}`; the island loader defines custom elements lazily (`IntersectionObserver`) and imports ES modules only when shown.
- [ ] F-5 as confirmed by `m3-unconfirmed-defaults`: each island module's hash enters the import map and the CSP from the same source at table swap (M3-C-3); regenerate `host/web/testdata/csp.golden` in this step and review the diff.
- [ ] Every island has a server-rendered fallback, so the page works without it (M3-C-4).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-asset-tree-stream-script-and-connection-state

### Test Scenarios
- [ ] Scenario: Import map and CSP agree -- Given two registered islands, When the table is swapped, Then the import map lists both modules with `sha384` integrity, the CSP `script-src` contains exactly those hashes plus the stream script's and htmx's, and the header equals the regenerated `csp.golden` (TC-02g) [proof: golden; deps: committed `csp.golden`]
- [ ] Scenario: Island unload removes its hash -- Given an island registered by a feature group, When the group unloads, Then the next swap's import map and CSP no longer contain its hash and its fallback is not rendered (TC-08a) [proof: in-process; deps: none]

## Stage 3.5: Component Inventory

### Implementation Steps
- [ ] impl.md 20.5 / DH-D-HOST-10 (P1, pulled forward; held open H-9; C69): new `src/harness/internal/host/inventory` listing the composed components, routes, regions, sources and islands (`inventory.Entry{Component, Kind, Name, Bundle}`) and publishing `inventory.Changed` on every swap.
- [ ] Compiled-in components only; plugin rows read "not available yet" until EXT-4 (step 34.8).
- [ ] Mount `host.inventory` in `web.yml`; regenerate `composed.golden` in this step.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell

### Test Scenarios
- [ ] Scenario: Inventory follows composition -- Given an in-memory composition with three components, When one unloads, Then `inventory.Changed` fires once and the listing loses exactly that component's routes, regions and sources (TC-14a) [proof: in-process; deps: none]
- [ ] Scenario: Plugin rows held open -- Given the inventory page fragment, When it is rendered, Then the plugin section reads the "not available yet" key in en and zh and lists no row (H-9) [proof: golden; deps: committed `host/inventory/testdata/plugins.golden`]

## Stage 3.6: Contribution Points

### Implementation Steps
- [ ] impl.md 20.6 / DH-D-UICORE-2 (C67): `shell.Contribution{Region, ID, Key, Phase, Order, Priority, Match, Render}`; one writer per region kind `One` (rule 5); contributions removed with the owner's effects and `Epoch` bumped so open pages re-render through the `shell` source.
- [ ] Inventory and contributions agree: every contribution appears in C69's listing under its component.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-component-inventory

### Test Scenarios
- [ ] Scenario: Second writer for a One region fails at load -- Given region `#header` of kind `One` owned by `ui.shell`, When a feature contributes to it, Then the load fails naming the region and the owner (DH-T-UICORE; TC-08a) [proof: in-process; deps: none]
- [ ] Scenario: A feature's UI leaves with it -- Given a feature contributing a `#nav` item, When the feature unloads, Then `Epoch` increments, the next shell render lacks the item, and a subscribed in-memory stream receives one `shell` replacement for `#nav` (TC-08a) [proof: in-process; deps: none -- fake hub writer]

## Stage 3.7: Stored UI Preferences

### Implementation Steps
- [ ] impl.md 20.7 / DH-D-UICORE-5 (P1, pulled forward; C70): new `src/harness/internal/ui/prefs` with `Store` per principal on `storage.db` and typed `Pref[T]{Name, Default}` for collapsed panels, pane sizes, scroll positions, appearance, density and keymap; unsent text uses the composer draft (Stage 4.2).
- [ ] A change re-renders through the `shell` source; an unknown or ill-typed stored value falls back to the default and is logged.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-contribution-points

### Test Scenarios
- [ ] Scenario: Preferences survive a restart -- Given a store in `t.TempDir()`, When `pane.nav.width` is set to 280 and the store is closed and reopened, Then it reads 280; a stored string for an int pref reads the default (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: Typed handles reject wrong types -- Given `Pref[bool]` named `nav.collapsed`, When it is decoded from a form value `"yes"`, Then it returns a validation error and the stored value is unchanged (TC-09a) [proof: in-process; deps: none -- in-memory store]

## Stage 3.8: Keyboard Commands and Keymap

### Implementation Steps
- [ ] impl.md 20.8 / DH-D-UICORE-6 (P1, pulled forward; C71): new `src/harness/internal/ui/keys` with `Registry`, `Command{ID, Label, Default, Scope}`, a per-principal keymap stored through `Pref[T]`, conflict detection, and `#ui-keys` JSON emitted into the shell for the stream script.
- [ ] Rebinding a shortcut is a form action; a conflicting chord is refused with its owner command named.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-stored-ui-preferences

### Test Scenarios
- [ ] Scenario: Conflicting chord refused -- Given commands `nav.focus` on `Ctrl+K` and `composer.send` on `Ctrl+Enter`, When `composer.send` is rebound to `Ctrl+K` in the same scope, Then it is refused naming `nav.focus`; in a different scope it is accepted (TC-09a) [proof: in-process; deps: none]
- [ ] Scenario: Keymap JSON pinned -- Given the default registry, When the shell renders `#ui-keys`, Then the JSON equals `ui/keys/testdata/keys.golden` (TC-08g) [proof: golden; deps: committed `keys.golden`]

## Stage 3.9: Typed Partial Library

### Implementation Steps
- [ ] impl.md 20.9 / DH-D-UIKIT-1 (C72): new `src/harness/internal/ui/kit` with typed controls `Text`, `Action`, `Button`, `Field`, `List`, `Data`, `Notice`, `Badge` and their `Validate` (accessible name required, label keys in the catalogue, ids unique per page).
- [ ] The accessibility lint: every interactive partial has a name, a role and a focusable element; tests DH-T-UIKIT-2..-11 (TC-09a).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell

### Test Scenarios
- [ ] Scenario: Button without a name fails validation -- Given `kit.Button{Action: "session.cancel"}` with no label key, When it is validated, Then it returns an error naming the missing accessible name; with a label it renders a `<button>` with `name` and form token (TC-09a) [proof: in-process; deps: none]
- [ ] Scenario: Data renders escaped text only -- Given `kit.Data{Value: "<b>x</b>"}`, When it is rendered, Then the output contains `&lt;b&gt;x&lt;/b&gt;` and no element (TC-09a) [proof: in-process; deps: none]

## Stage 3.10: Stylesheet Tokens and Appearance

### Implementation Steps
- [ ] impl.md 20.10 / DH-D-UIKIT-2 (C73): new `src/harness/internal/ui/theme` and one stylesheet in `ui/assets` with cascade layers `reset, tokens, base, kit, feature, user`, colour, space and type scales as tokens, light and dark through `light-dark()`.
- [ ] impl.md 20.11 / DH-D-UIKIT-3 (P1, pulled forward; held open H-22): `theme.Appearance` (`light`, `dark`, `system`), text size and font stored through `Pref[T]`; set from the header menu and the gallery only, the General settings section waits for step 43.2.
- [ ] Commit the stylesheet golden and its manifest row; regenerate the asset manifest golden in this step.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-asset-tree-stream-script-and-connection-state
- phase-dh-s-20-ui-shell-and-design-system/stage-stored-ui-preferences

### Test Scenarios
- [ ] Scenario: Layers and tokens pinned -- Given the embedded stylesheet, When the layer test parses it, Then it declares exactly the six layers in order, every colour in `kit` comes from a token, and the file equals `ui/theme/testdata/style.golden` (TC-08g) [proof: golden; deps: committed `style.golden`]
- [ ] Scenario: Appearance preference applied -- Given a principal with `appearance=dark`, When the shell renders, Then `<html>` carries `data-appearance="dark"` and `color-scheme: dark`; with `system` it carries `light dark` (TC-09a) [proof: in-process; deps: none -- in-memory prefs]

## Stage 3.11: Keyboard Widgets and Region Layout

### Implementation Steps
- [ ] impl.md 20.12 / DH-D-UIKIT-4 (C72): new `ui/frame`, `ui/menu`, `ui/keyhelp` with dialogs (focus trapped, `Esc` closes, focus returns), menus and tabs (arrow keys, `Home`/`End`), tooltips and pick lists, each working from the keyboard and degrading to links and forms without script.
- [ ] impl.md 20.13 / DH-D-UIKIT-5 (C72): new `ui/dock` with the region layout and `Intent.Apply` (collapse, resize, swap) under the ui-kit.md layout rule: nav 264-420 px (default 280, 56 px rail when collapsed), aside opening at 45% of the frame (at least 300 px, at most 70%) and closing before `#main` would fall under 400 px; below 768 px nav becomes a modal drawer and an open aside replaces `#main` instead of squeezing it; phones best effort (U-K2-10, confirmed by `m3-unconfirmed-defaults`).
- [ ] Tests DH-T-UIKIT-18, -19, -21 (TC-09a).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-typed-partial-library
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-commands-and-keymap

### Test Scenarios
- [ ] Scenario: Dock intents keep a readable centre -- Given frame widths 1024, 1280 and 1920 px with nav at its 280 px default and the aside requested open, When `Intent.Apply` is evaluated, Then the aside is open at 1280 (576 px, `#main` 424 px) and 1920 (864 px, `#main` 776 px) and closed at 1024 (where 45% would leave `#main` 283 px), and `#main` is at least 400 px in every resulting layout (TC-09a) [proof: in-process; deps: none]
- [ ] Scenario: Narrow viewport swaps instead of squeezing -- Given frame widths 360 and 767 px with nav and aside requested open, When `Intent.Apply` is evaluated, Then nav is a modal drawer (not a column), the aside occupies the full frame width with `#main` hidden behind it, and closing the aside restores `#main` at the full frame width (TC-09a) [proof: in-process; deps: none]
- [ ] Scenario: Dialog markup degrades without script -- Given the confirm dialog partial, When it is rendered, Then it equals `ui/frame/testdata/dialog.golden`: a `<dialog>` with a labelled heading and a plain form fallback (TC-08g) [proof: golden; deps: committed `dialog.golden`]

## Stage 3.12: Icons and Product Mark

### Implementation Steps
- [ ] impl.md 20.14 / DH-D-UIKIT-9 (C74): new `src/harness/internal/ui/brand` with icons from recorded SVG sprite files in `ui/assets` (each with source and licence in the manifest), the on-screen name `dsh` and a neutral mark as confirmed by `m3-unconfirmed-defaults` (I5 Q2; NG-M3-4), and the favicon set replacing `host/assets/files/favicon.svg`.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-asset-tree-stream-script-and-connection-state

### Test Scenarios
- [ ] Scenario: Every icon used is in the sprite -- Given the kit's icon references, When the sprite test runs, Then every referenced id exists in the recorded sprite and every sprite id is referenced (TC-14a) [proof: in-process; deps: none -- `embed.FS`]
- [ ] Scenario: Header shows the product name -- Given the shell header in en and zh, When rendered, Then it equals `ui/brand/testdata/header.golden` with name `dsh` and the neutral mark (TC-08g) [proof: golden; deps: committed `header.golden`]

## Stage 3.13: Gallery and Golden Pins

### Implementation Steps
- [ ] impl.md 20.15 / DH-D-UIKIT-10 (C75): new `src/harness/internal/ui/gallery` with `GET /gallery` (`Owner()`, mounted only with `ui.gallery` in dev and test builds) drawing every kit control and widget in every state, in en and zh, light and dark.
- [ ] Commit one golden per partial and state under `ui/gallery/testdata` (DH-T-UIKIT-1, -12, -20); a golden is regenerated only in the step that changes its producer (QG).
- [ ] Add the single-CSP-writer check to the stage's exit evidence: the CSP golden and archtest rule 3 cited together.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-widgets-and-region-layout
- phase-dh-s-20-ui-shell-and-design-system/stage-stylesheet-tokens-and-appearance
- phase-dh-s-20-ui-shell-and-design-system/stage-icons-and-product-mark
- phase-dh-s-20-ui-shell-and-design-system/stage-islands-and-import-map

### Test Scenarios
- [ ] Scenario: Gallery pins every partial -- Given the kit registry, When the gallery test renders every partial in every state, language and scheme, Then each output equals its committed golden and no registered partial lacks a golden (TC-08g) [proof: golden; deps: committed `ui/gallery/testdata/*.golden`]
- [ ] Scenario: Gallery absent from the product profile -- Given the composed `web` profile, When the route table is listed, Then it contains no `gallery` route; the test profile with `ui.gallery` contains it (TC-14g) [proof: golden; deps: committed `composed.golden`]

## Stage 3.14: DH-S-20 Gallery Walk and Stage Record

### Implementation Steps
- [ ] Run `harness-gate entry --story harness:DSH-M3` and confirm `harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built` exits 0 (DH-S-20 "Entry" via tech-spec sec. 3.1 table (b)); paste both outputs into `evidence/DH-S-20.md`.
- [ ] Manual gallery walk (TC-26m, impl.md DH-S-20 "Manual checks"): after `browser.Preflight` on a lane machine, open `/gallery` in Chromium, operate each widget by keyboard alone, switch language and scheme, record what was seen as `manual`; record the Firefox walk from the written checklist as `manual` and Safari as `not run` (no macOS machine, `macos-return-stage`).
- [ ] Fill `evidence/DH-S-20.md` for steps 20.1..20.15: commits, local tests, coverage at or above 85%, the gallery goldens, the single-CSP-writer check, held-open rows H-9 and H-22, and the owner-defaults rows (name `dsh` and neutral mark, phones best effort, F-5) citing `m3-unconfirmed-defaults` (M3-DOD-5).
- [ ] When `harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built` exits 0, edit the record's status line to `Closure status: closed at <sha>` (the commit `ready` ran on) in a commit of its own, then run `harness-gate close --story harness:DSH-M3 --stage DH-S-20 --built`, which re-reads the committed record and refuses `not-yet-closed` while the line still reads open; if close refuses, revert the line to `Closure status: open` and fix the blocker. Only after close exits 0, set the DH-S-20 rows of `evidence/closure.md` to `built` with their reason and tick the impl.md pointer lines 20.1..20.15 only (DC-2).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-live-evidence-records-opened-at-entry
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-dh-s-19-manual-checks-and-stage-record
- phase-dh-s-20-ui-shell-and-design-system/stage-gallery-and-golden-pins
- phase-dh-s-20-ui-shell-and-design-system/stage-component-inventory

### Test Scenarios
- [ ] Scenario: Gallery walk recorded per browser -- Given `browser.Preflight` passed with `DSH_BROWSER` on the lane machine, When the operator walks `/gallery` by keyboard in en, zh, light and dark, Then `evidence/DH-S-20.md` holds a Chromium `manual` row with browser name and version, a Firefox `manual` row, and a Safari `not run` row with its reason, and none reads `passed` (TC-26m; M3-C-7) [proof: service:chromium; deps: provided, lane machine Chrome for Testing via `DSH_BROWSER`; preflight fails the run when absent]
- [ ] Scenario: Built check over the live record -- Given the committed `evidence/DH-S-20.md` and index, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built` runs, Then it exits 0 if and only if 20.1..20.15 carry commits, the owner-defaults rows cite `m3-unconfirmed-defaults`, DH-S-19 is built and the M3 entry passes; otherwise it names each blocker [proof: golden; deps: committed live record and index are input and oracle; state-relative]

# Phase 4: DH-S-21 Chat Transcript Approvals and the Assembled Web Product

## Dependencies
- _none -- start phase_

## Stage 4.1: Safe Rendering of Model and Tool Text

### Implementation Steps
- [ ] impl.md 21.1 / DH-D-UICONV-2 (C76 `ui.render`; M3-C-1 -- lands before any other S21 step that shows model or tool text): new `src/harness/internal/ui/render` turning Markdown into `ui.SafeHTML` through `goldmark` (raw HTML off, passthrough for math) and a `bluemonday` allow-list policy, then `ui.FromSanitizer`, which adds `hx-disable`; add both modules to `src/harness/go.mod` with `go mod tidy` and record their licences in the third-party notice.
- [ ] The policy strips `id`, `style`, `hx-*`, `data-*`, `on*`, `script`, `form`, `iframe` and every URL scheme other than `http`, `https` and `mailto` (architecture.md C76); input is bounded by `render.Config` (`MaxBytes` 1 MiB, `MaxCodeBytes` 256 KiB, ui-conversation.md render.Config) with the catalogue "truncated" notice appended; links get `rel="noopener noreferrer nofollow"`; images are not fetched (alt text shown); code blocks are escaped text with a language class only.
- [ ] Commit the TC-11g corpus under `ui/render/testdata/corpus` (script tags, `javascript:` URLs, event-handler attributes, `hx-*` attributes, SVG and MathML payloads, nested and unterminated fences, oversized input) with one golden output per case.
- [ ] Archtest rule (architecture.md sec. 3.4): only `ui/render` imports `goldmark` or `bluemonday`, and `ui.FromSanitizer` is called only from `ui/render`.
- [ ] Author DH-E-UICONV-2 under `src/harness/internal/testkit/scenarios` (`//go:build scenario`) for its S48 run; its fixtures are this corpus; it is listed, not run (tech-spec sec. 4.5).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell

### Test Scenarios
- [ ] Scenario: Hostile corpus renders inert -- Given every case in the committed TC-11g corpus, When `render.Markdown` renders it, Then the output equals its golden, its root element is the single trusted wrapper `ui.FromSanitizer` adds carrying `hx-disable` (the only permitted `hx-*` attribute, exempt because the host writes it), and below that root it contains no `hx-*` attribute of any kind (every attacker-supplied `hx-*` in the corpus is stripped), no `<script`, no `on*=`, `id` or `style` attribute, no `javascript:` or `data:` URL and no `<svg`/`<math`/`<form`/`<iframe` element (TC-11g) [proof: golden; deps: committed `ui/render/testdata/corpus/*.golden`]
- [ ] Scenario: Only the sanitizer mints SafeHTML from model text -- Given the tree, When the archtest rule runs, Then `goldmark`/`bluemonday` imports and `ui.FromSanitizer` calls appear only in `internal/ui/render`; a seeded fixture importing `goldmark` in `ui/transcript` fails (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader]
- [ ] Scenario: Oversized input is bounded -- Given a 4 MiB Markdown body with the default `render.Config` (`MaxBytes` = 1,048,576) whose unique marker word starts at byte offset 1,048,577, When it is rendered, Then the marker is absent from the output, a marker placed at offset 1,000,000 is present, and the "truncated" catalogue notice appears exactly once at the end; no timing is asserted (TC-11g) [proof: in-process; deps: none]

## Stage 4.2: Plain Message Composer

### Implementation Steps
- [ ] impl.md 21.2 / DH-D-UICHAT-1 (C77 `ui.composer`): new `src/harness/internal/ui/composer` with a plain `<form>` that posts `session.prompt` (`POST /sessions/{sid}/prompt`, multipart, `_token`, access `S`, activation `MayResume`; `continue=1` for continue) and works without script; `Enter` sends and `Shift+Enter` breaks a line through the keymap (Stage 3.8); while a turn runs the form shows the sent message as waiting and offers `session.cancel` (`POST /sessions/{sid}/cancel`, activation `LiveOnly`).
- [ ] `composer.Draft{Session, Text, Attachments, RequestID, Rev}` persisted per session and principal on `storage.db`; the request id is minted at draft time and sent as the message id, so a double click or a retry after a cut returns the first receipt (`agent/duplicate-message` folded by C61) and the UI shows one message (flow F3).
- [ ] A draft save with a stale `Rev` answers 409 with the stored text, using the 409 mapping of architecture.md sec. 5.3 ("stale draft `Rev`"); no new problem code is introduced (tech-spec sec. 7.3). Unsent text survives reconnect and reload (Stage 3.3 promise); the draft is cleared with its `Rev` after the send is accepted.
- [ ] Attachments go through `session.upload` (`POST /sessions/{sid}/uploads`) and are listed on the draft by reference.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-20-ui-shell-and-design-system/stage-typed-partial-library
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-commands-and-keymap

### Test Scenarios
- [ ] Scenario: Stale draft refused -- Given a draft at `Rev` 3 in `storage.db`, When tab A saves with `Rev` 3 and tab B then saves with `Rev` 3, Then A's save stores `Rev` 4, B receives 409 carrying A's text, and the stored row holds A's text (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: One message for a repeated send -- Given a host on loopback over a store in `t.TempDir()` and a draft whose request id is `r1`, When `POST /sessions/{sid}/prompt` with request id `r1` is sent twice, Then both answer with the same receipt and the session log holds one user message (TC-05s, TC-13s) [proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store and replay model from `testkit/model`]
- [ ] Scenario: Request id minted per draft -- Given two fresh drafts, When each mints its request id, Then the ids differ and a reloaded draft keeps its id (TC-13a) [proof: in-process; deps: none -- in-memory draft store]
- [ ] Scenario: Composer works without script -- Given the composer partial for an idle and a running session in en and zh, When rendered, Then each equals its golden under `ui/composer/testdata`: a plain multipart form to `/sessions/{sid}/prompt` with `_token` and, while running, the waiting message and a cancel form (TC-08g) [proof: golden; deps: committed goldens]

## Stage 4.3: Transcript Nodes and Projection

### Implementation Steps
- [ ] impl.md 21.4 / DH-D-UICONV-1 (C79 `ui.transcript`; held open H-8): new `src/harness/internal/ui/transcript` with `transcript.NodeDef{Kind, Types, Place, Match, Fold, View, Body}` registration (C80 and C81 register theirs later) and the `transcript` projection keyed by `(session, node key)`.
- [ ] Persist the projection rows `{Session, NodeKey, Kind, Seq, Turn, Body}` on `storage.db`, folded from `session/query` records; the same rows serve the page and the stream (architecture.md sec. 4.6).
- [ ] `Page`/`Body` for first paint: `session.open` reads the projection and the state regions at one cut (at least `PageMinMessages` across `PageMinTurns`, at most `PageMaxMessages`) and writes that cut into `#stream-cursor`; `session.history` serves older nodes by `before`/`at`/`around` (flow F2).
- [ ] Implement `stream.Renderer.Events` (C60's renderer seam): each journal batch becomes OOB fragments under event id `<sid>:<seq>`.
- [ ] H-8 at M3: sent user text is drawn as plain escaped text (`kit.Data`); model text goes through `ui/render` (Stage 4.1). Replace the Stage 2.8 placeholder view (M3-C-1) and retire its test in this step.

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-safe-rendering-of-model-and-tool-text
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-resume-reset-and-restart
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes

### Test Scenarios
- [ ] Scenario: Page and stream agree -- Given a recorded session, When it is rendered as a page and replayed as `session` events through `Renderer.Events` into an in-memory DOM model, Then both produce identical transcript markup equal to `ui/transcript/testdata/transcript.golden` (TC-12g) [proof: golden; deps: committed golden and recorded session]
- [ ] Scenario: Projection persists and reopens -- Given a store in `t.TempDir()` folded over a recorded log, When the store is closed and reopened and `Page` runs, Then the projection rows for `(session, node key)` are the same rows as before close and `#stream-cursor` names the last folded `seq` (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: User text stays plain -- Given a user message `**hi** <script>x</script>`, When its node is rendered, Then it contains the literal escaped characters, no `<strong>` and no `<script` (H-8; TC-11g) [proof: in-process; deps: none]

## Stage 4.4: Chat Row Planner

### Implementation Steps
- [ ] impl.md 21.3 / DH-D-UICHAT-6 (C78 `ui.chat`): new `src/harness/internal/ui/chat` with the pure planner over transcript nodes producing `chat.Row{Seq, Turn, Pos, Kind, Hidden, Group}`: answers stay visible, tool work and reasoning fold into a group per turn, hidden rows keep a position, and streamed inserts get stable positions so a live insert never moves an earlier row. No I/O, no clock. Because C78 depends on C79 (architecture.md sec. 3.3), this stage follows Stage 4.3; the step id stays 21.3.
- [ ] Table tests over recorded transcripts from `testkit/model` replay cassettes (TC-13a).

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-transcript-nodes-and-projection

### Test Scenarios
- [ ] Scenario: Planner is deterministic -- Given a recorded transcript with two turns, three tool calls and one approval, When the planner runs twice, Then both results are equal and match `ui/chat/testdata/plan.golden` row for row, with the answer rows visible and the tool rows in one group per turn (TC-13a) [proof: golden; deps: committed `plan.golden` and recorded transcript]
- [ ] Scenario: Streamed insert keeps positions -- Given a planned turn, When a new node is inserted at the tail and the planner runs again, Then every earlier row keeps its `Pos` and only the new row is added (TC-13a) [proof: in-process; deps: none -- pure function]

## Stage 4.5: Live Tail Streaming

### Implementation Steps
- [ ] impl.md 21.5 / DH-D-UICONV-3 (C79 `ui/transcript/live`): implement `stream.Renderer.Live` over the host-owned `stream.LiveTail` that C60 coalesces from `agent.StreamFrame` (Stage 2.4) at most every `web.Config.LiveMinInterval` (50 ms, host-owned; C79 has no interval of its own); the `live` event replaces the tail region.
- [ ] Keep `live.TailPosition{Session, Turn, Attempt, FrameSeq}` private to `ui/transcript/live`: derived from the last frame's `Seq` to drop an out-of-order or repeated flush, memory only, reset when the attempt settles; it never appears in a URL, in `Last-Event-ID` or in `#stream-cursor` (architecture.md sec. 4.6).
- [ ] The settled assistant message and the emptied tail ship in one `session` event so the text never shows twice; on reconnect the tail is rebuilt from the attempt's state baseline, never replayed by `FrameSeq` (flows F3, F5).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-agent-streamframe-notice
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-resume-reset-and-restart
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-transcript-nodes-and-projection

### Test Scenarios
- [ ] Scenario: Stale flush dropped -- Given a `live` tail at `FrameSeq` 7, When flushes for `Seq` 6 and 7 arrive, Then neither changes the tail; `Seq` 8 replaces it; after the attempt settles the position is reset (TC-12g) [proof: in-process; deps: none -- in-memory renderer]
- [ ] Scenario: Live coalescing bounded in virtual time (socket-free) -- Given the host-owned `web.Config.LiveMinInterval` = 50 ms (architecture.md sec. 4.1; the value Stage 2.4 coalesces at) and, inside `testkit/clock.Run`, the session live handler invoked directly with an `httptest.NewRecorder()` (an in-memory `ResponseWriter` + `Flusher`, no listener and no socket, so every goroutine blocks only on channels and timers and the bubble's clock can advance) and a replay model from `testkit/model` emitting 200 frames one every 5 ms of virtual time (frames 10, 20, ... land exactly on a 50 ms boundary), When `clock.Advance` reaches the settle at virtual t = 1000 ms and the request context is cancelled, Then the recorded body holds at most 21 `live` events -- one connect baseline plus at most one flush per elapsed 50 ms window, windows half-open `[k*50, (k+1)*50)` ms so a frame on a boundary belongs to the next window -- no two non-baseline `live` events are less than 50 ms of virtual time apart, and exactly one `session` event follows the last `live` (TC-12g) [proof: in-process; deps: none -- in-memory recorder, virtual clock, in-memory store]
- [ ] Scenario: Settle without flicker over loopback -- Given a real `httptest` server on loopback (real time, no `clock.Run`), the replay model emitting 200 frames and a tab following the session, When the reply settles, Then the client receives at least one `live` event, then exactly one `session` event carrying the settled message together with the emptied tail and equal to `ui/transcript/testdata/settle.golden`, and no `live` event after it; no timing or event count is asserted here (those are the socket-free scenario's) (TC-12g) [proof: service:loopback-http; deps: ephemeral `httptest` server, replay model from `testkit/model`, in-memory store]
- [ ] Scenario: Reconnect rebuilds the tail -- Given a tab that disconnects mid reply, When it reconnects with `Last-Event-ID` `<sid>:<seq>`, Then it first receives the tail baseline of the running attempt and no event carries a `FrameSeq` cursor (TC-04s) [proof: service:loopback-http; deps: ephemeral server, replay model]

## Stage 4.6: Tool Cards with Honest States

### Implementation Steps
- [ ] impl.md 21.6 / DH-D-UICONV-4 (C80 `ui.toolcard`): new `src/harness/internal/ui/toolcard` folding `toolcard.Facts{Call, Parent, Name, Args, State, Result, Cwd, Home}` into one `Card{Call, Result, Body}` per call, registered as a `transcript.NodeDef` with C79.
- [ ] The state machine of architecture.md sec. 4.6: `preparing` -> `waiting-approval` -> `running` -> `finished` / `failed` / `denied` / `cancelled`, plus `not-started` and `outcome-unknown` (host restarted while running); no state is drawn that the journal has not recorded. Arguments and output through `ui/render` as code text; output bounded and folded.
- [ ] Author DH-E-UICONV-4 (runs at S39) and DH-E-UICONV-5 (runs at S32) under `src/harness/internal/testkit/scenarios` (`//go:build scenario`); listed, not run (tech-spec sec. 4.5).

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-transcript-nodes-and-projection

### Test Scenarios
- [ ] Scenario: Every state pinned -- Given a tool card in each of the nine states in en and zh, When rendered, Then each equals its golden under `ui/toolcard/testdata/` (TC-12g) [proof: golden; deps: committed goldens]
- [ ] Scenario: No state without a journal record -- Given facts with `waiting-approval` recorded but no approval answer, When the fold runs, Then the card reads `waiting-approval`, never `running` (TC-12g) [proof: in-process; deps: none -- pure fold]
- [ ] Scenario: Restart shows outcome unknown -- Given a stored session whose last tool entry was `running` when the process was killed, When `dsh web` is restarted on the same `DSH_HOME` and the session page is fetched, Then the card reads `outcome-unknown` and offers no cancel action (flow F5; TC-14s) [proof: service:dsh-process; deps: ephemeral built `dsh` via `testkit/dshbin` and `testkit/launcher` on a `testkit/temphome` home]

## Stage 4.7: Inline Approvals and Session Grants

### Implementation Steps
- [ ] impl.md 21.7 / DH-D-UICONV-6 (C81 `ui.interaction`), part 1 (flow F4): new `src/harness/internal/ui/interaction` registering the `ui` answerer through `human.Registry.RegisterAnswerer("ui")` and drawing interaction items `{ID, Session, Kind, Subject, Options, Default}` from `Registry.Pending` as `interaction` events, with "Allow once" focused as the default.
- [ ] Answers post `interaction.answer` (`POST /interactions/{iid}`, Stage 2.10; access `On(Opaque("iid"))`, activation None, forgery-checked) -> `Registry.Answer`. Any tab of the principal can answer; the first answer settles the item and a later answer gets the settled-item 409 of architecture.md sec. 5.3, after which both tabs show the settled row.
- [ ] "Allow for this session" for one directory, app or origin creates a grant through `approval.Grants`; the grant strip uses `grant.list` / `grant.revoke` (`GET /sessions/{sid}/grants`, `DELETE /sessions/{sid}/grants/{gid}`); `grant/created` and `grant/ended` notices are journaled and drawn in the transcript.
- [ ] Grants live only with the live incarnation (INV-8; `internal/human/approval/grants.go`): a resumed, forked or child agent starts with no grant, so after a restart and resume the next matching tool call asks again. Nothing restores a grant.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-tool-cards-with-honest-states

### Test Scenarios
- [ ] Scenario: Option set and default -- Given a pending approval for a write under `/w/a`, When its item is built, Then the options are "Allow once" (default), "Allow for this session" scoped to `/w/a`, and "Deny" (TC-13a) [proof: in-process; deps: none -- fake registry]
- [ ] Scenario: First answer wins across tabs -- Given one pending approval and two tabs of the owner on a loopback host, When both post `POST /interactions/{iid}` in the same second, Then exactly one reaches `Registry.Answer`, the other answers 409, and both tabs receive the settled row (TC-13s) [proof: service:loopback-http; deps: ephemeral `httptest` server, in-memory registry, service:sqlite-embedded store]
- [ ] Scenario: Grant ends with the incarnation -- Given "Allow for this session" granted for writes under `/w/a` in session S over a store in `t.TempDir()`, When the host restarts and S is resumed by `session.prompt`, Then `GET /sessions/{sid}/grants` lists no grant and the next write under `/w/a` asks again (INV-8; TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome` plus service:loopback-http]

## Stage 4.8: Late Question Card and Reply

### Implementation Steps
- [ ] impl.md 21.7 / DH-D-UICONV-6 (C81), part 2 (flow F4b; DH-D-HUMAN-5): question items `{Call, ID, Session, Text, Choices, State}` from the `questions` fold over `question/asked` and `question/answered`, with `State` `open`, `pending` (timed out, still answerable) or `answered`; a live question answers through `interaction.answer`; once its deadline passes the card re-renders as `pending` and its form targets `question.reply` instead.
- [ ] Add `question.read` (`GET /sessions/{sid}/questions/{call}`, access `On(Session("sid"), Opaque("call"))`, activation None) returning the card for an open, pending or settled question.
- [ ] Add `question.reply` (`POST /sessions/{sid}/questions/{call}`, form `text` and request id, same access, activation `MayResume`): wire `question.Service.Restore(ctx, log, inbox)` into the session resume hook, resolve `{call}` to the question `ID` through `Asked.Call`, and delegate to `question.Service.Reply(ctx, id, actor, text)`, which journals `question/answered` and enqueues exactly one steering message `agent.InboxMessage{ID: "ans-<id>", Source: SourceQuestion, Call}`.
- [ ] Map the service errors exactly as architecture.md sec. 5.3: a second answer `question/reply-queued` -> 409 (card shows the settled answer); a `{call}` the session never asked `question/unknown` -> 404; an empty answer `question/invalid` -> 422. The registry route is never used for a restored question.

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-inline-approvals-and-session-grants
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-conversation-commands

### Test Scenarios
- [ ] Scenario: Late answer after restart becomes one message -- Given a session over a store in `t.TempDir()` whose log holds `question/asked{ID: q1, Call: c1}` and no answer, and a host restarted on that store, When `POST /sessions/{sid}/questions/c1` is sent with text `yes`, Then the session resumes, `Restore` reopens q1, `Reply` journals `question/answered` and the inbox holds exactly one message `ans-q1` with `Source` question (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome` plus service:loopback-http]
- [ ] Scenario: Second and unknown answers -- Given q1 already answered, When `question.reply` is posted again for `c1` and once for `c9`, Then the first answers 409 `question/reply-queued` and the second 404 `question/unknown`, and the inbox gains no message; an empty `text` answers 422 `question/invalid` (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store plus service:loopback-http]
- [ ] Scenario: Card retargets at the deadline -- Given an open question card whose deadline passes, When the card re-renders from the fold, Then its state reads `pending` and its form posts to `/sessions/{sid}/questions/{call}`, not `/interactions/{iid}` (TC-12g) [proof: golden; deps: committed `ui/interaction/testdata/question-*.golden`]

## Stage 4.9: Live Session List

### Implementation Steps
- [ ] impl.md 21.8 / DH-D-UISIDE-1 (C82 `ui.nav`): new `src/harness/internal/ui/nav` drawing the `#nav` list of every workspace and session through `session.list` and `rq.Filter()` (Stage 2.3), kept live through the hub, with status precedence Pending > Running > Unread; "new session" posts `session.create`.
- [ ] Persist `reading.Record{Principal, Session, Seq}` on `storage.db`: opening a session records the last read `seq`; a session with records past it reads Unread.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-hub-tabs-and-interests
- phase-dh-s-20-ui-shell-and-design-system/stage-contribution-points

### Test Scenarios
- [ ] Scenario: Status precedence -- Given a session that is running, has a pending approval and has unread records, When its row status is computed, Then it reads Pending; without the approval Running; idle with unread records Unread (TC-13a) [proof: in-process; deps: none]
- [ ] Scenario: Reading records persist -- Given a store in `t.TempDir()`, When the owner opens session S at `seq` 12, the store reopens and S gains `seq` 13, Then S reads Unread, and after opening again it does not (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: List markup pinned -- Given two workspaces with three sessions in each status, When `#nav` renders in en and zh, Then it equals `ui/nav/testdata/list.golden` (TC-08g) [proof: golden; deps: committed golden]

## Stage 4.10: Directory Chooser and Add Workspace

### Implementation Steps
- [ ] impl.md 21.9 / DH-D-UISIDE-8 (C83 `ui.dirpick`): new `src/harness/internal/ui/dirpick`, a directory chooser island with a server-rendered fallback over `directory.browse` / `directory.create` (Stage 2.9; breadcrumbs, keyboard list, typed path) that adds the chosen directory with `workspace.add` (`POST /workspaces`, Stage 2.10).
- [ ] Refusals come from the typed `dirbrowse` errors and their problem mapping of Stage 2.9 (404, 422 per architecture.md sec. 5.3), rendered in the catalogue language; no new code is introduced.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-host-directory-browser
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-widgets-and-region-layout

### Test Scenarios
- [ ] Scenario: Add a real directory -- Given a temp tree with `proj/` and a file `notes.txt` under a configured root, When the owner browses to `proj` and posts `workspace.add`, Then the workspace row is stored and listed; posting the file path is refused with the Stage 2.9 mapping and no row is stored (TC-06s) [proof: service:tempfs; deps: ephemeral `t.TempDir()` tree and `testkit/temphome` store]
- [ ] Scenario: Chooser fallback pinned -- Given the chooser at a three-level path in en and zh, When rendered without script, Then it equals `ui/dirpick/testdata/chooser.golden`, with a link per breadcrumb and a plain path form (TC-08g) [proof: golden; deps: committed golden]

## Stage 4.11: Embedded Asset Audit

### Implementation Steps
- [ ] impl.md 21.10 / DH-D-WEBAPP-2 (C84 tests in `src/harness/internal/ui/product`): over the embedded tree, every file a page loads is in the manifest with a matching hash, every embedded file is referenced, the manifest is complete with source, version and licence, no source map is embedded, no asset names an external URL, and the total is at most `product.MaxEmbeddedBytes` = 2 MiB (2,097,152 bytes), counted as the sum of the uncompressed sizes of every regular file in the embedded `internal/ui/assets` tree, manifest and licence files included (DH-T-WEBAPP-3; app-web.md DH-ADR-WEBAPP-7 sets this as a source constant from the first measurement, which may lower it, never raise it without a recorded reason).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-icons-and-product-mark
- phase-dh-s-20-ui-shell-and-design-system/stage-stylesheet-tokens-and-appearance
- phase-dh-s-20-ui-shell-and-design-system/stage-islands-and-import-map

### Test Scenarios
- [ ] Scenario: Manifest complete and under budget -- Given the embedded tree, When the audit runs, Then every file has one manifest row with matching hash and licence, every file is referenced by a page or the manifest, no body contains `http://` or `https://`, and the summed uncompressed size of every embedded regular file (manifest and licences included) is at most 2,097,152 bytes; a test-only `fstest.MapFS` copy padded to 2,097,153 bytes fails the same check (TC-14a) [proof: in-process; deps: none -- `embed.FS`]
- [ ] Scenario: Stray asset fails -- Given a fixture `embed.FS` with an unreferenced `extra.js`, When the audit runs, Then it fails naming `extra.js` (TC-14a) [proof: in-process; deps: none -- fixture `embed.FS`]

## Stage 4.12: Assembled Web Product

### Implementation Steps
- [ ] impl.md 21.11 / DH-D-WEBAPP-1 (C84): compose every S19..S21 component in `src/harness/internal/boot/profile/bundles/web.yml`; regenerate `boot/profile/testdata/composed.golden` in this step and assert in `internal/ui/product` that it equals the inventory listing (Stage 3.5; DH-T-WEBAPP-1).
- [ ] Readiness before the URL (DH-T-WEBAPP-2, flow F1): `host.launch` prints the URL only after every route group is registered, the asset manifest is loaded and the hub accepts sources.
- [ ] A missing part is visible: the held-open parts (H-5, H-6, H-8, H-9, H-22) render the "not available yet" catalogue key, never silently absent (tech-spec sec. 4.6).

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-live-tail-streaming
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-chat-row-planner
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-plain-message-composer
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-late-question-card-and-reply
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-live-session-list
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-directory-chooser-and-add-workspace
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-embedded-asset-audit

### Test Scenarios
- [ ] Scenario: Composition equals inventory -- Given the composed `web` profile, When the composition is listed, Then it equals `composed.golden` and the C69 inventory listing entry for entry (TC-14g, TC-14a) [proof: golden; deps: committed `composed.golden`]
- [ ] Scenario: URL only after readiness -- Given `dsh web --port 0 --no-open` started by `testkit/launcher` on a temp home, When stdout prints the URL, Then an immediate `GET /` returns 200 with the shell page and the log shows readiness before the URL line (TC-14s) [proof: service:dsh-process; deps: ephemeral built binary via `testkit/dshbin` and `testkit/temphome`]

## Stage 4.13: Keyless Browser Lane

### Implementation Steps
- [ ] impl.md 21.12 / DH-D-WEBAPP-6 (C85): new `src/harness/internal/testkit/web` with `web.Options{Binary, Home, Replay, Browser, Profile, Env}` and `web.Start(t, opts)` returning `{URL, SignIn, Browser, Stop}`: the built `dsh web --port 0 --no-open`, a temp `DSH_HOME`, the replay layer in place of the provider, and a fresh profile from `internal/testkit/browser` (Stage 1.5) after `browser.Require(t)`.
- [ ] Tripwires: a test fails when the tripwire record `{ConsoleErrors, UnusedRecordings, Resets}` has any non-empty field (console error, leftover recording, unexpected reset).
- [ ] TC-15s: the harness itself against a stub binary and the stub browser of Stage 1.5 (DH-T-WEBAPP-12), in the gate. TC-16s: flows F1..F7 in Chromium (sign-in, open, send, live tail, approve once, reload, network cut).
- [ ] Add the `browser-lane` hosted CI jobs (`.github/workflows/harness-browser-lane.yml`) on `ubuntu-latest` and `windows-latest` with the preinstalled Chrome exported as `DSH_BROWSER`, no model key and no secret; the job is a required check for closing S21, not a gate row (M3-C-15). Add the three control builds of TC-19s that must fail the lane (M3-DOD-3).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-assembled-web-product

### Test Scenarios
- [ ] Scenario: Harness over stubs -- Given a stub `dsh` binary and the stub browser built by `testkit/dshbin`, When `web.Start` runs and the stub leaves a recording unused, Then `Start` returns the URL and sign-in link and the test fails on `UnusedRecordings` (TC-15s) [proof: service:dsh-process; deps: ephemeral stub binaries as child processes]
- [ ] Scenario: Keyless chat round trip -- Given `web.Start` with the replay model and Chromium from `DSH_BROWSER`, When the test sends a message, approves the tool call once and reloads, Then the transcript after reload equals the one before and no tripwire fired (TC-16s) [proof: service:chromium; deps: provided, hosted-runner Chrome via `DSH_BROWSER`; `browser.Require` fails the job when absent]
- [ ] Scenario: Lane carries no secret -- Given the committed `harness-browser-lane.yml`, When the workflow test reads it, Then no step references `secrets.*`, both OS runners are listed, and the three control builds are expected to fail [proof: golden; deps: committed workflow file is the input; committed `browser-lane.golden` is the oracle]

## Stage 4.14: Guarded Two-Process Web Scenarios

### Implementation Steps
- [ ] impl.md 21.13 / DH-E-HUMAN-2 (TC-17b): add a new scenario file `src/harness/internal/testkit/scenarios/human_creator_scenario_test.go` (`//go:build scenario`, `//dsh:scenario DH-E-HUMAN-2`); `human_question_scenario_test.go` stays the DH-E-HUMAN-6 scenario with its identity and body unchanged. Given a real SDK program that starts `dsh` on an empty scratch home and creates a session whose one tool always asks, plus a second `dsh web` host on the same home driven in Chromium after `browser.Preflight`, and a real model route, the four legs of areas/interaction-credentials.md DH-E-HUMAN-2 run in order: (1) the model calls the tool, the browser's `interaction.answer` is refused as not its own and the call waits, then the SDK program allows and the decided record names the `sdk` channel; (2) the SDK program stops replying and the turn is cancelled: outcome `cancelled`; (3) the same session runs under `dsh headless --json` with standard input, output and error redirected and no controlling terminal: no answerer, outcome `unavailable`, tool body never ran; (4) it runs again under `dsh headless` in a real terminal (input `DSH_SCENARIO_HUMAN2_TERMINAL`, a shell command line such as `script -qec {cmd} /dev/null` on the WSL lane) and the prompt is answered `deny`: outcome `rejected` with the `cli` channel, tool body never ran. Inputs follow the BOOT-2 pattern (`DSH_SCENARIO_HUMAN2_*` shell command lines over `{home}`).
- [ ] DH-D-HUMAN-1 is finished only when all four HUMAN-2 legs pass in one run; a run with any leg skipped or not run records `not run` with the leg named, and `evidence/closure.md` keeps DH-D-HUMAN-1 `built`, not `done`.
- [ ] impl.md 21.13 / DH-E-BOOT-2 (TC-18b): run the existing `TestTwoProcessesOnOneHomeAndOneProfile` in `boot_two_process_scenario_test.go` unchanged in its assertions, setting its inputs for M3: processes A and B are `dsh web` on the shared profile (`DSH_SCENARIO_BOOT2_PROFILE=web`), C is `dsh headless` on its own profile and layer; the scenario build's control hook applies each edit through `config.Service.Apply`. It proves DH-D-BOOT-7 and DH-D-LOADER-13 by its five steps, including profile isolation (C observes none of the shared-profile edits).
- [ ] Run both as the guarded batch on the WSL lane: `harness-gate guarded --story harness:DSH-M3 --stage DH-S-21 --lane wsl --evidence docs/stories/harness-DSH-M3/evidence/runs/DH-S-21-guarded-<sha7>.txt` -- a new raw gate-run artifact that `Config.RunEvidence` writes in full, never the Markdown livedoc, which checks the M3 entry first, then the M2 signed-in preflight, then runs on a disposable ext4 home (M3-C-8).
- [ ] Commit the run artifact, then insert its two printed `row:` lines into the `## Scenarios` table of `evidence/DH-S-21.md` by a targeted edit that changes no other row, each with `evidence:` (`real-model` for HUMAN-2, `no-model` for BOOT-2) and the artifact path; copy the artifact's cleanup-evidence lines (scratch home before and after) beneath the table.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-live-evidence-records-opened-at-entry
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-assembled-web-product

### Test Scenarios
- [ ] Scenario: Only the creator answers; with nobody the answer is no -- Given an SDK-created session whose tool always asks, a `dsh web` host in Chromium on the same scratch home and a real model route, When the four legs run, Then (1) the browser answer is refused and the SDK `allow` runs the tool with the decided record naming `sdk`, (2) the outcome is `cancelled`, (3) with no terminal the outcome is `unavailable` and the tool body never ran, (4) in a terminal `deny` gives `rejected` with channel `cli` and the tool body never ran; the record row reads `evidence: real-model, result: passed` (DH-E-HUMAN-2; TC-17b) [proof: service:model-route-claude-code; deps: provided signed-in route through the M2 preflight, plus service:chromium via `DSH_BROWSER` and service:dsh-process; a replay run never counts]
- [ ] Scenario: Shared-profile edits reach the peer and not the other profile -- Given `dsh web` processes A and B on the shared profile and `dsh headless` process C on another profile, all built with the scenario tag on one home, When A changes probe1, A and B edit different fields of probe2 at once, a syntax error is saved into the shared layer and then fixed, and A is killed holding the layer lock before B edits, Then B reports probe1's change within 2 s and C reports none, both probe2 fields are in the file, A and B report the same file:line:col rejection without restarting, both apply the fix, and B's edit succeeds within the lock bound (DH-E-BOOT-2; TC-18b) [proof: service:dsh-process; deps: ephemeral scenario build via `testkit/dshbin` and `testkit/launcher` on a scratch home]
- [ ] Scenario: Guarded batch refuses before entry -- Given the records-only fixture tree `testdata/entry/m3/m2_open/` and `&guardedRun{story: "harness:DSH-M3", stage: "DH-S-21", lane: guarded.WSL}`, When the test runs the first gate of `gates(&Config{Root: tree})`, Then that gate is named `entry`, it returns a non-nil error and its output equals `testdata/guarded/m3_refused.golden`, so no later gate (build or scenario) can start; `NewConfig` is not involved [proof: golden; deps: committed fixture tree and golden]

## Stage 4.15: DH-S-21 Stage Record and M3 Open List

### Implementation Steps
- [ ] Run `harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built` and paste its output into `evidence/DH-S-21.md` (DH-S-21 "Entry": DH-S-19 and DH-S-20 built).
- [ ] Manual checks of impl.md DH-S-21, after `browser.Preflight` with `DSH_BROWSER`: against the real model send a prompt, approve one tool call, reject one, grant a directory for the session, reload mid-stream, and record what the page showed; paste a script tag as a prompt and record that it is inert; both `manual`.
- [ ] Fill `evidence/DH-S-21.md` for 21.1..21.13: merge commits, local tests, coverage at or above 85%, the TC-11g corpus, the browser-lane run links on a clean runner, the 21.13 rows and cleanup evidence, and the authored-not-run rows DH-E-UICONV-2, -4, -5.
- [ ] Publish the M3 open list in the record as a `## Open list` table (`| Item | Closing step | State |`): H-1..H-6, H-8..H-10 and H-22 still open, each named once with the closing step impl.md sec. 10.3 gives it and the state `open` (impl.md DH-S-21 "Exit evidence"). H-22 opened at S 20 (UIKIT-3, closing step 43.2); H-11 and H-12 open only at S 25, so they are not part of this list. A missing, repeated, mis-stepped or not-open item is a `ready`/`close` blocker (tools/harness-gate/README.md, "The DH-S-21 record").
- [ ] When `harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built` exits 0, edit the record's status line to `Closure status: closed at <sha>` (the commit `ready` ran on) in a commit of its own, then run `harness-gate close --story harness:DSH-M3 --stage DH-S-21 --built`, which re-reads the committed record and refuses `not-yet-closed` while the line still reads open; if close refuses, revert the line to `Closure status: open` and fix the blocker. Only after close exits 0, set the DH-S-21 rows of `evidence/closure.md` to `built` with their reason and tick impl.md pointer lines 21.1..21.13 only.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-dh-s-20-gallery-walk-and-stage-record
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-keyless-browser-lane
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-guarded-two-process-web-scenarios

### Test Scenarios
- [ ] Scenario: Built check over the live record -- Given the committed `evidence/DH-S-21.md` and index, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built` runs, Then it exits 0 only when 21.1..21.13 carry commits, both manual checks have rows, DH-E-HUMAN-2 and DH-E-BOOT-2 read `passed` with real-model and no-model evidence respectively, and the open list names a closing step for each item; otherwise it names each blocker [proof: golden; deps: committed live record and index; state-relative]
- [ ] Scenario: Manual check never closes a step -- Given the fixture tree `testdata/closure/m3/manual_row/` where step 21.1's only proof is the `manual` Chromium check, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built --root <tree>` runs, Then it reports a blocker for 21.1 (M3-C-7) [proof: golden; deps: committed fixture tree and `expected.golden`]

# Phase 5: DH-S-22 Acceptance of the Web UI in Real Browsers

## Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product

## Stage 5.1: Browser-Driven Acceptance Scenario Files

### Implementation Steps
- [ ] C86: retarget the operator-step scenarios in `src/harness/internal/testkit/scenarios` (`host_signin_scenario_test.go`, `host_network_scenario_test.go`, `boot_first_page_scenario_test.go`, `human_question_scenario_test.go`, `bundle_egress_scenario_test.go`; `//go:build scenario`) from recorded operator steps to the `internal/testkit/browser` driver of Stage 1.5 and the `internal/testkit/web` harness of Stage 4.13, keeping each scenario's evidence row id.
- [ ] Bridge to the scenario package (5 files): `src/harness/test/e2e/harness-DSH-M3/bridge_test.go` (`package e2e`, `//go:build e2e`, the M2 suites' pattern of driving the real toolchain through `os/exec`) with `runScenario(t, id, test string)`. Bindings never import `internal/testkit/scenarios` (its scenarios live in `_test.go` files). Execution contract: from `src/harness` it runs `go test -tags scenario -count=1 -json -run '^<test>$' ./internal/testkit/scenarios`, passing `DSH_BROWSER` and the model-route variables through; the step passes only when the process exits 0 and the `test2json` stream has exactly one `pass` for `<test>` and no `fail` or `skip` (a skip, e.g. preflight absent, fails the step and the row records `not run`); its `evidence:` lines and full output are written to `docs/stories/harness-DSH-M3/evidence/runs/DH-S-22-<id>-<sha7>.txt` -- except for the two OS-legged rows (DH-E-WEBAPP-5 and DH-E-BOOT-1, whose legs run at the same commit on different machines), whose file is `DH-S-22-<id>-<variant>-<sha7>.txt` with spaces in the variant written as dashes (e.g. `DH-S-22-DH-E-BOOT-1-Windows-11-<sha7>.txt`, `DH-S-22-DH-E-WEBAPP-5-Linux-<sha7>.txt`), so the legs' files and Artifacts cells never collide (`brgRunName`) -- and it prints one `row:` line that the operator inserts into `evidence/DH-S-22.md` (the livedoc is never overwritten). Self-tested against `testdata/bridgeprobe` (pass, fail and skip tests under the `scenario` tag).
- [ ] Features and bindings for 22.1-22.3 (10 files): one `.feature` plus one `_test.go` binding per scenario id -- DH-E-WEBAPP-5, DH-E-HOST-1, DH-E-HOST-2, DH-E-API-2, DH-E-BOOT-1 -- each step calling `runScenario` and the first step running the preflight (`browser.Require`).
- [ ] Features and bindings for 22.4-22.6 (12 files): DH-E-API-1, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2, DH-E-UICORE-1, DH-E-UICORE-2, DH-E-UICORE-3, same shape.
- [ ] Features and bindings for 22.7-22.9 (10 files): DH-E-UIKIT-1, DH-E-UIKIT-2, DH-E-UICONV-1, DH-E-UICHAT-5, DH-E-HUMAN-1, same shape.
- [ ] Features and bindings for 22.10-22.12 (8 files): DH-E-HUMAN-6, DH-E-HUMAN-7, DH-E-BUNDLE-3, DH-E-UIKIT-5, same shape; DH-E-UIKIT-5's binding records `manual` legs only (TC-25m).
- [ ] Every 22.x run starts with `harness-gate entry --story harness:DSH-M3 --stage DH-S-22` (Stage 1.3), which requires DH-S-21 built with the 21.13 rows passed and DH-S-17 closed; the suite runner refuses to start when it exits non-zero.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-live-evidence-records-opened-at-entry
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight

### Test Scenarios
- [ ] Scenario: Every 22.x row has one feature -- Given the 20 scenario ids of the 22.x rows in `acceptance-index.yaml`, When the catalogue test lists `src/harness/test/e2e/harness-DSH-M3/*.feature`, Then each scenario id maps to exactly one feature with one binding file and each feature's first step is the preflight (C86) [proof: golden; deps: committed index and feature files]
- [ ] Scenario: Bridge fails closed on skip and failure -- Given `testdata/bridgeprobe` with `TestPass`, `TestFail` and `TestSkip` under the `scenario` tag, When `runScenario` runs each, Then only `TestPass` passes, `TestFail` and `TestSkip` fail the step, each run writes its raw output file under a temp `evidence/runs/` and prints exactly one `row:` line, and no Markdown file is modified [proof: service:go-toolchain; deps: ephemeral -- the real `go` toolchain the gate already requires, temp output dir]
- [ ] Scenario: Suite refuses before S22 entry -- Given the fixture tree `tools/harness-gate/testdata/entry/m3/m2_closed_s21_open/`, When the suite runner is started with `--root <tree>`, Then it exits non-zero before launching any browser, with the entry output of `m2_closed_s21_open.golden` [proof: golden; deps: committed fixture tree and golden]

## Stage 5.2: Keyless Lane on a Clean Runner

### Implementation Steps
- [ ] impl.md 22.1 / DH-E-WEBAPP-5 (TC-19s): run the Stage 4.13 lane and its three control builds from a clean checkout on hosted `ubuntu-latest` and `windows-latest` with no model key and no cached home; record two DH-E-WEBAPP-5 rows in `evidence/DH-S-22.md` -- variant `Linux` (the `ubuntu-latest` run link) and variant `Windows` (the `windows-latest` run link), each leg `required`, `evidence: replay`, each Artifacts cell linking its own per-leg run file `evidence/runs/DH-S-22-DH-E-WEBAPP-5-Linux-<sha7>.txt` or `evidence/runs/DH-S-22-DH-E-WEBAPP-5-Windows-<sha7>.txt` (Stage 5.1 bridge) -- matching the Stage 1.2 obligations.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Clean runners pass keyless -- Given a fresh hosted runner per OS with Chrome exported as `DSH_BROWSER` and no secrets, When the lane runs, Then both jobs pass with zero tripwires, each control build fails the lane, and the `Linux` and `Windows` rows of DH-E-WEBAPP-5 each read `passed` with `evidence: replay` and their own run link (TC-19s) [proof: service:chromium; deps: provided, hosted-runner Chrome via `DSH_BROWSER`; preflight fails the job when absent]
- [ ] Scenario: Row needs both OS runs -- Given the fixture tree `testdata/closure/m3/multi_browser/` whose DH-E-WEBAPP-5 obligation has only its `Linux` variant row (leg `required`), When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>` runs, Then it names the owed `Windows` variant row as missing [proof: golden; deps: committed fixture tree and `expected.golden`]

## Stage 5.3: Sign-In Host Reuse and Admission

### Implementation Steps
- [ ] impl.md 22.2 / DH-E-HOST-1 (TC-21s): in Chromium, first page, sign-in with the printed link, second `dsh` reuses the host, sign-out clears the session.
- [ ] DH-E-HOST-2 and DH-E-API-2 (TC-22s, E5): a second machine on the LAN is refused until admitted, then admitted through the trusted TLS proxy; forged cross-site posts are refused.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-keyless-lane-on-a-clean-runner

### Test Scenarios
- [ ] Scenario: Sign-in and reuse in Chromium -- Given `dsh` on a lane machine, When the driver opens the printed link, starts a second `dsh` and signs out, Then the page signs in, the second launch opens the same host and after sign-out `/` redirects to sign-in (TC-21s) [proof: service:chromium; deps: provided, lane machine Chrome via `DSH_BROWSER`, preflight first]
- [ ] Scenario: Second machine admitted only after approval -- Given host on `windows-host` and a browser on `second-machine` through `trusted-tls-proxy`, When the remote opens the URL before and after the owner admits it, Then the first request is refused by admission (A18's 401/403, architecture.md sec. 5.3) and the second reaches the shell; a forged cross-site post gets 403 `web/forgery` (TC-22s) [proof: service:second-machine; deps: provided, operator's second LAN machine and `trusted-tls-proxy`; run records `not run` with reason when absent]

## Stage 5.4: Launch That Cannot Serve Fails Loudly

### Implementation Steps
- [ ] impl.md 22.3 / DH-E-BOOT-1 (TC-23s; boot.md DH-E-BOOT-1): binary built from a recorded commit, empty temp home, profile `web`, a second program holding the profile's HTTP port, an overlay giving one optional tool entry an invalid value. (1) Launch with the overlay while the port is held: exit 78 within the start-up bound, stderr names the HTTP entry as required with the bind error and the optional entry with file/line/column and the diagnostic file path, stdout empty, no child process left. (2) Release the port, launch again: readiness with one warning naming the optional entry. (3) Chromium opens the first page with the launch token. (4) Termination signal: exit 0, port free.
- [ ] Acceptance legs at the acceptance venue (architecture.md TC-23s, line 840): the run executes once on `windows-host` (Windows 11, variant `Windows 11`) and once on `linux-scratch-home` (variant `Linux`), each with Chromium via `DSH_BROWSER` after `browser.Require`; each leg records its own row (leg `required`, `evidence: no-model`, `credential: none`, the recorded commit); a leg whose service is absent records `not run` with the reason, and DH-E-BOOT-1 is passed only when both legs pass.
- [ ] Confirm the run's two printed `row:` lines match the `Windows 11` and `Linux` obligations registered in Stage 1.2, that each leg wrote its own per-leg run file -- `evidence/runs/DH-S-22-DH-E-BOOT-1-Windows-11-<sha7>.txt` and `evidence/runs/DH-S-22-DH-E-BOOT-1-Linux-<sha7>.txt` -- and that each row's Artifacts cell links that leg's file (not the browser-row form `DH-S-22-<id>-<sha7>.txt`), then insert them into `evidence/DH-S-22.md`.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-keyless-lane-on-a-clean-runner

### Test Scenarios
- [ ] Scenario: Windows 11 leg -- Given the provided `windows-host` (Windows 11) with Chromium passing preflight, an empty temp home, the port held and the invalid overlay, When steps 1-4 run, Then step 1 exits 78 with both entries named on stderr and empty stdout, step 2 reaches readiness with exactly one warning, step 3 shows the first page in Chromium, and step 4 exits 0 with the port free; the `Windows 11` row reads `passed` (TC-23s) [proof: service:windows-host; deps: provided -- operator's Windows 11 machine plus service:chromium via `DSH_BROWSER`; preflight first, row `not run` when absent]
- [ ] Scenario: Linux leg -- Given the provided `linux-scratch-home` with Chromium passing preflight and the same setup, When steps 1-4 run, Then the same four outcomes hold and the `Linux` row reads `passed` (TC-23s) [proof: service:linux-scratch-home; deps: provided -- Linux host with a scratch home plus service:chromium via `DSH_BROWSER`; preflight first, row `not run` when absent]
- [ ] Scenario: BOOT-1 needs both legs -- Given the fixture tree `testdata/closure/m3/boot1_one_leg/`, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>` runs, Then it names the owed `Windows 11` row of DH-E-BOOT-1 as missing [proof: golden; deps: committed fixture tree and `expected.golden`]

## Stage 5.5: Event Stream Across Cut Park and Restart

### Implementation Steps
- [ ] impl.md 22.4 / DH-E-API-1, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2 (TC-20s): in Chromium, cut the network mid reply; then open session pages in five tabs of one browser on plain HTTP so the fifth stream exceeds `StreamsPerPeer` (4) and the longest-open tab receives `park` (architecture.md F5 step 4); bring that tab to the front so it reconnects; then restart `dsh`; the page shows the honest connection state each time and ends with the complete transcript and unsent composer text intact.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Cut park restart recover -- Given a replay-model reply in progress in Chromium, When the driver blocks the network for 10 s, opens four more session tabs from the same peer on plain HTTP, focuses the first tab again and restarts `dsh`, Then the first tab's `#ui-state` reads `reconnecting`, then `parked` (when the fifth stream opens), then `live` after focus with no event id missing or repeated, then `reset` and finally `live` after the restart, and its transcript equals the stored one (TC-20s) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`, preflight first]
- [ ] Scenario: Unsent text survives -- Given text typed but not sent, When the same sequence runs, Then the composer holds the text afterwards and the draft row in `storage.db` matches (TC-20s) [proof: service:chromium; deps: provided, as above; draft read from the run's temp home]

## Stage 5.6: Feature Lifecycle Reconnect and Keyboard in Chromium

### Implementation Steps
- [ ] impl.md 22.5 / DH-E-UICORE-1: in Chromium, unloading and reloading a feature group removes and restores its nav item and island without a page reload.
- [ ] impl.md 22.6 / DH-E-UICORE-2 (tech-spec sec. 4.2 row 22.6): a page reconnects through offline, hidden-tab, sign-out/sign-in and stream-fault interruptions without losing input or layout -- scroll position, pane sizes and the collapsed panel survive (ui-core.md DH-E-UICORE-2).
- [ ] impl.md 22.6 / DH-E-UICORE-3: every action reachable by keyboard alone; a rebound shortcut works after reload.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Feature leaves and returns live -- Given a test feature contributing a nav item and an island, When it is unloaded and reloaded, Then the DOM loses and regains both within 2 s and no navigation occurs (UICORE-1) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: Reconnect keeps scroll and pane sizes -- Given a 1600 px wide Chromium window on a long replay session with `#main` scrolled to `scrollTop` 1200, the aside resized to 420 px and nav collapsed to its 56 px rail, When the driver sets the browser offline for 5 s then online, and separately signs out from a second profile, signs in again and reloads, Then after each the stream state returns to connected, `#main.scrollTop` is within 1 px of 1200, the aside's width is 420 px within 1 px, nav is still the rail, and the second profile shows nav collapsed (UICORE-2) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`; values read through the driver]
- [ ] Scenario: Keyboard only round trip -- Given the driver sending keys only, When it creates a session, sends a message, approves once and rebinds send, Then all succeed and after reload the new binding sends (UICORE-3) [proof: service:chromium; deps: provided, as above]

## Stage 5.7: Widgets and Appearance in Chromium

### Implementation Steps
- [ ] impl.md 22.7 / DH-E-UIKIT-1, DH-E-UIKIT-2: drive `/gallery` widgets in Chromium (dialog focus trap and return, menu arrows, tabs, tooltip) and switch appearance and text size, checking computed styles.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Dialog traps and returns focus -- Given the gallery dialog, When opened, tabbed past its last control and closed with `Esc`, Then focus stays inside while open and returns to the opener (UIKIT-1) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: Dark appearance applied -- Given appearance switched to `dark`, When the computed background of `body` is read, Then it equals the dark token value and persists after reload (UIKIT-2) [proof: service:chromium; deps: provided, as above]

## Stage 5.8: Transcript and Streaming in Chromium

### Implementation Steps
- [ ] impl.md 22.8 / DH-E-UICONV-1, DH-E-UICHAT-5 (TC-20s replay acceptance): in Chromium with the replay model, the reply streams visibly, tool cards move through honest states and a pasted script is inert.
- [ ] Per M3-DEC-4 the DH-E-UICONV-1 row stays open after this run (it needs the other engines); record it `passed (Chromium)` with the open reason.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Reply visible while written -- Given a replay reply of 50 frames, When the driver samples the assistant row every 100 ms, Then its text grows at least five times before the final node, and the tool card passes `running` then `finished` (UICHAT-5) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: UICONV-1 stays open -- Given the Chromium run passed, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22` runs, Then DH-E-UICONV-1 [firefox] and [safari] are reported as owed rows, so the scenario is not passed (M3-DEC-4) [proof: golden; deps: committed live record; state-relative]

## Stage 5.9: Approvals Grants and Late Answers with a Real Model

### Implementation Steps
- [ ] impl.md 22.9 / DH-E-HUMAN-1 (TC-24s, flow F4): with the `claude-code` model route, approve once, allow for this session, deny, and check the grant strip; then restart the host and resume the session: the strip is empty and the next matching call asks again (INV-8; grants are never restored).
- [ ] impl.md 22.10 / DH-E-HUMAN-6 (flow F4b): a timed question passes its deadline, the host is killed and restarted, and the late answer through `question.reply` becomes exactly one user message; a second answer shows the settled answer (`question/reply-queued`).
- [ ] impl.md 22.10 / DH-E-HUMAN-7 (interaction-credentials.md DH-E-HUMAN-7): with the real model, a workspace with sibling directory `S`, preset `workspace-write` and two tabs: (1) a write in `S` with "allow for this session" chosen in tab B happens and logs `grant/created` naming the owner and the `ui` channel; (2) a second write in `S` is `allowed-by-grant` with no prompt while a write outside `S` prompts; (3) the grants panel lists one grant, revoke leaves none and logs `grant/ended` with `revoked`; (4) a third write in `S` prompts; (5) stop, start, resume: the next write in `S` prompts again (grants are never restored).
- [ ] Replay evidence never satisfies these rows (M3-C-6): the record names the real route and model id.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Real model approvals -- Given the `model-route-claude-code` route on the operator machine, When the driver approves once, then allows for session, then denies, Then the tool runs, runs again without prompt, and is refused; after restart and resume the next call prompts again; the row records the model id and `evidence: real-model` (TC-24s) [proof: service:model-route-claude-code; deps: provided, operator's signed-in Claude Code route; run records `not run` when absent]
- [ ] Scenario: Late answer after restart -- Given the real-model route and Chromium, When the operator answers a timed-out question after the host restart, Then the transcript shows exactly one user message for it and a second answer leaves the card settled (DH-E-HUMAN-6; TC-24s) [proof: service:model-route-claude-code; deps: provided signed-in route plus service:chromium via `DSH_BROWSER`; `not run` when absent]
- [ ] Scenario: Directory grant lifecycle -- Given the real-model route, Chromium with two tabs, preset `workspace-write` and sibling directory `S`, When the five HUMAN-7 steps run, Then the write in step 1 lands and the log has one `grant/created` (owner, channel `ui`); step 2's write in `S` logs `allowed-by-grant` with no prompt rendered in either tab while the outside write renders a prompt; the grants panel lists exactly one grant then zero, with one `grant/ended` reason `revoked`; steps 4 and 5 each render a prompt (DH-E-HUMAN-7; TC-24s) [proof: service:model-route-claude-code; deps: provided signed-in route plus service:chromium via `DSH_BROWSER`; `not run` when absent]
- [ ] Scenario: Replay evidence refused -- Given the fixture tree `testdata/closure/m3/real_model_replay/` whose DH-E-HUMAN-1 row reads `evidence: replay`, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>` runs, Then it reports "replay evidence cannot close a real-model row" (M3-C-6) [proof: golden; deps: committed fixture tree and `expected.golden`]

## Stage 5.10: Profile Egress Limited to Model Requests

### Implementation Steps
- [ ] impl.md 22.11 / DH-E-BUNDLE-3 (TC-24s): run `bundle_egress` against the composed `web` profile on `linux-scratch-home` with a real model session; every outbound connection is to the model route's hosts.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly

### Test Scenarios
- [ ] Scenario: Only model traffic leaves -- Given a scratch home under an egress recorder, When a real-model session with one tool call runs in Chromium, Then the recorded destinations are a subset of the model route's allowed hosts (TC-24s) [proof: service:linux-scratch-home; deps: provided, operator's WSL scratch home with egress capture plus `model-route-claude-code`]
- [ ] Scenario: Asset fetches stay local -- Given the same run, When the page's resource log is read, Then every asset URL is loopback (TC-24s) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]

## Stage 5.11: Firefox and Safari Checklist

### Implementation Steps
- [ ] impl.md 22.12 (TC-25m), last per tech-spec sec. 3.3 (after 22.1 and 22.2/22.3 and every Chromium row of 22.4..22.11): walk the written checklist (Stages 5.5..5.7 flows) in Firefox through `firefox-geckodriver` and record `manual`; record Safari `not run` (`macos-return-stage`). Step 22.12 stays open (M3-C-7).

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-event-stream-across-cut-park-and-restart
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-feature-lifecycle-reconnect-and-keyboard-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-widgets-and-appearance-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-transcript-and-streaming-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-approvals-grants-and-late-answers-with-a-real-model
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-profile-egress-limited-to-model-requests

### Test Scenarios
- [ ] Scenario: Firefox walk recorded manual -- Given Firefox with geckodriver on the lane machine, When the operator walks the checklist, Then the record holds a Firefox `manual` row with version and per-item result (TC-25m) [proof: service:firefox-geckodriver; deps: provided, operator's Firefox and geckodriver; `not run` when absent]
- [ ] Scenario: 22.12 stays open -- Given Firefox `manual` and Safari `not run`, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22` runs, Then the [firefox] rows are not passed and the [safari] rows are `not run`, so 22.12 is open (M3-C-7) [proof: golden; deps: committed live record; state-relative]

## Stage 5.12: DH-S-22 Record and M3 Closure

### Implementation Steps
- [ ] Fill `evidence/DH-S-22.md` for 22.1..22.12 with run links, browser versions, model ids, `evidence:` kinds and held-open reasons; `built-through` in `acceptance-index.yaml` advances only as `closure.Milestone.BuiltThrough` allows, which it does not while M3 is not reached.
- [ ] Run `harness-gate ready --story harness:DSH-M3 --stage DH-S-22` (acceptance stage, no `--built`) and `harness-gate milestone --story harness:DSH-M3`; update `evidence/closure.md` from their output: met rows, open rows (22.12, UICONV-1, H-list) and the declaration `M3 reached: no` while 22.12 is open (M3-DOD-7).
- [ ] Run `harness-gate records --story harness:DSH-M3` and tick impl.md pointer lines only for steps 22.1..22.11 whose rows the ready check accepts; 22.12 and DH-S-22 stay unticked.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-keyless-lane-on-a-clean-runner
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-transcript-and-streaming-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-approvals-grants-and-late-answers-with-a-real-model
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-profile-egress-limited-to-model-requests
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-firefox-and-safari-checklist

### Test Scenarios
- [ ] Scenario: Closure line follows the record -- Given the committed record with 22.12 open, When `harness-gate ready --story harness:DSH-M3 --stage DH-S-22` runs, Then it exits non-zero naming the 22.12 rows and DH-E-UICONV-1, so the status line stays `Closure status: open` and `harness-gate close --story harness:DSH-M3 --stage DH-S-22` refuses `not-yet-closed`, `harness-gate records --story harness:DSH-M3` exits 0 (the `M3 reached: no` declaration is valid shape), and `harness-gate milestone --story harness:DSH-M3` exits 1 printing `M3: REFUSED` with 22.12 and DH-E-UICONV-1 among its blockers -- milestone attainment is not claimed [proof: golden; deps: committed live record and index; state-relative]
- [ ] Scenario: Index not ahead of evidence -- Given `acceptance-index.yaml`, When the index check compares `built-through` with the records, Then no step past the last passed one is marked built [proof: golden; deps: committed index and records]
