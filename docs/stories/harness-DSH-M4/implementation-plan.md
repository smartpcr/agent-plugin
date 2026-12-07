---
title: "dsh M4 -- parity on the main paths, first public release"
storyId: "harness:DSH-M4"
---

> **Livedoc.** This plan tracks M4 of `dsh` (impl.md stages DH-S-23 to DH-S-48, 225 steps) as checkboxes; a box is ticked only when its commit has landed and its proof is green. The authority is [docs/harness/impl.md](../../harness/impl.md); requirements, owner decisions D-1..D-7 and constraints M4-C-* are in [tech-spec.md](tech-spec.md); components C87..C160, invariants INV-1..INV-16 and the Test & Environment Contract (TEC, rows TC-01..TC-58) are in [architecture.md](architecture.md); scenario text is in [e2e-scenarios.md](e2e-scenarios.md). This plan names steps and proofs; it does not restate those documents.
>
> **Conventions used by every stage.**
>
> - Step text starts with the impl.md step number (`23.1`) and the deliverable (`DH-D-LLM-4`); commit subjects use the same number (DC-1). Every step that adds code also adds its local tests and keeps the gate (`tools/harness-gate`, lanes `lanes/win.ps1` and `lanes/wsl.sh`) green at 85% per package with no baseline (M4-C-22).
> - Proof tags follow architecture.md TEC-1: `in-process` (no I/O), `golden` (committed `testdata/` bytes through `internal/testkit/golden`, regenerated only with `-update` in the same reviewed commit), `service:<name>` (an ephemeral service of TEC-2 started by the test itself, or a provided service of TEC-3 proven by a preflight that FAILS the row when it fails), `lab` (a machine outside the gate). Any scenario that asserts persisted state uses `golden` or `service:*`, never `in-process`.
> - Venues: `gate` closes a build step; `browser-lane` (`.github/workflows/harness-browser-lane.yml`, `service:chromium`) is a required second half for every UI step of DH-S-40..45 and is never satisfied on the gate or by the stub browser (TEC-5 rule 7); `guarded` batches run on scratch homes, repositories and accounts with a before-and-after listing (M4-C-5); `acceptance` runs are DH-S-32, -39, -48.
> - macOS and Safari rows are recorded `not run (macos-return-stage)` -- excluded, never pass, never skip (D-2, M4-C-3, INV-15). A required row whose service is missing records `fail (preflight: <service>)` and keeps its stage open (TEC-5 rule 3, M4-DOD-3).
> - Credentials: the gate, every guarded batch and DH-S-48 are keyless (signed-in route `claude-session` / `copilot-session`, or `llm/replay` on the gate). Only DH-S-32 and DH-S-39 runs may use an owner run-time key, recorded as `owner-runtime-key` and never stored (D-3, M4-C-4). Replay never passes a real-model row (M4-C-20).
> - Evidence: each stage writes `docs/stories/harness-DSH-M4/evidence/DH-S-<n>.md` (EV-7 fields) and updates `test/harness/acceptance-index.yaml`; `built-through` advances only when true (M4-DOD-8).
> - Slices (D-6): M4-SL-1 = Phases 2-5 (DH-S-23..32), M4-SL-2 = Phases 6-7 (DH-S-33..39), M4-SL-3 = Phases 8-10 (DH-S-40..48). Slices group work only; a stage starts when its own dependencies hold.

# Phase 1: M4 Entry and Gate Scaffolding

## Dependencies
- _none -- start phase_

## Stage 1.1: Entry Verification and Evidence Scaffolding

### Implementation Steps
- [ ] Extend `tools/harness-gate/closure/entry.go` with the impl.md entry line of each stage DH-S-23..DH-S-48 (for example DH-S-23 needs DH-S-16 built; DH-S-27 needs DH-S-26 and DH-S-13, plus DH-S-21 and DH-S-24 for 27.8) and rule M4-C-1 / D-1: a scored run of DH-S-32, DH-S-39 or DH-S-48 is refused while DH-S-22 has no closed `ClosureRecord` (step 22.12 open, M4-I-1); cover it in `entry_test.go`.
- [ ] Add the result value `not run (macos-return-stage)` to `tools/harness-gate/closure/record.go`; teach `closure.go` that such a row is excluded (does not block closure), that a macOS or Safari row recorded `pass` or `skip` fails the check (INV-15), and that `skip` is rejected on every row in favour of `fail (preflight: <service>)` (TEC-5 rule 3, M4-DOD-3).
- [ ] Add the M4 held-open register to `tools/harness-gate/closure/obligations.go`: closing steps 23.13 (H-2, H-3, H-5), 25.8 (H-6), 29.7 (H-10), 30.7 (H-1, H-4), 34.8 (H-9, H-12), 36.5 (H-11), 41.10 (H-8), 43.2 (H-22); opening steps 35.6 (H-15), 42.7 (H-20), 43.6 (H-16, H-17), 44.4 (H-18) (M4-DOD-6).
- [ ] Extend `test/harness/acceptance-index.yaml` with entries for all 26 stages DH-S-23..DH-S-48 (status `open`, guarded batch ids, the sec. 7.5 scenario list of DH-S-32, -39, -48), keeping the reserved entries for DH-S-23, -27, -32, -35, -39, -48 and leaving `built-through: DH-S-11` untouched (M4-I-9); extend `tools/harness-gate/acceptance/index.go` validation for the new ids.
- [ ] Create `docs/stories/harness-DSH-M4/evidence/README.md` with the EV-7 record template (source commit, build identity, environment, commands, run ids, results, cleanup proof, credential kind) and a per-stage table of the impl.md sec. 9.1 unconfirmed defaults that must carry an owner answer before the stage starts (M4-C-10).
- [ ] Create `docs/stories/harness-DSH-M4/evidence/enabling-table.md` with the M4-DIS-1..M4-DIS-8 rows of tech-spec sec. 4.4 prefilled and one `pending` row per feature and platform (Linux, Windows; macOS fixed to `disabled (D-2)`) (M4-DOD-7).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Acceptance run refused before M3 closes -- Given an in-memory closure fixture in which DH-S-22 has step 22.12 open and DH-S-16 is built, When the entry check evaluates a scored DH-S-32 run and a DH-S-23 build start, Then DH-S-32 is refused with a message naming DH-S-22 and step 22.12, and DH-S-23 is admitted [proof: in-process; deps: none -- fixture records built in memory]
- [ ] Scenario: macOS row label enforced -- Given in-memory records for a stage with one macOS row `pass`, one macOS row `not run (macos-return-stage)` and one Linux row `skip`, When the closure check runs, Then it reports the macOS `pass` as an INV-15 violation and the Linux `skip` as a TEC-5 rule 3 violation, and the `not run (macos-return-stage)` row alone does not hold the stage open [proof: in-process; deps: none]
- [ ] Scenario: Index carries every M4 stage -- Given the committed `test/harness/acceptance-index.yaml`, When `go test ./tools/harness-gate/acceptance/...` loads it, Then exactly 26 entries DH-S-23..DH-S-48 exist with status `open`, the DH-S-32/-39/-48 lists hold 17, 44 and 40 scenario ids, and `built-through` still reads `DH-S-11` [proof: golden; deps: committed index file in the repository, read by the test]
- [ ] Scenario: Held-open register is complete -- Given the obligations table, When the register test enumerates it, Then H-1..H-6, H-8..H-12 and H-22 each name exactly one closing step and H-15..H-18 and H-20 each name an opening step and the closing M5 step (50.8 or 52.13) [proof: in-process; deps: none]

## Stage 1.2: Boundary Rules and Cross Build Matrix

### Implementation Steps
- [ ] Extend `src/harness/internal/archtest/rules.go` with architecture.md sec. 3.4 rule 1 (one importer per foreign protocol): `mcp-go` only in `connect/mcp/conn`, `acp-go-sdk` only in `wire/acpwire`, `coder/websocket` only in `host/wsconn`, `creack/pty` only in `world/proc`, `go-keyring` only in `human/secret/keychain`, `yamux` only in `world/ssh`; each rule is active before its module enters `go.mod`, so the first import lands under it.
- [ ] Add sec. 3.4 rules 2 and 3 to `archtest`: tool bodies are reachable from `tools/endpoint`, `connect/mcp`, `wire/plugin`, `delegate/workflow` and `delegate/subagent/tools` only through `tools.Service.Call` (INV-1), and no type of the `tools/endpoint` token table appears in `session/event`, `session/store` or `storage/*` (INV-2).
- [ ] Extend the cross-compile gate in `tools/harness-gate/gates.go` so that `CGO_ENABLED=0 go build ./cmd/dsh` runs for linux, windows and darwin on amd64 and arm64 and additionally fails, naming the package, when `go list -deps -f '{{.ImportPath}} {{.CgoFiles}}'` reports a cgo file in `dsh`'s graph (INV-13, M4-C-2, fact F-3).
- [ ] Add a `go list -deps ./cmd/dsh` rule that fails if any `github.com/gohugoio/hugo` package is reachable from `dsh` (C158 stays in the tools module, TC-39).

### Dependencies
- phase-m4-entry-and-gate-scaffolding/stage-entry-verification-and-evidence-scaffolding

### Test Scenarios
- [ ] Scenario: Second importer of a foreign protocol rejected -- Given an archtest fixture package graph in `archtest/testdata` where `world/terminal` imports `github.com/creack/pty`, When the rule set runs, Then exactly one violation names `world/terminal` and rule "one importer"; the committed tree yields none [proof: in-process; deps: none -- import graph from committed fixture loaded in memory]
- [ ] Scenario: Release targets build without cgo -- Given the repository at HEAD, When the cross-compile gate runs on both lanes, Then six `CGO_ENABLED=0` builds of `cmd/dsh` succeed and the cgo-file listing is empty [proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain already on `win.ps1` and `wsl.sh`]
- [ ] Scenario: Hugo never linked into dsh -- Given a scratch module in `t.TempDir()` whose `main` imports a Hugo package, When the dependency rule runs against it, Then it fails naming the Hugo import path; against `src/harness/cmd/dsh` it passes [proof: service:go-toolchain; deps: go-toolchain for `go list -deps`; filesystem via `t.TempDir()`]

# Phase 2: Core Session and Context Parity

## Dependencies
- phase-m4-entry-and-gate-scaffolding

## Stage 2.1: Keyed Providers Catalogue and Default Model

### Implementation Steps
- [ ] 23.1 DH-D-LLM-4 (part 1, C87): add the model catalogue to `internal/llm` (route id, wire protocol, context window, image budget, price, display name per the owner's M4-C-10 answer) and exact-id route validation `Catalogue.Lookup`, used later by 23.13 (H-2, H-5).
- [ ] 23.1 DH-D-LLM-4 (part 2): add one keyed driver package per remaining wire protocol of `areas/llm.md` under `internal/llm/provider/<wire>`, registered in `llm/routes.go`; the key is read through `human/secret` by reference only and never enters a log, record or child environment (SP-11).
- [ ] 23.1 test support: add an `httptest` fake provider per wire to `internal/testkit/model` (streaming, tool call, error and retry frames) so every driver is proven on `service:loopback-http` (TC-01).
- [ ] 23.2 DH-D-STORAGE-4 (C88): add image admission to `internal/storage/attachments` -- fixed limits on bytes, dimensions and decoded pixels, accepted formats, downscale, one stored form, referenced once; add an archtest rule that it is the only decoder of untrusted images.
- [ ] 23.3 DH-D-AGENT-8 and 23.4 DH-D-AGENT-9 (C89): default-route resolution per session in `internal/agent` with the saved default in `storage/settings`; standing agents declared in `boot/config` and registered at boot.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Route validated by exact id -- Given a catalogue holding `vendor/model-a` and `vendor/model-a-mini`, When `Lookup("vendor/model-a")`, `Lookup("vendor/model-")` and `Lookup("VENDOR/model-a")` run, Then only the first resolves and the others return the typed `unknown-route` error [proof: in-process; deps: none]
- [ ] Scenario: Every keyed wire streams a tool call -- Given one fake provider per wire started with `httptest` and a recorded turn that ends in a tool call, When each driver runs the turn, Then the normalized stream frames equal `testdata/llm/<wire>-toolcall.golden` and the fake saw the key only in its auth header [proof: service:loopback-http; deps: `httptest` servers started and closed by the test]
- [ ] Scenario: Hostile image refused, valid image stored once -- Given a decompression-bomb PNG and a 4000x3000 JPEG from `testkit/corpus`, When both are admitted into a temp home, Then the PNG is refused with `image-too-large` before full decode and the JPEG is stored once, downscaled, with bytes equal to the committed golden blob [proof: golden; deps: committed `testdata/attachments/*.golden` blob; `t.TempDir()` home]
- [ ] Scenario: Saved default model survives restart -- Given a temp home where the user saved `vendor/model-a` as default, When the store is closed and a fresh agent is created after reopening, Then the agent resolves `vendor/model-a`; with no saved default it resolves the catalogue default [proof: service:sqlite-embedded; deps: modernc SQLite in-process on a `testkit/temphome` home]

## Stage 2.2: Message Projections Fork and Log Only Hand Off

### Implementation Steps
- [ ] 23.5 DH-D-SESSION-6 (C90): add pure, versioned message projections to `internal/session/views` so features change what the model sees without rewriting the log; projection version is recorded on each request.
- [ ] 23.6 DH-D-SESSION-7 (C90): fork any stored session at any event in `internal/session/store` with a lineage header (fields per the owner's M4-C-10 answer) and typed node rewrites in `session/event` for later use by compaction (C103, C104).
- [ ] 23.7 DH-D-STORE-11 (C91): add the log-only request table to `session/store`; a non-holder process inserts a log-only change, the lease holder applies it exactly once and marks it applied in the same transaction.
- [ ] 23.8 DH-D-SESSION-9 (C91): expose `RecordLogOnly` on a session this process does not drive, routed through the 23.7 table when another process holds the lease and applied directly when no holder exists.
- [ ] Extend `internal/testkit/launcher` with a two-process helper that starts two `dsh` processes on one temp home for TC-02 tests.

### Dependencies
- phase-core-session-and-context-parity/stage-keyed-providers-catalogue-and-default-model

### Test Scenarios
- [ ] Scenario: Fork keeps the parent prefix byte-identical -- Given a recorded 40-event session on a temp home, When it is forked at event 17, Then the child's first 17 stored events equal the parent's byte for byte, the child header names parent id and event 17, and the parent's rows are unchanged after close and reopen [proof: service:sqlite-embedded; deps: modernc SQLite on a `t.TempDir()` home]
- [ ] Scenario: Log-only change applied exactly once across processes -- Given two `dsh` processes on one temp home where process A holds session S, When process B records three log-only changes and A is killed and restarted mid-apply, Then S's log contains each change exactly once in submission order and the request table shows three applied rows [proof: service:dsh-process; deps: `testkit/dshbin` builds `dsh`, `testkit/launcher` starts both processes on a temp home with modernc SQLite]
- [ ] Scenario: Projection is pure and versioned -- Given a fixed event list, When projection v1 runs twice and v2 runs once, Then both v1 outputs are equal to `testdata/views/projection-v1.golden`, v2 equals its own golden, and neither run wrote to the store fake [proof: golden; deps: committed projection goldens]

## Stage 2.3: Search Listing Export and Retention

### Implementation Steps
- [ ] 23.9 DH-D-VIEW-6 (C92): add `internal/session/search` with the `search_docs` table and the `event_fts` stock FTS5 virtual table, CJK text prepared in Go, ranked and literal modes, keyset paging; index writes happen in the append transaction so every process sees them.
- [ ] 23.10 DH-D-VIEW-7 (C93): add `list_workspace` and `list_session` tools in `internal/session/query/tools`, bounded by page size and scoped to the caller's principal.
- [ ] 23.11 DH-D-VIEW-8 (C94): add `internal/session/transcript` with `WriteArchive` and `WriteTranscript` exporting committed events only (owner default M4-C-10) and quote recognition.
- [ ] 23.12 DH-D-STORAGE-9 (C95): add `internal/storage/retention` (and `util/retain`) that walks every reference kind -- attachments, blobs, spill files, fork parents, task lists -- before removing an unreferenced or expired item.

### Dependencies
- phase-core-session-and-context-parity/stage-message-projections-fork-and-log-only-hand-off

### Test Scenarios
- [ ] Scenario: FTS5 search finds CJK and Latin text in a second process -- Given a temp home where process A appends events containing a Chinese sentence and "rollback plan", When process B searches both in ranked and literal mode, Then each query returns the event id and `CREATE VIRTUAL TABLE ... USING fts5` succeeded on both lanes without loading an extension [proof: service:sqlite-embedded; deps: modernc SQLite v1.62.0 (FTS5 compiled in) on a temp home, both gate lanes]
- [ ] Scenario: Export bytes stable -- Given a recorded session with tool calls and a quoted message, When `WriteArchive` and `WriteTranscript` run, Then their bytes equal `testdata/transcript/archive.golden` and `transcript.golden` and uncommitted drafts are absent [proof: golden; deps: committed transcript goldens]
- [ ] Scenario: Retention keeps referenced blobs only -- Given a temp home with one blob referenced by an attachment, one by a fork parent and one unreferenced past expiry, When retention runs, Then only the unreferenced blob file and row are removed and the store reopens consistent [proof: service:sqlite-embedded; deps: modernc SQLite plus `t.TempDir()` blob directory]
- [ ] Scenario: Listing is bounded and scoped -- Given an in-memory query fake holding 300 sessions for two principals, When `list_session` runs for principal A with page size 50, Then it returns 50 of A's sessions and a cursor, and none of B's [proof: in-process; deps: none]

## Stage 2.4: Proxy Egress Census and Time Rules

### Implementation Steps
- [ ] 23.15 DH-D-UTIL-9 (C96, register U-K2-2): add the OS-settings proxy reader to `internal/util/egress` (Windows WinINET settings; Linux environment and desktop settings) behind a reader seam so tests inject settings.
- [ ] 23.16 DH-D-UTIL-10 (C96, register U-K2-3): extend `internal/archtest/egress.go` into a census of every package in `dsh` that can open a connection, compared with `go list -deps ./cmd/dsh`; the census list is a golden reviewed on change (INV-8).
- [ ] 23.17 DH-D-UTIL-11 (C96): add `internal/util/caltime` and `internal/util/recur` giving one meaning to instants and recurrence rules (zone database fallback, DST gaps and overlaps), used by schedules in 30.1.

### Dependencies
- phase-core-session-and-context-parity/stage-keyed-providers-catalogue-and-default-model

### Test Scenarios
- [ ] Scenario: Census equals the dial-capable dependency set -- Given HEAD, When the census test lists packages in `go list -deps ./cmd/dsh` that import `net`, `net/http` or `crypto/tls`, Then the list equals `testdata/egress/census.golden` and a package added without a census entry fails naming it [proof: golden; deps: committed census golden; service:go-toolchain for `go list` on both lanes]
- [ ] Scenario: Proxy set only in OS settings is used -- Given a fake settings reader returning `http://proxy.test:3128` and an empty environment, When the egress dialer resolves a route to `api.example.test`, Then the proxy URL is chosen and the bypass list exempts `localhost` [proof: in-process; deps: none -- settings reader seam]
- [ ] Scenario: Recurrence across a DST gap has one meaning -- Given rule "daily 02:30" in `America/New_York` and a fake clock at the spring-forward date, When the next three occurrences are computed, Then the gap day yields 03:30 local per the stated rule and the other days 02:30 [proof: in-process; deps: none -- embedded zone data]

## Stage 2.5: Provider Held Open Closure and Storage Guarded Batch

### Implementation Steps
- [ ] 23.13 close H-2 and H-3: `internal/wire/sdkserver` validates a route by exact id against the C87 catalogue and admits inline images through `storage/attachments` (C88); un-skip the waiting DH-D-SDK-4 local tests.
- [ ] 23.13 close H-5: `internal/host/conversation` and `PUT /sessions/{sid}/model` serve the full catalogue; un-skip the waiting DH-D-API-5 local tests; mark H-2, H-3, H-5 closed in the register.
- [ ] 23.14 guarded batch: add the `DH-E-STORAGE-2` runner under `tools/harness-gate/guarded` (scratch home from `testkit/temphome`, before-and-after listing, crash by process kill, restart, collection, forked-parent delete) and its entry in `harness-scenarios.yml`.
- [ ] Record DH-S-23 evidence in `evidence/DH-S-23.md` (gate run ids on both lanes, 23.14 guarded record, owner answers for fork header fields, provider names, export of committed events) and set DH-S-23 `built` in the acceptance index.

### Dependencies
- phase-core-session-and-context-parity/stage-keyed-providers-catalogue-and-default-model
- phase-core-session-and-context-parity/stage-message-projections-fork-and-log-only-hand-off
- phase-core-session-and-context-parity/stage-search-listing-export-and-retention
- phase-core-session-and-context-parity/stage-proxy-egress-census-and-time-rules

### Test Scenarios
- [ ] Scenario: SDK refuses an inexact route and admits an inline image -- Given `dsh` serving the SDK over stdio on a temp home, When a client starts a session with route `vendor/model-` and then with `vendor/model-a` plus a 2 MB inline PNG, Then the first fails with `unknown-route` and the second session's stored attachment row references one blob [proof: service:dsh-process; deps: `testkit/dshbin` binary with modernc SQLite on a temp home]
- [ ] Scenario: Web host serves the catalogue -- Given `dsh web` on loopback with two catalogue routes, When `GET` on the model list and `PUT /sessions/{sid}/model` with an unknown id run, Then the list equals the catalogue and the `PUT` returns 400 naming the id [proof: service:dsh-process; deps: real `dsh web` on a loopback port, `service:loopback-http` client]
- [ ] Scenario: Guarded DH-E-STORAGE-2 on a scratch home -- Given a scratch home and a session with an attachment and a forked child, When the guarded runner kills `dsh` mid-write, restarts it, runs collection and deletes the forked parent, Then the attachment is readable, the child still opens, and the after-listing differs from the before-listing only by the run's own rows [proof: service:dsh-process; deps: guarded venue, scratch home created by `testkit/temphome`, operator triggers `harness-scenarios.yml` batch 23.14]

## Stage 2.6: File Features Task List and Loop Reminders

### Implementation Steps
- [ ] 24.1 DH-D-FS-5 (C97): read-before-edit in `internal/world/fs` -- every read logs an observation; the optional policy refuses an edit of a file whose current bytes were not observed.
- [ ] 24.2 DH-D-FS-7 and 24.3 DH-D-FS-10 (C97): `read_image` through `storage/attachments` admission, and `present` with the file-reference prompt section in `tools/prompt`.
- [ ] 24.4 DH-D-FS-9 (C98): changed files of a turn from the `git` binary through `world/subprocess`, recorded durably as a turn event (proposed `world/fs/changes`).
- [ ] 24.5 DH-D-TOOLS-7 (C99): loop detection in `internal/tools` (repeated identical calls), an injected reminder and a stop after the configured count.
- [ ] 24.6 DH-D-TOOLS-8 (C100): the model-owned task list as a fold in `internal/tools/items`, shown in the transcript; record `evidence/DH-S-24.md`.

### Dependencies
- phase-core-session-and-context-parity/stage-provider-held-open-closure-and-storage-guarded-batch

### Test Scenarios
- [ ] Scenario: Edit refused without a fresh read -- Given a temp workspace with `a.txt` and the policy on, When the model edits `a.txt` without reading it, then reads it, an outside writer changes it, and the model edits again, Then both edits are refused with `not-observed` / `changed-since-read` and a read followed by an edit succeeds [proof: service:tempfs; deps: `t.TempDir()` workspace]
- [ ] Scenario: Changed files recorded from real Git -- Given a temp Git repository with a committed file, When a turn modifies one file and adds one, Then the turn's changed-files event lists exactly those two paths with statuses `M` and `A` and survives store reopen [proof: service:git; deps: the lane's `git` binary on a `t.TempDir()` repository, modernc SQLite for the event]
- [ ] Scenario: Repeating agent reminded then stopped -- Given a scripted model that repeats one identical tool call, When the loop runs, Then a reminder is injected at the configured threshold and the turn stops with reason `loop-detected` at the stop count [proof: in-process; deps: none -- `testkit/model` scripted responses]
- [ ] Scenario: Task list fold survives reopen -- Given a session where the model adds three tasks and completes one, When the store is closed and reopened, Then the folded list has three items with one `done` and the stored events are unchanged [proof: service:sqlite-embedded; deps: modernc SQLite on a temp home]

## Stage 2.7: Clock Mentions Compaction and Pruning

### Implementation Steps
- [ ] 25.1 DH-D-CONTEXT-3 (C101): `internal/context/clock` adds time and zone to the request; terminal location stays off by default (owner answer, M4-C-10).
- [ ] 25.2 DH-D-CONTEXT-4 (C102): `context/fileref` and `context/sessionref` resolve file and session mentions under the caller's principal.
- [ ] 25.3 DH-D-CONTEXT-5 (C103): `context/compact`, `compact/basic` and `compact/recall` summarise once when the window nears its limit, appending a `CompactionGroup` over drafts and never deleting a node (INV-10).
- [ ] 25.4 DH-D-CONTEXT-6 (C104): `compact/prune` and `compact/imageoffload` reduce oversized tool output and old images without a model call, through the 23.6 typed rewrites.
- [ ] 25.5 DH-D-CONTEXT-7 (C105): `compact/command` registers `/compact` in the HUMAN-6 command registry for UI, SDK and CLI.

### Dependencies
- phase-core-session-and-context-parity/stage-file-features-task-list-and-loop-reminders

### Test Scenarios
- [ ] Scenario: Compaction preserves every stored row -- Given a recorded session on a temp home whose stored event rows are dumped, When compaction runs, the store is closed and reopened, Then every pre-compaction row is present byte-identical, only new `CompactionGroup` rows were added, the surface view hides the shadowed nodes and the full log view does not (TC-07, INV-10) [proof: service:sqlite-embedded; deps: modernc SQLite in-process on a `t.TempDir()` home, recorded model via `testkit/model`]
- [ ] Scenario: Request rebuilt after compaction is stable -- Given the same recorded session, When the next request is built after compaction, Then it equals `testdata/compact/request-after.golden` [proof: golden; deps: committed request golden]
- [ ] Scenario: Summarised once under pressure -- Given a fake window of 8000 tokens and a session at 7600, When two turns run, Then exactly one compaction model call occurs and the second turn proceeds without another [proof: in-process; deps: none -- scripted model and fake token counter]
- [ ] Scenario: Mention of another principal's session refused -- Given sessions of principals A and B in a query fake, When A mentions B's session, Then resolution fails with `not-visible` and nothing of B's content enters the request [proof: in-process; deps: none]

## Stage 2.8: Skills and Skill Catalogue

### Implementation Steps
- [x] 25.6 DH-D-CONTEXT-8 (C106): `internal/context/skill` and `skill/fsprovider` discover skills from the project, the user and the binary and merge them with stated precedence; the plugin and Office provider seams exist but return nothing until 34.8 (H-12) and 36.5 (H-11).
- [x] 25.7 DH-D-CONTEXT-9 (C107): `context/skill/tool` exposes the skill catalogue in context and loads one skill with a tool call.
- [ ] 25.8 close H-6: `completions/skill` in DH-D-API-5 answers from the catalogue; un-skip its waiting tests; mark H-6 closed; record `evidence/DH-S-25.md` and set DH-S-24 and DH-S-25 `built`.

### Dependencies
- phase-core-session-and-context-parity/stage-clock-mentions-compaction-and-pruning

### Test Scenarios
- [ ] Scenario: Project skill overrides user and binary skill -- Given a temp project and user directory each holding skill `review` and a binary skill `review`, When the catalogue is built, Then one `review` entry is listed with source `project` and the others are reported shadowed [proof: service:tempfs; deps: `t.TempDir()` skill directories]
- [ ] Scenario: Skill completion served by the web host -- Given `dsh web` on a temp home with two project skills, When the browser API requests `completions/skill?q=re`, Then the response lists the matching skill with its source [proof: service:dsh-process; deps: real `dsh web` on loopback, `service:loopback-http` client]
- [ ] Scenario: Model loads a skill by tool -- Given a scripted model that calls the skill tool for `review`, When the turn runs, Then the skill body enters the next request once and the tool result names the source [proof: in-process; deps: none -- in-memory catalogue]

# Phase 3: Jobs Terminals and Execution Worlds

## Dependencies
- phase-m4-entry-and-gate-scaffolding

## Stage 3.1: Jobs Registry and Host Exit Settlement

### Implementation Steps
- [ ] 26.1 DH-D-JOBS-1 (C108): add `internal/delegate/jobs` and `jobs/local` -- one registry of long-running work with a job record, a bounded chunk ring with `Peek`/`Commit`, deadlines and caps (owner answer, M4-C-10).
- [ ] 26.2 DH-D-JOBS-2 (C108): every job writes a start and an end event to its session's log; on open after a crash the registry settles unfinished jobs with end reason `host-exit` (jobs end with the host, M4-C-10).
- [ ] 26.3 DH-D-JOBS-3 (C108): `delegate/jobs/tools` (read, list, stop) and `delegate/steer`; the model is told through the inbox when a job finishes.
- [ ] Record `evidence/DH-S-26.md` part 1 (jobs) with the gate run ids.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Chunk ring stays bounded -- Given a ring of 64 KiB and a job writing 5 MiB, When a reader peeks and commits in steps, Then memory stays within the bound, dropped ranges are reported as a gap marker and no committed chunk is returned twice [proof: in-process; deps: none]
- [ ] Scenario: Host kill settles the job end -- Given a `dsh` process on a temp home running a 60-second job, When the process is killed and a new process opens the home, Then the session log holds the job's start and exactly one end event with reason `host-exit` [proof: service:dsh-process; deps: `testkit/dshbin` and `testkit/launcher` on a temp home with modernc SQLite]
- [ ] Scenario: Model notified on job finish -- Given a registry with a fake clock and a job that finishes, When the driver's next turn starts, Then exactly one `job-finished` inbox message for that job id is delivered [proof: in-process; deps: none]

## Stage 3.2: Tool Endpoint and Tool Command Line

### Implementation Steps
- [x] 26.4 DH-D-TOOLS-4 (C109): add `internal/tools/endpoint` -- a Unix socket per process (loopback with a per-process secret on Windows), one JSON-RPC request per connection, in-memory call tokens bound to the hosting call, outcomes `ok` .. `unavailable`; every call enters `tools.Service.Call` (INV-1, INV-2).
- [x] 26.5 DH-D-CLI-6 (C110): add `internal/cli/toolcmd` with `dsh tool call|list|describe`, a JSON-pointer result selector and outcome-to-exit-code mapping.
- [x] 26.6 DH-D-PTC-1 (C111): add `internal/program` with `AllowScriptCalls` and `ScriptLimits()` and the generated prompt contract for script-calling mode; no `run_in_background` field exists in any schema (INV-11, M4-C-8).
- [ ] Record `evidence/DH-S-26.md` part 2 and set DH-S-26 `built`.

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-jobs-registry-and-host-exit-settlement

### Test Scenarios
- [x] Scenario: Script calls a tool through its own binary -- Given `dsh headless` on a temp home whose shell tool runs `dsh tool call read_file --arg path=a.txt`, When the turn runs, Then the call is logged once as an endpoint call, its result reaches the script, and `dsh tool list` exits 0 listing the preset's tools (TC-10) [proof: service:dsh-process; deps: `testkit/dshbin` binary, temp home, `t.TempDir()` workspace]
- [x] Scenario: Token dies with its hosting call -- Given a shell tool call that leaks its token to a file, When the hosting call ends and a second process uses the token, Then the endpoint answers `token-rejected` and exit code maps to the documented value [proof: service:dsh-process; deps: real `dsh` binary and endpoint socket in `t.TempDir()`]
- [x] Scenario: Token never persisted -- Given a session that made ten endpoint calls on a temp home, When every table row and log file of the home is scanned for the token values captured in memory, Then no match is found (INV-2) [proof: service:sqlite-embedded; deps: modernc SQLite home scanned after close]
- [x] Scenario: Script-calling prompt contract stable -- Given the `script` preset switch on, When the prompt section is generated, Then it equals `testdata/program/contract.golden` and contains no `run_in_background` [proof: golden; deps: committed contract golden]

## Stage 3.3: Pseudo Terminals Screens and Persistent Shells

### Implementation Steps
- [ ] Add `github.com/creack/pty` v1.1.24 to `src/harness/go.mod` with the RM-10 comment pointing at `docs/harness/libs/node-pty.md`.
- [ ] 27.1 DH-D-EXEC-5 (C112): add `internal/world/proc` -- POSIX pty through `creack/pty`, Windows ConPTY and job object on `golang.org/x/sys/windows`, no cgo; spawning still goes through `world/subprocess` (SP-12).
- [ ] 27.2 DH-D-EXEC-6 (C113): add `internal/world/terminal/screen` -- the `Screen` interface, adapter answering terminal queries, text yield and a serializer that restores a browser view; serializer output is golden-tested.
- [ ] 27.3 DH-D-EXEC-7 (C114): add `internal/world/terminal` and `terminal/shellpty` -- owner-keyed registry, one pump per session, readiness tiers, `Attach` with bounded queues; terminals end with the host (M4-C-10).
- [ ] 27.4 DH-D-EXEC-10 (C115): persistent `bash` and `pwsh` tools in `internal/world/shellexec/tools` with a per-owner session and a call queue.

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-tool-endpoint-and-tool-command-line

### Test Scenarios
- [ ] Scenario: ConPTY session on native Windows -- Given the `win.ps1` lane (non-elevated, ConPTY available), When a terminal session runs `pwsh -NoProfile` and echoes `ready`, Then the screen text contains `ready`, a resize is reported to the child and closing the session leaves no child in the job object [proof: service:windows-host; deps: gate lane `win.ps1`, preflight `ver` and ConPTY probe]
- [ ] Scenario: POSIX pty session under WSL -- Given the `wsl.sh` lane, When `bash --noprofile` runs in a pty and prints `$TERM`, Then the screen shows the configured terminal type and `Attach` from a second reader receives the same frames [proof: service:linux-wsl; deps: gate lane `wsl.sh`]
- [ ] Scenario: Screen serializer restores a view -- Given a recorded byte stream with colour, cursor moves and an alternate screen, When it is fed to the screen and serialized, Then the output equals `testdata/screen/restore.golden` [proof: golden; deps: committed screen golden]
- [ ] Scenario: Persistent shell keeps state between calls -- Given a persistent `bash` session on WSL, When call 1 runs `cd /tmp && export X=1` and call 2 runs `pwd; echo $X`, Then call 2 prints `/tmp` and `1`, and a third queued call waits for the second [proof: service:linux-wsl; deps: gate lane `wsl.sh`]

## Stage 3.4: Seatbelt and Windows Restricted Token Backends

### Implementation Steps
- [x] 27.5 DH-D-SANDBOX-5 (C116): Seatbelt profile builder in `internal/world/sandbox/local` (darwin build tag); built and cross-compiled, profile text golden-tested; its run rows are `not run (macos-return-stage)` (D-2).
- [x] 27.6 DH-D-SANDBOX-6 (C117) part 1: add `internal/world/sandbox/winacl` with `CreateRestrictedToken` launch and an ACL grant journal table written before each grant is applied (INV-5).
- [x] 27.6 DH-D-SANDBOX-6 part 2: consent prompt for granting roots and `dsh sandbox prepare|status|cleanup` in `cmd/dsh` replaying the journal to undo every grant. (`status` stays the read-only probe report; the journal is listed by `dsh sandbox grants`.)
- [ ] 27.7 DH-D-SANDBOX-7 (C118): bind `tools.Service.EndpointDir()` into bwrap, Landlock, Seatbelt and restricted-token backends with network denial and home protection; every backend returns a typed denial report, closing debt `bash-sandbox.2` and `sandbox.3` (M4-C-19).

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-pseudo-terminals-screens-and-persistent-shells

### Test Scenarios
- [x] Scenario: Seatbelt profile text stable -- Given a policy with one writable root, network denied and the endpoint directory, When the darwin profile builder runs (as a pure function on any lane), Then the profile equals `testdata/sandbox/seatbelt.golden` [proof: golden; deps: committed profile golden]
- [ ] Scenario: ACL grant journalled before applied and undone -- Given the native Windows lane and a scratch directory, When a restricted-token run is prepared, the process is killed between journal insert and grant, and `dsh sandbox cleanup` runs, Then the journal row exists, the directory's ACL equals its pre-run ACL and the journal is empty after cleanup [proof: service:windows-host; deps: gate lane `win.ps1` non-elevated; modernc SQLite journal on a temp home]
- [ ] Scenario: Endpoint reachable, network denied inside bwrap -- Given the WSL lane with bwrap, When a confined script calls `dsh tool call list_session` and `curl http://1.1.1.1`, Then the tool call succeeds and the network attempt returns the typed `network-denied` report [proof: service:linux-wsl; deps: gate lane `wsl.sh` with `bwrap --version` preflight]

## Stage 3.5: Terminal and Windows Sandbox Guarded Batches

### Implementation Steps
- [ ] 27.8 guarded runner: add batch `27.8` to `tools/harness-gate/guarded` running `DH-E-FS-4`, `DH-E-CLI-1`, `DH-E-CLI-2`, `DH-E-VIEW-2` on scratch homes and scratch repositories on Linux and Windows; the macOS rows are written `not run (macos-return-stage)` (D-2).
- [ ] 27.9 guarded runner: add batch `27.9` running `DH-E-SANDBOX-4` on a scratch Windows account (roots, consent, journal, cleanup of ACL entries on the user's directories) with a before-and-after ACL listing.
- [ ] Record `evidence/DH-S-27.md` (both batches, before-and-after listings, owner answers for jobs and terminals ending with the host) and set DH-S-27 `built`.

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-seatbelt-and-windows-restricted-token-backends
- phase-core-session-and-context-parity/stage-file-features-task-list-and-loop-reminders

### Test Scenarios
- [ ] Scenario: Guarded 27.8 leaves the user's repository untouched -- Given a scratch home and scratch Git repository on each of Linux (WSL) and Windows, When the 27.8 batch runs its four scenarios, Then each records `pass` with a before-and-after listing whose only differences are the run's own files [proof: service:linux-wsl; deps: guarded venue on `wsl.sh` and `service:windows-host` on `win.ps1`, scratch homes and repositories created by the runner, operator triggers the batch]
- [ ] Scenario: Guarded 27.9 cleans every ACL entry -- Given a scratch Windows account with two user directories, When `DH-E-SANDBOX-4` grants roots, runs a confined command and `dsh sandbox cleanup` runs, Then the after-ACL listing equals the before-ACL listing [proof: service:windows-host; deps: guarded venue, scratch Windows account provided by the operator, preflight `whoami` not elevated]
- [ ] Scenario: macOS rows excluded, not skipped -- Given the 27.8 closure record, When the closure check reads it, Then the macOS rows carry `not run (macos-return-stage)` and DH-S-27 may be built with only Linux and Windows `pass` rows [proof: golden; deps: committed `evidence/DH-S-27.md` record parsed by `tools/harness-gate/closure`]

## Stage 3.6: Remote World over SSH

### Implementation Steps
- [ ] Add `github.com/hashicorp/yamux` v0.1.2 to `src/harness/go.mod` with its RM-10 comment (MPL-2.0, owner answer to the impl.md sec. 9.1 default, M4-C-10); the SSH transport is the operator's OpenSSH client, not `x/crypto/ssh`.
- [ ] 28.1 DH-D-SANDBOX-8 (C119): add `internal/world/ssh` (`ssh.Connection` = OpenSSH child through `world/subprocess` plus yamux) and `world/ssh/helper` (JSON-RPC streams); add `dsh ssh install` with host trust and receipts.
- [ ] 28.2 DH-D-SANDBOX-9 (C120): remote filesystem, process, terminal and sandbox providers behind the local seams of `world/fs`, `world/proc`, `world/terminal` and `world/sandbox`.
- [ ] Add the `service:fake-ssh` test executable to `internal/testkit` (pipes stdio to an in-process helper) for gate rows (TC-14).
- [ ] 28.3 guarded runner: batch `28.3` runs `DH-E-SANDBOX-6`, `DH-E-FS-5`, `DH-E-STORAGE-4` against the scratch account; record `evidence/DH-S-28.md` and set DH-S-28 `built`.

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-terminal-and-windows-sandbox-guarded-batches

### Test Scenarios
- [ ] Scenario: yamux streams over the fake ssh -- Given the fake `ssh` executable on PATH, When the connection opens three concurrent streams (fs read, process run, terminal), Then all three complete with correct bytes and closing the connection ends the helper [proof: service:fake-ssh; deps: test executable built by `testkit` into `t.TempDir()`]
- [ ] Scenario: Connection loss is typed -- Given a fake ssh that exits mid-stream, When a remote file read is in flight, Then the call fails with `connection-lost` and a reconnect opens a fresh helper [proof: service:fake-ssh; deps: same fake executable]
- [ ] Scenario: Guarded 28.3 against a scratch account -- Given an operator SSH host with a scratch account, When the 28.3 batch installs the helper, runs file tools remotely and kills the connection, Then the three scenarios record `pass` and the after-listing of the scratch account shows only the helper and the run's files [proof: service:ssh-scratch-account; deps: guarded venue, preflight `ssh -o BatchMode=yes host true` fails the row if unreachable]
- [ ] Scenario: Install receipt persisted -- Given `dsh ssh install` against the fake ssh on a temp home, When the home is closed and reopened, Then one receipt row names host, helper digest and time [proof: service:sqlite-embedded; deps: modernc SQLite temp home plus `service:fake-ssh`]

# Phase 4: Delegation Schedules and Workflows

## Dependencies
- phase-m4-entry-and-gate-scaffolding

## Stage 4.1: Subagent Lineage Limits and In Process Children

### Implementation Steps
- [ ] 29.1 DH-D-SUBAGENT-2 (C121): lineage ledger fold in `internal/delegate/subagent` -- the root's log records what ran, for whom and how it ended; unpublished children are deleted with their parent.
- [ ] 29.2 DH-D-SUBAGENT-3 (C121): depth, fan-out and total-work limits with the owner-confirmed slot defaults (M4-C-10); no remote child (NG-M4-9).
- [ ] 29.3 DH-D-SUBAGENT-4 (C122): `delegate/subagent/local` -- a child in this process, fresh or forked from a prefix (23.6), bound `Via` its creator with a sandbox cap no wider than the parent's.
- [ ] Land the M1-deferred `DH-T-SUBAGENT-3` and `DH-T-SUBAGENT-4` tests in `delegate/subagent`.

### Dependencies
- phase-core-session-and-context-parity/stage-provider-held-open-closure-and-storage-guarded-batch

### Test Scenarios
- [ ] Scenario: Fan-out limit refuses the extra child -- Given a limit of 3 concurrent children, When the root spawns 4, Then the fourth spawn returns `limit-fan-out` and the ledger records 3 running children [proof: in-process; deps: none]
- [ ] Scenario: Lineage survives restart -- Given a root with two finished children on a temp home, When the store is reopened, Then the ledger fold lists both children with their end reasons and the child sessions name the root [proof: service:sqlite-embedded; deps: modernc SQLite temp home]
- [ ] Scenario: Child sandbox capped by parent -- Given a parent with read-only policy, When a child requests write access, Then the child runs with the parent's read-only ceiling [proof: in-process; deps: none -- fake sandbox resolver]

## Stage 4.2: Agent Messaging Delegation Tools and Team Board

### Implementation Steps
- [ ] 29.4 DH-D-SUBAGENT-5 (C123): durable agent messages with source `agent-message`; wait, interrupt and list within a tree.
- [ ] 29.5 DH-D-SUBAGENT-6 (C124): `delegate/subagent/tools` -- one tool per target with route validation through the C87 catalogue; script access through `dsh tool call`.
- [ ] 29.6 DH-D-SUBAGENT-9 (C125): `teamBoard` fold (proposed `delegate/team`) with an owner principal as actor.
- [ ] 29.7 close H-10: `llm/replay` reads lineage and replays a recorded session with children (DH-D-UTIL-7); land the deferred `DH-T-SUBAGENT-14`; author `DH-E-SUBAGENT-7` text (runs at 54.7).
- [ ] Record `evidence/DH-S-29.md` and set DH-S-29 `built`.

### Dependencies
- phase-delegation-schedules-and-workflows/stage-subagent-lineage-limits-and-in-process-children

### Test Scenarios
- [ ] Scenario: Replay of a session with children matches -- Given a recorded root with two children, When `llm/replay` replays it keylessly, Then the replayed event stream equals `testdata/replay/children.golden` [proof: golden; deps: committed replay golden]
- [ ] Scenario: Message to a child survives host restart -- Given two `dsh` processes sequentially on one temp home, When the root messages a waiting child and the host is killed before delivery, Then after restart the child receives the message exactly once [proof: service:dsh-process; deps: `testkit/launcher` with modernc SQLite on a temp home]
- [ ] Scenario: Delegation tool refuses an unknown route -- Given the subagent tool for target `reviewer`, When called with route `vendor/none`, Then it returns `unknown-route` and no child is created [proof: in-process; deps: none]

## Stage 4.3: Durable Schedules and Delivery Authority

### Implementation Steps
- [ ] 30.1 DH-D-JOBS-4 (C126): `internal/delegate/schedule` with two schedule tables and `Resolve(committed, now)` over `util/recur` (23.17); caps per owner answer (M4-C-10).
- [ ] 30.2 DH-D-JOBS-5 (C126): per-occurrence claim with epoch fence, deterministic message id plus inbox dedup, and a receipt transaction so an occurrence is delivered once by one process (INV-4, `DH-T-JOBS-14`, `-15`, `-16`).
- [ ] 30.3 DH-D-JOBS-6 (C126): `schedule/tools` and `delegate/authority` -- the model manages schedules for its own session only.

### Dependencies
- phase-delegation-schedules-and-workflows/stage-agent-messaging-delegation-tools-and-team-board
- phase-jobs-terminals-and-execution-worlds/stage-tool-endpoint-and-tool-command-line

### Test Scenarios
- [ ] Scenario: Two instances race one occurrence -- Given two schedule service instances on one temp-home database file, When both claim the same due occurrence, Then one claim wins, the loser sees `claimed`, a stale-epoch receipt is refused and a dead claim is taken over after its lease (`DH-T-JOBS-14`) [proof: service:sqlite-embedded; deps: modernc SQLite file shared by two instances in one test, `t.TempDir()` home]
- [ ] Scenario: Fault between send and receipt delivers once -- Given a fault injected after send and before receipt, When a second instance resumes, Then the target's log has one message and the delivery table one row (`DH-T-JOBS-15`) [proof: service:dsh-process; deps: two `dsh` processes via `testkit/launcher` on one temp home]
- [ ] Scenario: Authority confines the model -- Given session A's schedule tool, When it tries to create a schedule targeting session B, Then it is denied `authority/other-session` [proof: in-process; deps: none]

## Stage 4.4: Goals Plan Mode and Schedule Guarded Batch

### Implementation Steps
- [ ] 30.4 DH-D-JOBS-7 (C127): goal fold and service in `internal/delegate/goal` with `goal/tools` and `goal/command`.
- [ ] 30.5 DH-D-JOBS-8 (C127): `goal/rounds` driver -- armed goals continue round by round as inbox messages (never a second driver) with a fence, a budget and a recorded stop reason.
- [ ] 30.6 DH-D-JOBS-9 (C128): `internal/delegate/plan` -- plan fold, executor guard denying effectful tools `plan/read-only` (also through `dsh tool call`), commands only under the read-only ceiling, exit through a typed review interaction; a child inherits the mode (INV-16, M4-C-9, `DH-T-JOBS-26..28`).
- [ ] 30.7 close H-1 and H-4: `wire/sdkserver` activates a session for a due schedule and run results report the goal stop reason (DH-D-SDK-4, DH-D-SDK-5); un-skip waiting tests.
- [ ] 30.8 guarded runner: batch `30.8` runs `DH-E-JOBS-2` (two real processes deliver a due schedule once) on a scratch home; record `evidence/DH-S-30.md` and set DH-S-30 `built`.

### Dependencies
- phase-delegation-schedules-and-workflows/stage-durable-schedules-and-delivery-authority
- phase-jobs-terminals-and-execution-worlds/stage-seatbelt-and-windows-restricted-token-backends

### Test Scenarios
- [ ] Scenario: Plan mode denies effects in the executor -- Given plan mode `enforced` and a fake sandbox resolver, When the model calls `write_file` directly and through `dsh tool call`, and a command that needs write access, Then all three are denied `plan/read-only`; with mode `guidance` nothing is denied; a child inherits `enforced` and has no exit tool [proof: in-process; deps: none -- fake resolver]
- [ ] Scenario: Read-only ceiling holds on real backends -- Given plan mode on both gate lanes, When a command writes into the workspace, Then the write fails on bwrap (WSL) and on the restricted token (Windows) [proof: service:linux-wsl; deps: `wsl.sh` lane and `service:windows-host` on `win.ps1`]
- [ ] Scenario: Goal stops for a recorded reason -- Given an armed goal with a budget of 3 rounds and a fake clock, When rounds run without meeting the goal, Then exactly 3 rounds run and the SDK run result carries stop reason `budget` [proof: in-process; deps: none]
- [ ] Scenario: Guarded DH-E-JOBS-2 delivers once -- Given a scratch home and two real `dsh` processes, When a schedule falls due, Then the target session's log contains exactly one message and the delivery table one row, recorded with a before-and-after listing [proof: service:dsh-process; deps: guarded venue, scratch home, operator triggers batch 30.8]

## Stage 4.5: Foreground Workflows

### Implementation Steps
- [ ] 31.1 DH-D-PTC-2 (C129): `internal/delegate/workflow/engine` runs a workflow as one supervised, sandboxed process through `world/subprocess`, with a stop ladder; the orchestration script receives the hosting call's token, revoked by `Run.RevokeScriptEnv()` on stop and when the `workflow` call leaves execution (INV-11).
- [ ] 31.2 DH-D-PTC-3 (C129): `workflow.runs` fold with the four v1 event types, projection, live narration and an honest end reason.
- [ ] 31.3 DH-D-PTC-4 (C129): `workflow/tools` -- the `workflow` tool starts a run and returns one bounded result; no `run_in_background` (PTC-6 is P2).
- [ ] 31.4 DH-D-PTC-5 (C129): `workflow_agent` lets a script start subagents as members with the run's owner and lineage; record `evidence/DH-S-31.md` and set DH-S-31 `built`.

### Dependencies
- phase-delegation-schedules-and-workflows/stage-agent-messaging-delegation-tools-and-team-board
- phase-jobs-terminals-and-execution-worlds/stage-tool-endpoint-and-tool-command-line

### Test Scenarios
- [ ] Scenario: Workflow token revoked at stop and at call end -- Given a workflow whose script loops calling `dsh tool call`, When the run is stopped and separately when a run finishes, Then the next call with the old token returns `token-rejected` in both cases (TC-17) [proof: service:dsh-process; deps: real `dsh` binary on a temp home]
- [ ] Scenario: Tool schema has no background form -- Given the `workflow` tool declaration, When its schema is rendered, Then it equals `testdata/workflow/schema.golden` and has no `run_in_background` [proof: golden; deps: committed schema golden]
- [ ] Scenario: Stop ladder order -- Given a fake process supervisor, When a run is cancelled, Then the ladder sends interrupt, waits the grace period, then kills the tree, and the run ends `cancelled` [proof: in-process; deps: none -- fake supervisor and clock]

# Phase 5: Core Acceptance on Linux

## Dependencies
- phase-core-session-and-context-parity
- phase-jobs-terminals-and-execution-worlds
- phase-delegation-schedules-and-workflows

## Stage 5.1: Core Acceptance Preflight and Credentials

### Implementation Steps
- [ ] Confirm the DH-S-32 entry in `evidence/DH-S-32.md`: DH-S-23..DH-S-31 built with their guarded batches passed, DH-S-17, DH-S-18 and DH-S-22 **closed** (each with its closure commit cited from its `ClosureRecord`, tech-spec section 3.1) (M4-C-1, D-1); a prerequisite that is only `built` refuses the run before any scenario starts.
- [ ] Add DH-S-32 preflights to `tools/harness-gate/acceptance`: `service:linux-wsl`, `service:model-route-claude-code` or `service:model-route-copilot` (one tiny completion), `service:chromium` for 32.6 and 32.10 (E5), and the D-3 owner-runtime-key preflight for `DH-E-LLM-2`/`-4` that reads the key only from the tester's shell and fails, never skips, when absent.
- [ ] Add a secret scan over DH-S-32 run records and logs that fails if any key, session token or call token value appears (M4-C-4, SP-11).
- [ ] Wire the 17 DH-S-32 scenario runners (from e2e-scenarios.md) into `.github/workflows/harness-scenarios.yml` under `DSH_REQUIRE_SCENARIOS`, with the credential column `none`, `claude-session`, `copilot-session` or `owner-runtime-key`.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Missing key fails the preflight -- Given the DH-S-32 runner with no key in the environment, When `DH-E-LLM-4` is selected, Then its row records `fail (preflight: owner-runtime-key)` and the stage stays open [proof: in-process; deps: none -- environment injected]
- [ ] Scenario: Secret scan catches a leaked key -- Given a synthetic run record in `t.TempDir()` containing a key-shaped value equal to the injected test key, When the scan runs, Then it fails naming the file and line; on a clean record it passes [proof: service:tempfs; deps: `t.TempDir()` record files]
- [ ] Scenario: Entry refuses a run before S22 closes -- Given the committed acceptance index with DH-S-22 not closed, When the DH-S-32 runner starts, Then it exits non-zero naming step 22.12 before running any scenario [proof: golden; deps: committed `test/harness/acceptance-index.yaml` and closure fixtures]
- [ ] Scenario: Entry refuses built-but-not-closed prerequisites -- Given closure fixtures where DH-S-17 is `built` with no `ClosureRecord` and DH-S-18 is `closed`, When the DH-S-32 entry check runs, Then it exits non-zero naming DH-S-17 as `built, not closed`; with both `closed` and S22 closed the check passes [proof: golden; deps: committed closure fixtures under `tools/harness-gate/closure/testdata`]

## Stage 5.2: Provider Session and Context Scenarios

### Implementation Steps
- [ ] 32.1 run `DH-E-LLM-2` and `DH-E-LLM-4` on Linux with real providers under the D-3 exception; record credential kind and account class, never the value.
- [ ] 32.2 run `DH-E-VIEW-3` (sessions across processes, read only) on Linux with the signed-in route.
- [ ] 32.3 run `DH-E-CONTEXT-1`, `DH-E-CONTEXT-3`, `DH-E-CONTEXT-4` on Linux, and `DH-E-UTIL-4` (proxy only in system settings) on Windows; the macOS row of `DH-E-UTIL-4` is `not run (macos-return-stage)`.
- [ ] 32.4 run `DH-E-CONTEXT-5` (skills); attach every run id to `evidence/DH-S-32.md`.

### Dependencies
- phase-core-acceptance-on-linux/stage-core-acceptance-preflight-and-credentials

### Test Scenarios
- [ ] Scenario: Real-model provider scenarios pass -- Given the Linux lane and a passing model-route preflight, When 32.1 and 32.2 run, Then `DH-E-LLM-2`, `DH-E-LLM-4` and `DH-E-VIEW-3` each record `pass` with run id, build identity and credential kind [proof: service:model-route-claude-code; deps: operator's signed-in route (or `service:model-route-copilot`) plus owner-runtime-key for LLM-2/-4 on an owner-approved machine, preflight one tiny completion]
- [ ] Scenario: Context scenarios pass on Linux -- Given the same lane, When 32.3 and 32.4 run, Then `DH-E-CONTEXT-1`, `-3`, `-4`, `-5` record `pass` [proof: service:linux-wsl; deps: WSL lane plus signed-in model route preflight]
- [ ] Scenario: OS proxy scenario on Windows -- Given a Windows machine whose proxy is set only in system settings, When `DH-E-UTIL-4` runs, Then it records `pass` on Windows and the macOS row reads `not run (macos-return-stage)` [proof: service:windows-host; deps: native Windows lane with a provided proxy, preflight reads the WinINET setting]

## Stage 5.3: Script Schedule Goal Subagent and Workflow Scenarios

### Implementation Steps
- [ ] 32.5 run `DH-E-PTC-5` (script-calling mode) on Linux.
- [ ] 32.6 run `DH-E-UICONV-5` (tool cards in a real browser, including a script that calls a tool) against `dsh web` in Chromium (E5).
- [ ] 32.7 and 32.8 run `DH-E-JOBS-3` (schedules) and `DH-E-JOBS-4` (goals).
- [ ] 32.9 run `DH-E-SUBAGENT-1`, `DH-E-SUBAGENT-2` (in-process spawn provider only, M4-I-4) and `DH-E-SUBAGENT-6` (stopping and killing the host with children running).
- [ ] 32.10 run `DH-E-SUBAGENT-3` (a child's approval in a real browser) and 32.11 `DH-E-PTC-1` (workflows); attach run ids.

### Dependencies
- phase-core-acceptance-on-linux/stage-core-acceptance-preflight-and-credentials

### Test Scenarios
- [ ] Scenario: Delegation and workflow scenarios pass -- Given the Linux lane with a signed-in route, When 32.5, 32.7, 32.8, 32.9 and 32.11 run, Then `DH-E-PTC-5`, `DH-E-JOBS-3`, `DH-E-JOBS-4`, `DH-E-SUBAGENT-1`, `-2`, `-6` and `DH-E-PTC-1` record `pass` [proof: service:model-route-copilot; deps: operator's signed-in Copilot (or Claude Code) route, preflight one tiny completion, WSL lane]
- [ ] Scenario: Browser rows pass in Chromium -- Given a pinned Chrome for Testing in `DSH_BROWSER`, When 32.6 and 32.10 run, Then `DH-E-UICONV-5` and `DH-E-SUBAGENT-3` record `pass`; a missing browser records `fail (preflight: chromium)` [proof: service:chromium; deps: `browser.Require` preflight on the operator's E5 machine]
- [ ] Scenario: Host kill with children leaves a settled tree -- Given `DH-E-SUBAGENT-6`, When the host is killed with two children running and restarted, Then the root's ledger shows both children ended `host-exit` and no orphan process remains [proof: service:dsh-process; deps: real `dsh` on a scratch home, process listing before and after]

## Stage 5.4: Core Acceptance Closure Record

### Implementation Steps
- [ ] Write the DH-S-32 `ClosureRecord` in `evidence/DH-S-32.md` with all 17 rows `pass` (M4-DOD-3); any failed or unrun row leaves DH-S-32 open and is never replaced by replay (M4-C-20).
- [ ] Update `test/harness/acceptance-index.yaml` (DH-S-23..DH-S-32 status) and the enabling table rows for the features these scenarios prove on Linux (and Windows for `UTIL-4`).
- [ ] Mark slice M4-SL-1 complete in the evidence README.

### Dependencies
- phase-core-acceptance-on-linux/stage-provider-session-and-context-scenarios
- phase-core-acceptance-on-linux/stage-script-schedule-goal-subagent-and-workflow-scenarios

### Test Scenarios
- [ ] Scenario: Closure needs all 17 passes -- Given the committed DH-S-32 record with 17 `pass` rows, When `tools/harness-gate/closure` checks it, Then DH-S-32 is `closed`; with one row changed to `fail (preflight: chromium)` it is `open` [proof: golden; deps: committed `evidence/DH-S-32.md` and a mutated copy in `t.TempDir()`]
- [ ] Scenario: Replay result never counts -- Given a record row whose run id points at an `llm/replay` run, When the closure check runs, Then it rejects the row as a replay pass (M4-C-20) [proof: in-process; deps: none]

# Phase 6: Connectors Plugins Credentials and Operations

## Dependencies
- phase-m4-entry-and-gate-scaffolding

## Stage 6.1: MCP Client and Server Fleet

### Implementation Steps
- [ ] Add `github.com/mark3labs/mcp-go` to `src/harness/go.mod` with its RM-10 comment (`docs/harness/libs/modelcontextprotocol.md`); sole importer `connect/mcp/conn` (archtest rule of Stage 1.2).
- [ ] 33.1 DH-D-CONNECT-1 (C130): `internal/connect/mcp/conn` with `Dial`/`Serve` over host-owned pipes or HTTP.
- [ ] 33.2 DH-D-CONNECT-2 (C130): `connect/mcp/fleet` starts, confines, supervises, restarts within a budget and stops servers through `world/subprocess`; one status cell per entry.
- [ ] 33.3 DH-D-TOOLS-6 (C131, P2 pulled forward): on-demand tool disclosure in `internal/tools` for large MCP tool sets.
- [ ] 33.4 DH-D-CONNECT-3 (C130): `connect/mcp` and `mcp/resources` bring a server's tools (through `tools.Dynamic` and the one pipeline), instructions, prompts (as commands, owner default) and resources to the model; author `DH-E-CONNECT-2` and `-3` texts.
- [ ] Add `service:stub-mcp` (stdio and HTTP) to `internal/testkit` built from `mcp-go`.

### Dependencies
- phase-core-session-and-context-parity/stage-provider-held-open-closure-and-storage-guarded-batch

### Test Scenarios
- [ ] Scenario: MCP tool call passes the pipeline -- Given the stub MCP server over stdio, When the model calls its `echo` tool, Then the call is logged once through `tools.Service.Call`, approval applies one-shot, and the result reaches the model (TC-18) [proof: service:stub-mcp; deps: stub server built by `testkit` and started by the test]
- [ ] Scenario: Crashed server restarted within budget -- Given the stub server configured to exit on its second call, When three calls run, Then the fleet restarts it once, the in-flight call fails `server-restarted`, and a budget of 1 then marks the entry `failed` [proof: service:stub-mcp; deps: same stub, crash mode flag]
- [ ] Scenario: Large tool set disclosed on demand -- Given a stub server exposing 300 tools, When the request is built, Then only the disclosure tool and pinned tools are declared and a disclosure call adds the requested tool on the next request [proof: in-process; deps: none -- fake tool set]

## Stage 6.2: Web Access and Egress Guard

### Implementation Steps
- [x] 33.5 DH-D-CONNECT-6 (C132): `internal/connect/web`, `web/tools` and `web/httpfetch` -- `web_search` and `web_fetch` with one result shape whatever backend answers; fetched PDF saved (owner default).
- [x] 33.6 DH-D-CONNECT-7 (C132): `web/guard` with an address classifier refusing private, loopback-not-allowed, link-local and metadata addresses and re-checking every redirect hop; all dialing through `util/egress` (M4-C-13).
- [ ] Record `evidence/DH-S-33.md` and set DH-S-33 `built`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-mcp-client-and-server-fleet
- phase-core-session-and-context-parity/stage-proxy-egress-census-and-time-rules

### Test Scenarios
- [x] Scenario: Hostile redirect refused -- Given an `httptest` server whose page redirects to `http://169.254.169.254/`, When `web_fetch` follows it, Then the fetch fails `forbidden-address` at the redirect hop and no request reaches the second address (TC-19) [proof: service:loopback-http; deps: `httptest` servers started by the test]
- [x] Scenario: Classifier table -- Given addresses `10.0.0.1`, `::1`, `fe80::1`, `100.64.0.1` and `93.184.216.34`, When classified, Then the first four are forbidden and the last allowed [proof: in-process; deps: none]
- [x] Scenario: Same result shape across backends -- Given two fake search backends on `httptest`, When `web_search` runs against each, Then both results equal `testdata/web/search-result.golden` after normalization [proof: golden; deps: committed golden plus `service:loopback-http` backends]

## Stage 6.3: Plugin Manifest Protocol and Grants

### Implementation Steps
- [x] 34.1 DH-D-EXT-1 (C133): `internal/wire/plugin/manifest` -- read, check, digest and copy a local plugin directory to an approved copy before anything runs (DH-ADR-13, M4-C-16).
- [x] 34.2 DH-D-EXT-2 (C133): `wire/plugin/proto` protocol v1 structs and `wire/plugin/kit` conformance kit plus host-side session.
- [x] 34.3 DH-D-EXT-3 (C134): capability gate and grant record -- a plugin does only what was granted (INV-7).
- [x] Add `service:stub-plugin` to `internal/testkit` built from `wire/plugin/kit`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-mcp-client-and-server-fleet
- phase-core-session-and-context-parity/stage-skills-and-skill-catalogue

### Test Scenarios
- [x] Scenario: Changed source does not change the approved copy -- Given a plugin directory inspected and approved into a temp home, When a file in the source directory is modified, Then the plugin still runs from the approved copy whose digest equals the recorded one [proof: service:tempfs; deps: `t.TempDir()` plugin source and home]
- [x] Scenario: Ungranted capability refused -- Given the stub plugin granted `tools` only, When it requests `events.subscribe`, Then the host refuses with `capability-not-granted` and logs the refusal [proof: service:stub-plugin; deps: stub plugin binary built by `testkit`]
- [x] Scenario: Conformance kit round trip -- Given protocol v1 message fixtures, When the kit encodes and decodes them, Then the bytes equal `testdata/plugin/v1-*.golden` [proof: golden; deps: committed protocol goldens]

## Stage 6.4: Plugin Host Manager and Plugin Guarded Batch

### Implementation Steps
- [ ] 34.4 DH-D-EXT-4 (C134): `wire/plugin/host` starts plugin processes confined through `world/subprocess` and the sandbox backends, watches them, restarts within a budget and emits `plugin.StateChanged`.
- [ ] 34.5 DH-D-EXT-5 and 34.6 DH-D-EXT-6 (C134): plugin tools, nested calls, event subscriptions, records and skills through `wire/plugin/entry`; a tool-only MCP plugin runs as an entry of the MCP fleet.
- [ ] 34.7 DH-D-BOOT-9 (C135): `internal/boot/plugins` and `boot/plugins/tool` -- list, inspect, add from a local directory, switch, restart, remove (`--purge`).
- [ ] 34.8 close H-9 and H-12: `host/inventory` lists plugin processes (DH-D-HOST-10) and `context/skill` merges plugin skills; author `DH-E-EXT-3` text.
- [ ] 34.9 guarded runner: batch `34.9` runs `DH-E-BOOT-3` with a scratch plugin directory and home; record `evidence/DH-S-34.md` and set DH-S-34 `built`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-plugin-manifest-protocol-and-grants

### Test Scenarios
- [ ] Scenario: Plugin crash restarted within budget -- Given the stub plugin in crash mode and a restart budget of 2, When it crashes three times, Then two restarts occur, the third leaves state `failed` and `plugin.StateChanged` events record each step (TC-20) [proof: service:stub-plugin; deps: stub plugin binary on a temp home]
- [ ] Scenario: Plugin skill merged and listed -- Given an approved stub plugin that provides skill `deploy`, When the skill catalogue and `host/inventory` are read, Then `deploy` appears with source `plugin:<name>` and the plugin process is listed [proof: service:stub-plugin; deps: stub plugin plus `service:dsh-process` for the inventory route]
- [ ] Scenario: Guarded DH-E-BOOT-3 lifecycle -- Given a scratch plugin directory and home, When the batch inspects, grants, runs, replaces, removes with `--purge` and starts in safe mode, Then `DH-E-BOOT-3` records `pass` and the after-listing shows no plugin copy left [proof: service:dsh-process; deps: guarded venue, scratch directories created by the runner, operator triggers batch 34.9]

## Stage 6.5: Keychain Vendor Account and Vendor Provider

### Implementation Steps
- [ ] Add `github.com/zalando/go-keyring` v0.2.8 to `src/harness/go.mod` with its RM-10 comment; sole importer `human/secret/keychain`; confirm the cgo-free cross-build (F-3).
- [ ] 35.1 DH-D-HUMAN-8 (C136): `internal/human/secret/keychain` wraps `human/secret` with a key held in the OS keychain; `human/authz` with `Service` and `Revoke`.
- [ ] 35.2 DH-D-HUMAN-9 (C137): `internal/human/account` and `human/identity` -- vendor sign-in, `Authorizer`, installation identity in a `kv` namespace; sign-in stays disabled at M4 (M4-DIS-1); author `DH-E-HUMAN-4` text.
- [ ] 35.3 DH-D-LLM-5 (C138): `llm/provider/deepseek` at parity -- listing and gate, images, account route, request header record; no effort selector and generic vendor business-code errors (D-7, M4-C-24).
- [ ] 35.4 DH-D-CONNECT-8 (C139): `internal/connect/web/deepseekapi` -- rate-limited vendor search and fetch as providers behind the C132 seam.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-plugin-host-manager-and-plugin-guarded-batch
- phase-connectors-plugins-credentials-and-operations/stage-web-access-and-egress-guard

### Test Scenarios
- [ ] Scenario: Stored secret unreadable without the keychain key -- Given a fake keychain and a secret written through the wrapper on a temp home, When the secret file is read raw and when the keychain item is deleted, Then the raw bytes do not contain the plaintext and reading fails `key-missing` [proof: service:tempfs; deps: `t.TempDir()` home with the fake keychain seam]
- [ ] Scenario: Vendor driver at parity against a fake vendor -- Given an `httptest` fake vendor with listing, image input and rate-limit responses, When the vendor provider and search service run, Then listing, image request and back-off follow the recorded frames in `testdata/llm/deepseek-*.golden` [proof: service:loopback-http; deps: `httptest` fake vendor]
- [ ] Scenario: Plain secret never in a child environment -- Given a provider key in the keychain-wrapped store, When a shell tool spawns a child, Then the child's environment dump contains no key value (INV-6) [proof: service:dsh-process; deps: real `dsh` on a temp home with the fake keychain]

## Stage 6.6: Telemetry Exporter Feedback and Credential Guarded Batch

### Implementation Steps
- [x] 35.5 DH-D-HOST-5 (C140): `internal/host/telemetry/otlplog` -- own OTLP/HTTP JSON exporter on the standard library with `Emit`, `OnBatch`, `Outcome`, byte bounds and no default destination (NG-M4-8); stopped by the off-switch.
- [x] 35.6 DH-D-HUMAN-10 (C141, opens H-15): `internal/human/feedback` -- record, withdraw, rate, list with per-item versions; saved locally only, no upload control reachable (INV-14).
- [x] Add `service:otlp-sink` (`httptest` receiver) to `internal/testkit`.
- [ ] 35.7 guarded runner: batch `35.7` runs `DH-E-STORE-5`, `DH-E-HUMAN-3`, `DH-E-LLM-6` and `DH-E-STORE-1` (feedback form, M4-I-7) on scratch homes on Windows and Linux with a test vendor account; macOS rows `not run (macos-return-stage)`; record `evidence/DH-S-35.md` and set DH-S-35 `built`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-keychain-vendor-account-and-vendor-provider

### Test Scenarios
- [x] Scenario: Exporter bounded by bytes and switched off -- Given the OTLP sink and a 64 KiB batch bound, When 1 MiB of records are emitted and then the off-switch is set, Then each received batch is within the bound and no request reaches the sink after the switch (TC-22) [proof: service:otlp-sink; deps: `httptest` OTLP receiver started by the test]
- [x] Scenario: Feedback saved locally with versions -- Given a temp home, When feedback is recorded, edited and withdrawn, Then three versions are stored, the list shows `withdrawn`, and no network call was attempted [proof: service:sqlite-embedded; deps: modernc SQLite temp home; egress fake records zero dials]
- [ ] Scenario: Guarded 35.7 on Windows and Linux -- Given scratch homes, the OS keychain and a vendor test account, When the batch runs its four scenarios, Then each records `pass` on Windows and Linux with before-and-after listings, and no secret appears in records (secret scan) [proof: service:os-keychain; deps: guarded venue, preflight writes/reads/deletes a probe item; `service:vendor-account` sign-in probe; keyless signed-in route for model calls (M4-C-4)]

## Stage 6.7: Office Documents through LibreOffice

### Implementation Steps
- [x] 36.1 DH-D-MEDIA-1 (C142): `internal/media/office` and `office/core` -- bounded, shared, cached document operations.
- [x] 36.2 DH-D-MEDIA-2 (C142): `office/soffice` discovers operator-installed LibreOffice (`office.StatusChanged`), checks the minimum version and runs it headless under confinement through `world/subprocess` with a bounded output tail; missing LibreOffice is a typed refusal (M4-C-17).
- [x] 36.3 DH-D-MEDIA-3 and 36.4 DH-D-MEDIA-4 (C142): `office/raster` page images within fixed limits (no PDF rasteriser, owner default) and the three office tools in `office/tools`.
- [ ] 36.5 close H-11: ship the Office skills through `context/skill/office` with rewritten skill text (M4-C-10); add `service:fake-soffice`; record `evidence/DH-S-36.md` and set DH-S-36 `built`.

### Dependencies
- phase-core-session-and-context-parity/stage-skills-and-skill-catalogue
- phase-connectors-plugins-credentials-and-operations/stage-plugin-host-manager-and-plugin-guarded-batch

### Test Scenarios
- [x] Scenario: Missing LibreOffice is a typed refusal -- Given no `soffice` on PATH, When an office tool runs, Then it returns `unavailable` naming `soffice` and status `missing` is published [proof: in-process; deps: none -- PATH lookup seam]
- [x] Scenario: Fake soffice conversion handled -- Given the fake soffice that answers `--version` and writes a fixed PDF, When a DOCX is converted, Then the result file equals the fake's PDF, the process tree is gone after the call and the tail is bounded (TC-23) [proof: service:fake-soffice; deps: test binary built into `t.TempDir()`]
- [x] Scenario: Office skills ship with the binary -- Given the binary skill provider, When the catalogue is built, Then the Office skills are listed with text equal to `testdata/skill/office.golden` and H-11 is closed in the register [proof: golden; deps: committed skill golden]

## Stage 6.8: ACP Protocol Reference and Presets

### Implementation Steps
- [ ] Add `github.com/coder/acp-go-sdk` to `src/harness/go.mod` with its RM-10 comment; sole importer `wire/acpwire`.
- [ ] 37.1 DH-D-SDK-9 (C143): `internal/wire/acpwire` and `wire/acpserver` -- ACP over stdio in both directions, per-session record, memoised close; no `session/load` (owner default).
- [ ] 37.2 DH-D-SDK-10 (C144): `wire/protoschema` writes the Markdown protocol reference and the generated TypeScript client in `src/sdk`.
- [ ] 37.7 DH-D-BUNDLE-9 and 37.8 DH-D-BUNDLE-8 (C146): fill `boot/profile/bundles/acp.yml`, `minimal.yml` and a new `script.yml`; the `acp` and `sdk-minimal` profiles stay disabled until `DH-E-BUNDLE-5` passes in DH-S-39.
- [ ] Acceptance-candidate path for disabled profiles: the boot loader admits a disabled profile only when `DSH_ACCEPTANCE_RUN` names a run id present in the acceptance runner's run ledger for a stage that lists the profile's enabling scenario (DH-S-39 for `DH-E-BUNDLE-5`) and `DSH_HOME` is that run's scratch home; the session is labelled `acceptance-candidate` in its log and status, and the enabling table is never changed by such a boot -- only by a recorded `pass`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-mcp-client-and-server-fleet
- phase-jobs-terminals-and-execution-worlds/stage-tool-endpoint-and-tool-command-line

### Test Scenarios
- [ ] Scenario: ACP round trip over pipes -- Given `acpserver` and an in-memory ACP client over `io.Pipe`, When the client initializes, opens a session, prompts and closes twice, Then responses follow the ACP schema and the second close is a no-op (TC-24) [proof: in-process; deps: none -- in-memory pipes]
- [ ] Scenario: Protocol reference and TS client stable -- Given the committed `src/sdk/protocol` schema, When the generators run, Then the Markdown reference and TypeScript client equal their committed goldens [proof: golden; deps: committed generated files]
- [ ] Scenario: Profiles gated until BUNDLE-5 passes -- Given the boot loader with `--profile acp`, When no `DH-E-BUNDLE-5` pass is recorded in the enabling table, Then boot refuses with a message naming the scenario [proof: in-process; deps: none -- enabling table fixture]
- [ ] Scenario: Acceptance-candidate boot is scoped to the runner -- Given an injected enabling table without a BUNDLE-5 pass and an injected run ledger holding run `r39` for DH-S-39 with scratch home `/h/r39`, When boot runs `--profile acp` with (a) no `DSH_ACCEPTANCE_RUN`, (b) `DSH_ACCEPTANCE_RUN=r39` and home `/h/r39`, (c) `DSH_ACCEPTANCE_RUN=r39` and the user's real home, (d) an unknown run id, Then only (b) boots, its status reads `acceptance-candidate`, and the enabling table is unchanged in every case [proof: in-process; deps: none -- enabling table, run ledger and environment injected]

## Stage 6.9: Python SDK and Acceptance Wheel

### Implementation Steps
- [ ] 37.3 DH-D-PYSDK-2 (C145): Go generator writing Python wire types and method stubs from the protocol schema into `src/sdk/python` (proposed).
- [ ] 37.4 DH-D-PYSDK-1 (C145): pure-Python `Harness`, `Session` and stdio transport that start, drive and stop `dsh`.
- [ ] 37.5 DH-D-PYSDK-3 (C145): Go wheel writer producing platform wheels carrying the binary; the release rehearsal in `.github/workflows/release.yml` uploads them to a draft, never-published GitHub Release (acceptance wheel, D-5, M4-C-12).
- [ ] 37.6 DH-D-PYSDK-4 (C145): `verify_runtime()` finds, checks and runs the bundled binary as `dsh`; record wheel names and SHA-256 in `evidence/DH-S-37.md` and set DH-S-37 `built`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-acp-protocol-reference-and-presets

### Test Scenarios
- [ ] Scenario: Generated Python stable -- Given the protocol schema, When the generator runs, Then the generated module equals `testdata/pysdk/wire.py.golden` (TC-25) [proof: golden; deps: committed generated golden]
- [ ] Scenario: Wheel installs and runs on lane Python -- Given a wheel built by the 37.5 tool into `t.TempDir()`, When `python -m pip install` into a temp venv and `verify_runtime()` run, Then the bundled `dsh` reports the build version; a missing interpreter fails the row [proof: service:python-runtime; deps: lane CPython 3 with pip, preflight `python -m pip --version`]
- [ ] Scenario: Wheel bytes deterministic -- Given the same binary and version, When the wheel writer runs twice, Then both wheels have the same SHA-256 [proof: service:tempfs; deps: `t.TempDir()` output]

## Stage 6.10: Cleanup Observer and Watchdog

### Implementation Steps
- [ ] 38.1 DH-D-CORDIS-10 (C147): add the cleanup observer to `src/go/cordis` (report each cleanup's start and end), the only `src/go` change of M4, as one tagged change (RM-1).
- [ ] Bump `src/harness/go.mod` to the new `src/go` tag without a `replace` directive.
- [ ] 38.2 DH-D-BOOT-8 (C148): proposed `internal/boot/watchdog` names a cleanup that does not return within its deadline.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-plugin-host-manager-and-plugin-guarded-batch
- phase-jobs-terminals-and-execution-worlds/stage-remote-world-over-ssh

### Test Scenarios
- [ ] Scenario: Observer reports start and end per cleanup -- Given a cordis tree of three nodes with an observer, When the tree is disposed, Then the observer receives start and end for each node in dispose order [proof: in-process; deps: none]
- [ ] Scenario: Watchdog names a stuck cleanup -- Given a node whose cleanup blocks and a fake clock deadline of 5 s, When the tree is disposed, Then the watchdog reports that node's name after 5 s and disposal of other nodes continues [proof: in-process; deps: none -- fake clock]
- [ ] Scenario: src/go module tagged without replace -- Given the repository after 38.1, When `DH-T-TOOLCHAIN-11` runs, Then `src/harness/go.mod` requires the new `src/go` tag and has no `replace` [proof: service:go-toolchain; deps: lane Go for module parsing]

## Stage 6.11: Admin Commands and Admin Guarded Batch

### Implementation Steps
- [ ] 38.3 DH-D-CLI-7 (C149): complete the admin tree in `internal/cli` so every admin command works on a home with or without a running host (through `cli/hostclient` or direct store access under the lease rule, M4-C-23).
- [ ] Generate the published command surface and compare it with the binary as a golden (INV-12, TC-26).
- [ ] 38.4 guarded runner: batch `38.4` runs `DH-E-CLI-4` (admin commands, among them deletion, beside a live host) on a shared scratch home; record `evidence/DH-S-38.md` and set DH-S-38 `built`.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-cleanup-observer-and-watchdog

### Test Scenarios
- [ ] Scenario: Command surface equals the binary -- Given the built `dsh`, When `dsh help --all --json` is compared with `testdata/cli/surface.golden`, Then they are equal [proof: golden; deps: committed surface golden, `testkit/dshbin` binary]
- [ ] Scenario: Admin delete beside a live host -- Given a running `dsh web` on a temp home holding session S, When `dsh admin session delete S` runs from a second process, Then the host releases S, the session and its blobs are removed once, and the host keeps serving [proof: service:dsh-process; deps: two real `dsh` processes on one temp home]
- [ ] Scenario: Guarded DH-E-CLI-4 on a shared scratch home -- Given a shared scratch home with a live host, When the batch runs, Then `DH-E-CLI-4` records `pass` with a before-and-after listing [proof: service:dsh-process; deps: guarded venue, scratch home, operator triggers batch 38.4]

## Stage 6.12: Withdraw Vendor-Account Sign-in

### Implementation Steps
This stage supersedes the vendor-account parts of stage 6.5 (35.1, 35.2, 35.3) and stage 6.6 (the `vendor-account` sign-in probe of 35.7). Those steps stay as written because they record what was built. Batch 35.7 runs after this stage, so it runs the re-authored DH-E-LLM-6.
- [ ] 35.8 [DH-ADR-41](../../harness/design.md#dh-adr-41) Remove the vendor-account sign-in code built before the decision: the `internal/human/authz` package with its component, registry prompt adapter and `human.authorization` bundle entries; the `account` credential kind, the account route and its revocation leases in `internal/human/account`, `internal/llm/provider/deepseek`, `internal/connect/web/deepseekapi` and `internal/boot/builtin`; and sign-out cancellation of running agents. Keep the keychain-wrapped secret store, `internal/human/identity`, the API-key route and the optional `credential` field of the stored `request/header` event (version 3), so logs written before the removal still load. Update code comments that cite withdrawn IDs.
- [ ] 35.9 Re-author the scenario code and guarded runner for [DH-E-LLM-6](../../harness/areas/llm.md#dh-e-llm-6) to its re-scoped text (images on the key route), and drop the `vendor-account` sign-in probe from batch 35.7's preflight. Batch 35.7 keeps its other scenarios.

### Dependencies
- phase-connectors-plugins-credentials-and-operations/stage-telemetry-exporter-feedback-and-credential-guarded-batch

### Test Scenarios
- [ ] Scenario: No vendor sign-in surface -- Given real `dsh` on a temp home, When the default and web profiles boot and their components, web routes and credential kinds are listed, Then neither lists a `human.authorization` component, a sign-in callback route or an `account` credential kind [proof: service:dsh-process; deps: real `dsh` on a temp home]
- [ ] Scenario: Account credential refused at mount -- Given a recording fake vendor and a route configured with `credential: "account"`, When the route is mounted, Then mounting fails with an error that names the `account` credential kind and the fake vendor records no request [proof: service:loopback-http; deps: recording `httptest` fake vendor]
- [ ] Scenario: Older logs still load and the key route is unchanged -- Given a session log written before the removal whose version 3 `request/header` events name an account credential, When the log is loaded and replayed and the API-key route `deepseek-official` sends its listing and image requests to the fake vendor, Then the log loads and replays without error and the listing and image requests equal `testdata/llm/deepseek-*.golden` [proof: golden; deps: committed golden log fixture written before the removal, `httptest` fake vendor]

# Phase 7: Platform Acceptance on Real Systems

## Dependencies
- phase-core-acceptance-on-linux
- phase-jobs-terminals-and-execution-worlds
- phase-connectors-plugins-credentials-and-operations

## Stage 7.1: Platform Acceptance Preflight and Environment Inventory

### Implementation Steps
- [ ] Confirm the DH-S-39 entry in `evidence/DH-S-39.md`: guarded 27.8, 27.9, 28.3, 34.9, 35.7, 38.4 passed; DH-S-22 and DH-S-32 closed (M4-C-1).
- [ ] Add preflights for every provided service of TEC-3 used by DH-S-39 to `tools/harness-gate/acceptance`: `windows-host`, `linux-wsl`, `ssh-scratch-account`, `libreoffice`, `mcp-servers`, `os-keychain`, `acp-client`, `python-runtime`, `clean-vm`, `chromium` (two browser instances for `DH-E-UICONV-4` in 39.11, pinned Chrome via `DSH_BROWSER` on Linux and Windows), and a TLS-intercepting proxy for 39.15; each failure records `fail (preflight: <service>)`.
- [ ] Write the E1..E7 environment inventory (machine, OS build, program versions, owner) into the evidence record; E3 (SSH) is listed for stages 28, 38 and 39 (M4-I-3); macOS rows are pre-filled `not run (macos-return-stage)`.
- [ ] Wire the 44 DH-S-39 scenario runners into `harness-scenarios.yml` with their credential column (D-3 key only where a scenario needs a keyed provider).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Every DH-S-39 row has a preflight -- Given the DH-S-39 scenario list from the acceptance index, When the preflight table is checked, Then each of the 44 scenarios maps to at least one preflight or to `none`, and macOS rows map to the excluded label [proof: golden; deps: committed acceptance index and preflight table]
- [ ] Scenario: Missing program fails, never skips -- Given a runner environment without `soffice`, When `DH-E-MEDIA-1` is selected, Then its row records `fail (preflight: libreoffice)` and DH-S-39 stays open [proof: in-process; deps: none -- PATH seam]

## Stage 7.2: Confinement Owner Boundary and Shell Scenarios

### Implementation Steps
- [ ] 39.1 run `DH-E-UTIL-2` (a required scenario that cannot run fails the job; it lists `DH-E-UTIL-1`, run in 39.15).
- [ ] 39.2 run `DH-E-SANDBOX-2` (no backend, Linux) and `DH-E-HOST-11` (exporter against a real collector, stopped by the switch); `DH-E-SANDBOX-3` (confinement on macOS) is `not run (macos-return-stage)`.
- [ ] 39.3 run `DH-E-SANDBOX-5`, `DH-E-EXEC-8` on bwrap/Landlock and the restricted token; 39.4 run `DH-E-HOST-7`, `-8`, `-9` on Linux and Windows.
- [ ] 39.5 run `DH-E-EXEC-2`, `-3`, `-7` on Windows (the PowerShell 5.1 measurement decides the open row of DH-S-13) and 39.6 `DH-E-EXEC-4`, `-5`, `-6`; macOS rows excluded.

### Dependencies
- phase-platform-acceptance-on-real-systems/stage-platform-acceptance-preflight-and-environment-inventory

### Test Scenarios
- [ ] Scenario: Confinement scenarios pass on Linux and Windows -- Given the Linux variants and Windows machines of E2, When 39.2 and 39.3 run, Then `DH-E-SANDBOX-2`, `DH-E-SANDBOX-5`, `DH-E-EXEC-8` record `pass` per platform and `DH-E-SANDBOX-3` reads `not run (macos-return-stage)` [proof: service:windows-host; deps: provided Windows and `service:linux-wsl` machines, preflights `ver`/`bwrap --version`]
- [ ] Scenario: Owner boundary and shells pass -- Given the same machines, When 39.4..39.6 run, Then the HOST-7/8/9 and EXEC-2..7 rows record `pass` on Linux and Windows and the PowerShell 5.1 result is written to the DH-S-13 row [proof: service:linux-wsl; deps: provided Linux and `service:windows-host` machines]
- [ ] Scenario: Real collector stops on the switch -- Given a real OTLP collector of E6, When `DH-E-HOST-11` sets the off-switch mid-run, Then the collector receives no record after the switch time [proof: service:otlp-sink; deps: operator-provided collector endpoint, preflight posts an empty batch]

## Stage 7.3: Tools Jobs Workflows Clients and Proxy Scenarios

### Implementation Steps
- [ ] 39.7 run `DH-E-TOOLS-2`, `-3`, `-4` and `DH-E-CLI-3` on every non-macOS backend; 39.8 run `DH-E-STORAGE-3` (five-megabyte output bounded) on Linux and Windows.
- [ ] 39.9 run `DH-E-JOBS-1` (background jobs across a host kill) and 39.10 `DH-E-PTC-2`, `-3`, `-4` (workflows on every backend, cancel, budget, host kill).
- [ ] 39.11 run `DH-E-UICONV-4` (two browsers answer one approval) on Linux and Windows; 39.12 `DH-E-SDK-2`; 39.13 `DH-E-BOOT-4` (watchdog).
- [ ] 39.14 run `DH-E-BUNDLE-5` (`acp` and `sdk-minimal` send only model requests; minimal profile confined) through the Stage 6.8 acceptance-candidate path (`DSH_ACCEPTANCE_RUN` plus the run's scratch home) and, on pass, enable those profiles in the enabling table; 39.15 run `DH-E-UTIL-1` through a real TLS-intercepting proxy.

### Dependencies
- phase-platform-acceptance-on-real-systems/stage-platform-acceptance-preflight-and-environment-inventory

### Test Scenarios
- [ ] Scenario: Tool deadlines and jobs pass on every backend -- Given Linux and Windows machines, When 39.7..39.10 run, Then the TOOLS, CLI-3, STORAGE-3, JOBS-1 and PTC-2..4 rows record `pass` per backend with run ids [proof: service:windows-host; deps: provided Windows and `service:linux-wsl` machines, signed-in model route preflight]
- [ ] Scenario: Two browsers answer one approval -- Given the release candidate and two Chrome instances attached to one session on Linux and on Windows, When both answer the same approval, Then exactly one answer is accepted, the other browser shows it as already answered, and `DH-E-UICONV-4` records `pass` per platform [proof: service:chromium; deps: pinned Chrome via `DSH_BROWSER` checked by the 7.1 `chromium` preflight, `service:windows-host` and `service:linux-wsl`]
- [ ] Scenario: All traffic through the TLS proxy -- Given a TLS-intercepting proxy with a per-run certificate, When `DH-E-UTIL-1` runs, Then the proxy log lists every outbound connection of the run and none bypassed it [proof: service:linux-wsl; deps: operator-provided intercepting proxy, preflight fetches a probe URL through it]
- [ ] Scenario: Profiles enabled only after BUNDLE-5 passes -- Given `DH-E-BUNDLE-5` recorded `pass` on Linux and Windows, When the enabling table is regenerated, Then `acp` and `sdk-minimal` are enabled on those platforms and disabled on macOS [proof: golden; deps: committed `evidence/enabling-table.md`]

## Stage 7.4: Connector Plugin Office ACP and Python Scenarios

### Implementation Steps
- [ ] 39.16 run `DH-E-CONNECT-1`, `-5`, `-6`, `-7` with operator-installed MCP servers and web access.
- [ ] 39.17 run `DH-E-EXT-1`, `-2`, `-4` with the local conforming test plugin; 39.18 run `DH-E-MEDIA-1`, `-2`, `-3` with operator-installed LibreOffice.
- [ ] 39.19 run `DH-E-SDK-3` and `DH-E-ACPSDK-1` with an ACP client of E7.
- [ ] 39.20 download the acceptance wheel from the draft release onto the E7 clean machine, install it as a user would, run `DH-E-PYSDK-1`, `-2`, `-3`, and record each wheel's file name and SHA-256 (M4-C-12).

### Dependencies
- phase-platform-acceptance-on-real-systems/stage-platform-acceptance-preflight-and-environment-inventory

### Test Scenarios
- [ ] Scenario: MCP and plugin scenarios pass -- Given operator MCP servers and the test plugin, When 39.16 and 39.17 run, Then the seven rows record `pass` on Linux and Windows [proof: service:mcp-servers; deps: operator-installed servers, preflight starts each and lists its tools]
- [ ] Scenario: Office scenarios pass with real LibreOffice -- Given LibreOffice at or above the minimum version, When 39.18 runs, Then `DH-E-MEDIA-1..3` record `pass` and no `soffice` process remains [proof: service:libreoffice; deps: operator-installed LibreOffice, preflight `soffice --version`]
- [ ] Scenario: Wheel proven on a clean machine -- Given the acceptance wheel on the draft release, When 39.20 installs it on a clean machine and runs PYSDK-1..3, Then all record `pass` and the record lists each wheel's SHA-256 [proof: service:clean-vm; deps: fresh VM without Go, `service:python-runtime` preflight]
- [ ] Scenario: ACP client drives dsh -- Given an ACP-speaking client of E7, When 39.19 runs, Then `DH-E-SDK-3` and `DH-E-ACPSDK-1` record `pass` [proof: service:acp-client; deps: provided client, preflight `initialize` round trip]

## Stage 7.5: Platform Acceptance Closure Record

### Implementation Steps
- [ ] Write the DH-S-39 `ClosureRecord` with every required row `pass` and macOS rows excluded (M4-DOD-3); a failed or unrun required row keeps DH-S-39 open.
- [ ] Update the enabling table per feature and platform from the DH-S-32 and DH-S-39 records; update `acceptance-index.yaml` for DH-S-33..DH-S-39.
- [ ] Mark slice M4-SL-2 complete; reopen 39.20 automatically if a later commit touches 37.3..37.6 (M4-C-12).

### Dependencies
- phase-platform-acceptance-on-real-systems/stage-confinement-owner-boundary-and-shell-scenarios
- phase-platform-acceptance-on-real-systems/stage-tools-jobs-workflows-clients-and-proxy-scenarios
- phase-platform-acceptance-on-real-systems/stage-connector-plugin-office-acp-and-python-scenarios

### Test Scenarios
- [ ] Scenario: Closure needs every required row -- Given the committed DH-S-39 record, When the closure check runs, Then DH-S-39 is `closed` only if every non-macOS row is `pass`; a copy with one `fail (preflight: ssh-scratch-account)` row is `open` [proof: golden; deps: committed `evidence/DH-S-39.md` and a mutated copy in `t.TempDir()`]
- [ ] Scenario: Python client change reopens 39.20 -- Given a commit diff touching `src/sdk/python`, When the closure check evaluates DH-S-39 obligations, Then step 39.20 is reported reopened; a diff touching only the Windows signature does not [proof: in-process; deps: none -- diff fixture]

# Phase 8: Browser UI at Parity

## Dependencies
- phase-m4-entry-and-gate-scaffolding

## Stage 8.1: UI Host Services and Principal Policies

### Implementation Steps
- [ ] Add `github.com/coder/websocket` to `src/harness/go.mod` with its RM-10 comment; sole importer `host/wsconn`.
- [ ] 40.1 DH-D-API-7 (C150): `internal/host/routes/jobs` and `routes/settings` -- watch and stop background jobs, edit settings and credentials with version-preconditioned writes.
- [ ] 40.2 DH-D-API-8 (C150): `host/routes/terminals`, `host/userterm`, `host/wsconn` -- browser terminals over WebSocket that survive a reload and are cleaned up.
- [ ] 40.3 DH-D-API-9 (C150): `host/routes/files` and `host/wsfiles` -- browse, preview, search and download a session's files.
- [ ] 40.9 DH-D-API-10 (C150): principal policies in `host/access` -- a non-owner sees only what a policy grants and a revocation reaches open pages.

### Dependencies
- phase-jobs-terminals-and-execution-worlds/stage-pseudo-terminals-screens-and-persistent-shells
- phase-jobs-terminals-and-execution-worlds/stage-jobs-registry-and-host-exit-settlement

### Test Scenarios
- [ ] Scenario: Terminal survives a reload -- Given `dsh web` on a temp home and a Go WebSocket client, When the client opens a terminal, writes `echo hi`, disconnects and reattaches, Then the reattached screen restore contains `hi` and closing the terminal leaves no child (TC-27) [proof: service:dsh-process; deps: real `dsh web` on loopback, `service:loopback-http` client]
- [ ] Scenario: Settings write needs the current version -- Given a settings key at version 3, When two PUTs carry version 3, Then the first succeeds and the second returns 409 with the new version [proof: service:dsh-process; deps: real `dsh web` with modernc SQLite on a temp home]
- [ ] Scenario: Revocation reaches an open page -- Given a non-owner principal with a policy granting one session and an open SSE stream, When the owner revokes the policy, Then the stream receives a revocation event and the next request returns 403 [proof: service:dsh-process; deps: real `dsh web`, loopback client]

## Stage 8.2: UI Kit and Core Additions

### Implementation Steps
- [ ] 40.4 DH-D-UICORE-8 (C151): pick, drop and paste attachments in `internal/ui/core` through the 40.3 upload route and C88 admission.
- [ ] 40.5 DH-D-UIKIT-6 and 40.6 DH-D-UIKIT-7 (C151): two-pane tabs and the context menu in `internal/ui/kit` (proposed per-island sub-packages).
- [ ] 40.7 DH-D-UIKIT-8 (C151): shortcut map, lookup page and per-device override.
- [ ] 40.8 DH-D-UTIL-12 (C151): one pick-list filter and a streaming argument reader for tool cards.
- [ ] Add a `TestLane` job step for DH-S-40 under `internal/testkit/web/...` in `harness-browser-lane.yml`; record `evidence/DH-S-40.md` and set DH-S-40 `built` only when both halves are green.

### Dependencies
- phase-browser-ui-at-parity/stage-ui-host-services-and-principal-policies

### Test Scenarios
- [ ] Scenario: Pick-list filter and argument reader -- Given 200 candidates and a partially streamed JSON argument, When the filter runs with `rv fl` and the reader consumes chunks, Then ranked matches equal the expected order and each chunk yields the fields complete so far (TC-28 gate half) [proof: in-process; deps: none]
- [ ] Scenario: Rendered kit HTML and island hashes stable -- Given the kit pages, When rendered server-side, Then HTML and the island hash list equal their goldens [proof: golden; deps: committed `testdata/ui/kit/*.golden`]
- [ ] Scenario: Drop and paste upload in Chromium -- Given the browser lane, When a file is dropped and an image pasted into the page, Then both appear as pending attachments stored once by the host (TC-28 browser half) [proof: service:chromium; deps: hosted runner Chrome exported as `DSH_BROWSER` by `harness-browser-lane.yml`, `browser.Require` preflight]

## Stage 8.3: Composer Island and Completion

### Implementation Steps
- [ ] Vendor the Lexical family under `internal/ui/vendor` with the M3 hash discipline and `docs/harness/libs/lexical.md` justification.
- [ ] 41.1 DH-D-UICHAT-2 (C152): composer as a rich-text island with chips in the text, undo and input methods (DH-ADR-21, M4-C-18).
- [ ] 41.2 DH-D-UICHAT-3 (C152): slash and at-sign completion of commands, files, sessions and skills (`completions/skill`, H-6).
- [ ] 41.4 DH-D-UICHAT-4 (C152): drafts and attachments survive reload and host restart; a half-typed answer stays in the browser (owner default).
- [ ] 41.5 DH-D-UICHAT-7 (C152): model and reasoning-effort choice from the composer (no effort selector for the vendor route, D-7).

### Dependencies
- phase-browser-ui-at-parity/stage-ui-kit-and-core-additions
- phase-core-session-and-context-parity/stage-skills-and-skill-catalogue
- phase-delegation-schedules-and-workflows/stage-goals-plan-mode-and-schedule-guarded-batch
- phase-connectors-plugins-credentials-and-operations/stage-web-access-and-egress-guard
- phase-connectors-plugins-credentials-and-operations/stage-telemetry-exporter-feedback-and-credential-guarded-batch

### Test Scenarios
- [ ] Scenario: Completion candidates -- Given a fake catalogue of commands, files and sessions, When `/com` and `@src/ma` are completed, Then candidates equal the expected lists in order (TC-29 gate half) [proof: in-process; deps: none]
- [ ] Scenario: Draft survives host restart -- Given `dsh web` on a temp home with a saved draft and one attachment, When the host restarts, Then the draft API returns the same text and attachment id [proof: service:dsh-process; deps: real `dsh web` with modernc SQLite on a temp home]
- [ ] Scenario: Chips typed in the Lexical island -- Given the browser lane, When a user types `@` and picks a file, then presses undo, Then a chip appears in the text and undo removes it (TC-29 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`, `browser.Require` preflight]

## Stage 8.4: Conversation Controls Feedback and Long Sessions

### Implementation Steps
- [x] 41.3 DH-D-UICHAT-5 (C152): `usertext` view shows mentions as chips and credentials masked.
- [x] 41.6 DH-D-UICHAT-8 (C152): rate an answer or leave a remark through C141; nothing is sent (H-15 waiting part unreachable).
- [x] 41.7 DH-D-UICONV-5 and 41.8 DH-D-UICONV-7 (C153): remote images load only after a click; plan mode, plan review, goal and task list visible and controllable.
- [x] 41.9 DH-D-UICONV-8 (C153): long sessions fetch closed work on demand.
- [ ] 41.10 close H-8: `ui/transcript` draws sent user text through `usertext`; record `evidence/DH-S-41.md` and set DH-S-41 `built` when gate and browser-lane halves are green.

### Dependencies
- phase-browser-ui-at-parity/stage-composer-island-and-completion

### Test Scenarios
- [x] Scenario: Sent text masks credentials -- Given a user message containing a mention and an API-key-shaped string, When the transcript renders it, Then the HTML equals `testdata/ui/usertext.golden` with the key masked (TC-29) [proof: golden; deps: committed transcript golden]
- [x] Scenario: Remote image waits for a click -- Given model output with a remote image, When the transcript renders, Then no `img` element has a remote `src` until the click handler runs (TC-30 gate half) [proof: golden; deps: committed card HTML golden]
- [ ] Scenario: Live stream and plan review in Chromium -- Given the browser lane and a recorded plan-mode session, When the plan review appears and is approved, Then the transcript updates live and plan mode exits (TC-30 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`] [status: authored; local pass on a Windows dev workstation with local Chrome (`evidence/DH-S-41.md`, iter-5..7); hosted browser lane pending -- stays open until the hosted lane records a run ID on the evidence commit; Linux/macOS not run]

## Stage 8.5: Sidebar Files and Previews

### Implementation Steps
- [x] 42.1 DH-D-UISIDE-2 (C154): find, rename, fork, pin, reorder, archive and delete sessions in the sidebar (fork through 23.6).
- [x] 42.2 DH-D-UISIDE-3 (C154): rows show waiting, running and unread state.
- [x] 42.4 DH-D-UISIDE-5 (C154): browse and search a session's workspace files through the 40.3 routes.
- [x] 42.5 DH-D-UISIDE-6 (C154): preview text, Markdown, images, PDF, spreadsheets and office files (office through C142 when LibreOffice is present, typed message otherwise). Shipped in `internal/ui/preview`; per-kind goldens prove the "Preview HTML per kind" scenario, and in-process tests prove both office paths: `TestOfficeAvailableConverts` (fake C142 service) and `TestOfficeUnavailable` (`office/unavailable`). Conversion with real LibreOffice is proved by Stage 6.7's `service:fake-soffice` scenario, not by this step.

### Dependencies
- phase-browser-ui-at-parity/stage-conversation-controls-feedback-and-long-sessions
- phase-connectors-plugins-credentials-and-operations/stage-office-documents-through-libreoffice

### Test Scenarios
- [x] Scenario: Archive and undo persist -- Given `dsh web` on a temp home with three sessions, When one is archived, undone and another deleted through the API, Then the store shows one deleted and two active after reopen [proof: service:dsh-process; deps: real `dsh web` with modernc SQLite on a temp home]
- [x] Scenario: Preview HTML per kind -- Given fixture files of each preview kind, When the preview pages render, Then each equals its golden and the office kind without LibreOffice shows the `unavailable` message [proof: golden; deps: committed preview goldens]
- [x] Scenario: Sidebar state in Chromium -- Given the browser lane and a running session, When another session finishes, Then its row shows unread and the running row shows a spinner (TC-31 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`]

## Stage 8.6: Side Panel Terminals and Sidebar Guarded Batch

### Implementation Steps
- [x] Vendor `@xterm/xterm` 6.0.0 and `@xterm/addon-fit` 0.11.0 under `internal/ui/vendor` with hashes and `docs/harness/libs/xtermxterm.md`.
- [ ] 42.3 DH-D-UISIDE-4 and 42.6 DH-D-UISIDE-7 (C154): side panel where features open tabs; terminals beside the conversation that fit and reconnect.
- [ ] 42.7 DH-D-UISIDE-9 (C154, P2 pulled forward, opens H-20): session facts and entry choices; the "open in" control is absent (INV-14); author `DH-E-UISIDE-4` text.
- [ ] 42.8 guarded runner: batch `42.8` runs `DH-E-UISIDE-1` and `DH-E-UIKIT-4` on scratch homes; record `evidence/DH-S-42.md` and set DH-S-42 `built`.

### Dependencies
- phase-browser-ui-at-parity/stage-sidebar-files-and-previews

### Test Scenarios
- [x] Scenario: No open-in control while H-20 is open -- Given the session panel HTML, When rendered, Then it equals `testdata/ui/sidepanel.golden` and contains no "open in" control or route (TC-31) [proof: golden; deps: committed panel golden]
- [ ] Scenario: xterm island survives reload -- Given the browser lane and a terminal tab running `top`, When the page reloads, Then the terminal reattaches and shows the restored screen (TC-31 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`]
- [ ] Scenario: Guarded DH-E-UISIDE-1 with two processes -- Given a scratch home, two browser tabs and a second `dsh` process, When a session is archived, undone and deleted, Then both tabs converge and the scenario records `pass` with a before-and-after listing [proof: service:chromium; deps: guarded venue on an operator machine with pinned Chrome in `DSH_BROWSER`, scratch home, `service:dsh-process` for the second process]

## Stage 8.7: Settings General Data and Provider Pages

### Implementation Steps
- [x] 43.1 DH-D-UISET-1 (C155): live settings of any component editable in `internal/ui/settings` through the 40.1 routes.
- [x] 43.2 DH-D-UISET-2 and close H-22: General section with everyday preferences and the UIKIT-3 appearance controls.
- [x] 43.3 DH-D-UISET-3 (C155): one page listing every kind of data that can leave the machine (senders off until opt-in, NG-M4-8).
- [x] 43.4 DH-D-UISET-4 (C155): add a model provider, store its key through C136 and edit its models.

### Dependencies
- phase-browser-ui-at-parity/stage-side-panel-terminals-and-sidebar-guarded-batch
- phase-connectors-plugins-credentials-and-operations/stage-plugin-host-manager-and-plugin-guarded-batch
- phase-connectors-plugins-credentials-and-operations/stage-mcp-client-and-server-fleet

### Test Scenarios
- [x] Scenario: Settings pages render stable -- Given the settings pages, When rendered, Then each equals its golden and the General section contains the appearance controls (TC-32) [proof: golden; deps: committed settings goldens]
- [x] Scenario: Provider key stored through the keychain wrapper -- Given `dsh web` on a temp home with the fake keychain, When a provider and key are added via the page API, Then the settings layer stores only a secret reference and the key round-trips through the wrapper [proof: service:dsh-process; deps: real `dsh web`, fake keychain seam, temp home]
- [x] Scenario: Live edit in Chromium -- Given the browser lane and two tabs, When a setting is edited in one tab, Then the other updates live (TC-32 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`]

## Stage 8.8: Plugin Connection Permission and Skill Pages

### Implementation Steps
- [x] 43.5 DH-D-UISET-6 (C155): add a plugin from a local directory after reading its requested capabilities (C135).
- [x] 43.6 DH-D-UISET-7 (C155, opens H-16, H-17): MCP servers and web providers; account linking and connectors have no control (INV-14); author `DH-E-UISET-2`, `-5` texts.
- [x] 43.7 DH-D-UISET-8 and 43.8 DH-D-UISET-9 (C155): permission level per session and for new sessions; skills per session with source.
- [ ] 43.9 guarded runner: batch `43.9` runs `DH-E-UISET-1`, `DH-E-STORAGE-5`, `DH-E-UISET-4`, `DH-E-UISET-3` on scratch homes; record `evidence/DH-S-43.md` and set DH-S-43 `built`.

### Dependencies
- phase-browser-ui-at-parity/stage-settings-general-data-and-provider-pages

### Test Scenarios
- [ ] Scenario: No account-linking control while H-16 and H-17 are open -- Given the connections page, When rendered and its routes listed, Then no account-linking or connector control or route exists [proof: golden; deps: committed page and route-list goldens]
- [ ] Scenario: Plugin added from the page shows its capabilities -- Given `dsh web` on a temp home and the stub plugin directory, When the add flow inspects it, Then the requested capabilities are listed and nothing runs before approval [proof: service:stub-plugin; deps: stub plugin plus `service:dsh-process`]
- [ ] Scenario: Guarded DH-E-UISET-1 from two browsers and a process -- Given a scratch home, When a live setting is edited from two browsers and a second process, Then the version rule resolves the conflict and the batch records `pass` [proof: service:chromium; deps: guarded venue on an operator machine with pinned Chrome, scratch home]

## Stage 8.9: Work Views

### Implementation Steps
- [x] 44.1 DH-D-UIWORK-1 (C156): read, page, search and link into a turn's step record in `internal/ui/work`.
- [ ] 44.2 DH-D-UIWORK-4 and 44.3 DH-D-UIWORK-5 (C156): subagent tree with end reasons; team board beside the conversation (read-only timeline, owner default).
- [ ] 44.4 DH-D-UIWORK-6 (C156, opens H-18): workflow node with members and end, without the background-run job id; author `DH-E-UIWORK-2` text.
- [ ] 44.5 DH-D-UIWORK-7, 44.6 DH-D-UIWORK-8 and 44.7 DH-D-UIWORK-9: jobs list with stop, changed and presented files, schedules create/edit/pause/run/delete.
- [ ] 44.8 DH-D-UIWORK-10: agent preset for a new session; record `evidence/DH-S-44.md` and set DH-S-44 `built`.

### Dependencies
- phase-browser-ui-at-parity/stage-conversation-controls-feedback-and-long-sessions
- phase-browser-ui-at-parity/stage-side-panel-terminals-and-sidebar-guarded-batch
- phase-delegation-schedules-and-workflows/stage-agent-messaging-delegation-tools-and-team-board
- phase-delegation-schedules-and-workflows/stage-goals-plan-mode-and-schedule-guarded-batch
- phase-delegation-schedules-and-workflows/stage-foreground-workflows
- phase-core-session-and-context-parity/stage-file-features-task-list-and-loop-reminders

### Test Scenarios
- [ ] Scenario: Folds map to view models -- Given in-memory lineage, board, jobs and schedule folds, When the view models are built, Then each equals the expected struct (TC-33 gate half) [proof: in-process; deps: none]
- [ ] Scenario: Workflow node has no background-run id -- Given a finished workflow run, When the node renders, Then the HTML equals its golden and contains no job id field (H-18) [proof: golden; deps: committed node golden]
- [ ] Scenario: Cancel a job and a workflow in Chromium -- Given the browser lane, When the user stops a running job and a running workflow, Then both end `cancelled` in the views (TC-33 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`]

## Stage 8.10: Web Product First Run and Speed Gate

### Implementation Steps
- [x] 45.1 DH-D-WEBAPP-3 (C157): first run from an empty home to a first answer.
- [x] 45.2 DH-D-WEBAPP-4 (C157): the UI's own window and attention requests (manifest without service worker, no per-user service, owner defaults).
  - [x] Manifest half: `app.webmanifest` with drawn 192/512/maskable-512 and 180 touch icons (`ui/assets/gen_icons.go`), head links on every page, manifest icons counted by the product audit (`TestWebAppManifest`, `TestManifestIconsAreReferenced`, DH-T-WEBAPP-7).
  - [x] Attention half: approval, question and finished-turn notifications. `ui.interaction` feeds `/events/attention` with one `attention` event per pending item, a settled event when it is answered, and one per finished root turn; the every-page `<dsh-notify data-attention>` island holds the `dsh-attention` Web Lock, so one tab per browser listens whatever the choice (turning notifications on takes effect at once); it notifies while `dsh-notify` is on, skips a session a visible tab shows, and a click opens `/sessions/{sid}`; every tab's title carries ● while something waits (DH-ADR-GOUISTACK-9) (`TestAttentionTellsEachWaitingItemOnce`, `TestLaneAttentionNotifies`, DH-E-WEBAPP-4). Also done: the "this browser" card at `/settings/this-browser` (loaded by Settings > General) with the `<dsh-notify>` island and its browser-local `dsh-notify` cookie, the install hint and this browser's sign-out; owner defaults `ui.product` `stopFromUI`/`installHint` (`TestThisBrowserFollowsItsCookie`, DH-T-WEBAPP-8).
- [x] 45.3 DH-D-WEBAPP-5 (C157): truthful host status, stop and host-gone page; the update path stays disabled (M4-DIS-2); author `DH-E-WEBAPP-3` text.
  - [x] Host status: `#product-status` in the shell notices and `/about` (release, commit, profile, home, origin, mode; unclean exit named by its crash report through `diag.Explained`; safe mode; plain HTTP off loopback; listener peer rule, sandbox exposures and third-party notices on `/about`); replaced whole on `product.Changed` by the owner-only `product` stream source; every product route is `access.Owner()`; no update path (`TestStatusRows`, `TestNoUpdatePath`, `TestProductPagesAreTheOwners`, `TestAboutNamesPeerRuleExposuresAndNotices`, `TestProductSourceReplacesStatusOnChanged`, DH-T-WEBAPP-9).
  - [x] Stop: `GET /host/stop` names the running work (`unknown` after 2 s), `POST /host/stop` writes and flushes its answer (`web.ViewThen`) and only then stops, once, through `host.launch`; an answer that cannot be delivered stops nothing; the **Stop the host** entry on `/about` and in the this-browser card loads the confirmation; the work lists commands, running agents, queued input, unsettled jobs and armed schedules; a failed stop is reported and can be retried; owner only, off with `stopFromUI: false` (`TestStopAsk`, `TestStopJoins`, `TestStopAskListsAllWork`, `TestStopFailureIsRetried`, `TestStopAnswersBeforeItStops`, `TestStopEntryLoadsTheConfirmation`, `TestProductInABrowser`, DH-T-WEBAPP-10).
  - [x] Host-gone notice: `#product-gone` in the shell notices names this profile's launch word (`dsh web`) in en and zh and is shown by the stylesheet only while `#ui-state` is reconnecting or stalled; `#ui-state` carries `data-release`, which `/about` matches on the assembled profile (`TestHostGoneNamesTheLaunchWord`, `TestWebappShellGolden`, DH-T-WEBAPP-11). The signed-out page's launch word is A18's sign-in page and is not part of this stage.
  - [x] `DH-E-WEBAPP-3` text: authored in `docs/harness/areas/app-web.md` (Given, When, Then, Cleanup); it runs at 50.9.
- [ ] 45.4 DH-D-WEBAPP-7 and 45.5 DH-D-WEBAPP-8: speed budgets as a gate (`TestBudget*`) and the desktop-duty checklist with the user guide update; record `evidence/DH-S-45.md` and set DH-S-45 `built`; mark slice M4-SL-3 build half complete.
  - [ ] Speed gate. Server half done: `test/bench/web` has the compiled DH-ADR-WEBAPP-7 ceilings, the byte-identical 240-turn workload and median-of-3 reports (`TestBudget*`, DH-T-WEBAPP-13). The workload is journaled into a sqlite home as production events: 240 turns, 40 `read_file` tool calls with their `tool/result` drawn as tool cards, and 20 code fences, with the counts asserted. Opening the session page, the page before it and the slowest earlier page are timed against the ceilings (`TestBudgetOpenSessionPage`, `TestBudgetLoadEarlierPage`, `TestBudgetSlowestEarlierPage`). `TestBudgetResumeBaseline` rebuilds a 100,000-delta live tail (resume-baseline). Browser half, measured in Chromium on `bench.Samples` fresh hosts and browsers over a home seeded by `bench.SeedHome` with the replay model selected in the benchmark session (`testkit/web` `TestLaneSpeedBudgets`, raw samples and medians reported, each judged by `bench.Judge`). It runs the DH-E-WEBAPP-6 path: it opens the session, loads every older page, opens the trajectory view and returns. It then sends in the benchmark session a reply the replay paces at 120 deltas every 16 ms (`replay` `pace`), types a draft that must overlap the reply, and asserts the page ends after turn 241. Judged: open-session, load-earlier-page (the slowest page), first-trajectory-view, enter-to-first-reply, whole-reply (at least 120 x 16 ms, so the pacing is proven), typing-while-streaming and longest-stall (long tasks). Each reply time is taken at a rendering opportunity after the text is in the page (`TestLaneBenchProbeWaitsForAFrame`). The lane found the transcript folding the session's feedback once per assistant message (an N+1 read through `feedbackui.Control`); the footer is now read once per render (`transcript.Options.Footer`, `feedbackui.Controls`). The trajectory page now draws at the session's head (`ui.Page.Cursor`), so its stream no longer replays the 240-turn log into a page without a transcript. The page also holds hidden transcript targets for the live-tail baseline every session stream sends, so the lane's tripwire is clean. The request budget is asserted in the page (`firstLoad`: one navigation, the two streams each connected once, otherwise only fingerprinted recorded assets, no XHR or fetch); the model picker is drawn inline (`composer.Picker`) instead of loading by request. Launch-to-URL (`TestBudgetLaunchToURL`), embedded UI bytes and first-party script bytes (`TestBudgetEmbeddedUIBytes`) and the resume baseline's response bytes are judged against first-measurement constants (`bench.Caps`). Still open: the reference-runner calibration (`DH-E-WEBAPP-6`, 48.15).
  - [x] Desktop-duty checklist test (`ui/product` `TestDesktopDuties`, app-web.md §6.4 against libs/electron.md §2, DH-T-WEBAPP-14) and the user guide update (`docs/guide/install-and-start.md`, `coming-from-desktop.md`, `service-manager.md`).
  - [ ] `evidence/DH-S-45.md` (recorded; every measurement is authored and passes locally), DH-S-45 `built`, M4-SL-3 build half: wait for the reference-runner calibration above.

### Dependencies
- phase-browser-ui-at-parity/stage-plugin-connection-permission-and-skill-pages
- phase-browser-ui-at-parity/stage-work-views
- phase-core-session-and-context-parity/stage-provider-held-open-closure-and-storage-guarded-batch

### Test Scenarios
- [x] Scenario: First-run redirects on an empty home -- Given `dsh web` on an empty temp home, When `/` is requested, Then it redirects to first run, and after a provider is chosen the state persists and `/` serves the chat (TC-34) [proof: service:dsh-process; deps: real `dsh web` on a temp home, loopback client]
- [x] Scenario: Shell HTML and CSP header stable -- Given the product shell, When rendered, Then HTML and the `Content-Security-Policy` header equal their goldens (TC-35) [proof: golden; deps: committed shell goldens]
- [x] Scenario: CSP-violation-free load in Chromium -- Given the browser lane, When the shell loads and the first-run flow completes, Then the recorder logs zero CSP violations (TC-35 browser half) [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`]

# Phase 9: Signed Release and Known Limits

## Dependencies
- phase-browser-ui-at-parity
- phase-platform-acceptance-on-real-systems

## Stage 9.1: Catalogues Operator Guide and Documentation Website

### Implementation Steps
- [x] 46.1 DH-D-TOOLCHAIN-7 (C158, DH-ADR-TOOLCHAIN-10, `DH-T-TOOLCHAIN-10`): `src/harness/tools/catalog` generates the catalogues of tools, events, configuration, services, commands and persisted types from the running registries into committed files under `docs/`; a gate test regenerates them and fails on any difference.
- [x] 46.2 DH-D-TOOLCHAIN-8 (C158, DH-ADR-TOOLCHAIN-15, DH-ADR-10, `DH-T-TOOLCHAIN-13`): the documentation website built from `docs/` with Hugo pinned in `tools/go.mod` only (M4-C-17), never in `src/harness/go.mod`; the site embeds the 46.1 catalogues and the protocol reference. [status: Hugo is pinned in `tools/hugo/go.mod`, the tool module under `tools/` that the modules gate finds at `tools/*/go.mod` (`evidence/DH-S-46.md`)]
- [x] 46.3 DH-D-TOOLCHAIN-9 (C159): the operator guide and safety page -- install, first start, upgrade, uninstall (the program goes, the harness home stays), the runtime prerequisites of impl.md section 3.4 (bwrap, LibreOffice, Git, PowerShell), and what replaced each desktop duty (from 45.5).
- [ ] First GitHub Pages deployment of the site with the catalogues, protocol reference and operator guide through the Pages workflow (D-4, M4-DOD-4); record the URL and deployed commit in `evidence/DH-S-46.md`. [status: `docs.yml` authored; pending -- parked by the operator until the merge and Pages is enabled; recorded `not run` in `evidence/DH-S-46.md`]

### Dependencies
- _none -- start stage_

### Test Scenarios
- [x] Scenario: Six catalogues equal the committed files -- Given the registries of the built binary, When `tools/catalog` regenerates tools, events, configuration, services, commands and persisted types, Then each output equals its committed file byte for byte; adding a fake tool to the registry makes the tools catalogue differ [proof: golden; deps: committed catalogue files under `docs/`]
- [x] Scenario: Hugo stays out of the product module -- Given the committed `src/harness/go.mod` and `tools/go.mod`, When the dependency guard reads them and runs `go list -deps ./cmd/dsh`, Then Hugo appears only in `tools/go.mod` and never in the `dsh` dependency list [proof: service:go-toolchain; deps: gate's Go toolchain over the committed modules]
- [x] Scenario: Operator guide covers the lifecycle -- Given the built site, When the guide page is rendered, Then it equals its golden and contains the sections install, first start, upgrade, uninstall and runtime prerequisites, and the uninstall section states that the harness home is kept [proof: golden; deps: committed `testdata/site/operator-guide.golden`]
- [ ] Scenario: First deployment live -- Given the Pages deployment, When the site URL is fetched, Then it returns 200, the index links the operator guide, the catalogues and the protocol reference, the deployed commit equals the recorded one, and the deployment is not blocked by the missing known-limits pages, which the index does not yet link [proof: service:website-host; deps: GitHub Pages provided by the repository, preflight HEAD request on the URL]

## Stage 9.2: Signed Release Pipeline and Operator Lifecycle

### Implementation Steps
- [ ] 46.4 DH-D-TOOLCHAIN-6 (C159, DH-ADR-TOOLCHAIN-13, DH-ADR-26, DH-ADR-24): `tools/goreleaser` and `release.yml` publish a GitHub Release with one binary per platform and architecture, SHA-256 checksums, the three module tags on one commit, licence notices and the vulnerability check, plus the Python wheels built by the 37.5 tool from the release commit (D-5); no macOS asset.
- [ ] Wheel provenance (M4-C-12): before 46.4 is ticked, the release job lists each release wheel's file name and SHA-256 in `evidence/DH-S-46.md` beside the 39.20 acceptance-wheel values, and refuses to publish if any commit after the S39 closure commit touches `src/sdk/python` (37.3, 37.4), the wheel tool (37.5) or the binary lookup (37.6) unless 39.20 has been rerun against a fresh acceptance wheel after that commit; delete the draft acceptance release once 46.4 is ticked.
- [ ] 46.5 DH-D-ELECTRONBUILDER-1 macOS signing and notarisation: recorded `not run (macos-return-stage)` (D-2, D-4).
- [ ] 46.6 part of DH-D-ELECTRONBUILDER-1 (DH-ADR-ELECTRONBUILDER-3): Windows Authenticode signing of `dsh.exe` in a protected environment holding the certificate; unsigned Windows builds never publish (M4-C-16).
- [ ] 46.7 guarded runner: batch `46.7` runs `DH-E-ELECTRONBUILDER-2` on a scratch Windows machine -- the signed binary runs for a standard user; install, reinstall-upgrade and uninstall; uninstall removes the program and leaves the harness home; record the release asset checksums, the signing identity and the harness-home listing before and after, then set DH-S-46 `built`.
- [ ] Manual check: follow the operator guide word for word on a clean Linux and a clean Windows machine from download to first answer and to uninstall; record every place the guide was wrong (`manual`).

### Dependencies
- phase-signed-release-and-known-limits/stage-catalogues-operator-guide-and-documentation-website

### Test Scenarios
- [ ] Scenario: Release manifest complete -- Given a dry-run release build, When the manifest is generated, Then it equals its golden listing each binary per platform and architecture with its SHA-256, the three module tags on one commit, the licence notices, the vulnerability-check result and each wheel, and has no macOS asset [proof: golden; deps: committed `testdata/release/manifest.golden`]
- [ ] Scenario: Unsigned Windows build cannot publish -- Given a release step whose injected signer returns an error, When the publish step evaluates, Then it returns non-zero and the injected release client records no create call [proof: in-process; deps: none -- release-step function with a failing signer fake and a recording client]
- [ ] Scenario: Python change after S39 blocks publication -- Given an injected commit list after the S39 closure commit that touches `src/sdk/python/harness/session.py` and no later 39.20 rerun, When the provenance check runs, Then it fails naming step 39.20; with a list touching only the Windows signing config it passes [proof: in-process; deps: none -- commit list and evidence values injected]
- [ ] Scenario: Wheel provenance recorded -- Given the committed S39 and S46 evidence records, When the provenance check reads them, Then every release wheel has a SHA-256 listed beside the acceptance-wheel SHA-256 for the same platform [proof: golden; deps: committed `evidence/DH-S-39.md` and `evidence/DH-S-46.md`]
- [ ] Scenario: Signed binary lifecycle keeps the home -- Given a scratch Windows machine with a seeded harness home containing one session, When `DH-E-ELECTRONBUILDER-2` installs, upgrades and uninstalls as a standard user, Then `Get-AuthenticodeSignature` reports `Valid`, `dsh.exe` is gone after uninstall, and the before-and-after listing shows the harness home and its session database unchanged [proof: service:clean-vm; deps: guarded venue on a fresh Windows VM, `service:signing-identity` in the protected environment]

## Stage 9.3: Known Limit Rows of Tools Sessions and Execution

### Implementation Steps
- [ ] Define the S47 publication set once, in `tools/harness-trace` (C160): every row of the merged `docs/harness/trace/ledger.jsonl` with `stage: DH-S-47` (audited 2026-11-30: 178 rows = 45 platform limits + 133 scope boundaries, matching the impl.md baseline; 177 come from `trace/fragments/K1.jsonl` and 1, `UP-DEBT-found.Q3.1`, from `trace/fragments/Q3.jsonl`; after [DH-ADR-41](../../harness/design.md#dh-adr-41) on 2026-12-03 the set is 177 rows = 44 platform limits + 133 scope boundaries, because `UP-DEBT-limit.packages.account.deepseek-account.1` is now resolved), plus the fixed D-7 inclusion list of 9.4; the per-area counts below are the ledger's, not impl.md's first-review counts (impl.md DH-S-47: "the exit-evidence table lists every unit ID as the ledger holds it"); the evidence record states the per-area deltas (views 5 not 4, execution 20 not 21, sandbox 14 not 12, mcp 19 not 17, host 2 not 3; total unchanged at 178).
- [ ] Add a `platform` column to every publication row, taken from the register's section 6 "Platform or third party" column (`linux`, `windows`, `macos`, `linux+windows`, `macos+windows`, or `any` for Go-runtime limits and all scope boundaries); write it into the page text and the exit table.
- [ ] 47.1..47.4 page text for tools (6), llm (3), session store (5) and session views (5) under `docs/harness/limits/` (C160); confirm the detached tool result says "outcome unknown" and add a local test asserting that text.
- [ ] 47.5 filesystem (8) and 47.6 execution (20); confirm the text tools refuse non-UTF-8 with a message saying so, and that "jobs and terminals end with the host" appears in `dsh job list` help; add a local test per surface.
- [ ] 47.7 sandbox and SSH (14, including `UP-DEBT-found.Q3.1`: `dsh sandbox status` prints the unaudited statement of DH-ADR-SANDBOX-11) and 47.8 ptc (8); confirm `dsh sandbox status` reports `partial` and lists each exposure on the running machine.
- [ ] Verify each row against the built product on its own platform (M4-C-21): `any`/`linux` rows on the WSL lane with the release candidate; `windows` rows on the Windows host, or by citing an existing DH-S-32/DH-S-39 Windows run id whose recorded output shows the same behaviour; `linux+windows` rows on both; `macos+windows` rows on the Windows host, with the macOS half recorded `not run (macos-return-stage)`; `macos` rows recorded `not run (macos-return-stage)` with page text only (D-2). Each observation records run id, platform, command and observed text in `evidence/DH-S-47.md`; a row that proves wrong is sent back to its area specification, not edited here.

### Dependencies
- phase-signed-release-and-known-limits/stage-signed-release-pipeline-and-operator-lifecycle

### Test Scenarios
- [ ] Scenario: Publication set equals the ledger -- Given the committed `ledger.jsonl`, When the publication-set builder runs, Then it yields 177 DH-S-47 rows (44 platform limits, 133 scope boundaries) plus the 2 D-7 rows, includes `UP-DEBT-found.Q3.1`, and the per-area counts for 47.1..47.8 are 6, 3, 5, 5, 8, 20, 14, 8 [proof: golden; deps: committed `docs/harness/trace/ledger.jsonl` and fragments]
- [ ] Scenario: Builder reads the merged ledger, not one fragment -- Given an injected ledger slice where one DH-S-47 row comes from a non-K1 fragment, When the builder runs, Then that row is in the set; a builder fed only K1 rows reports one row short [proof: in-process; deps: none -- ledger rows injected]
- [ ] Scenario: Observation platform matches the row -- Given a copy of the exit table in `t.TempDir()` where a `windows` row cites only a WSL run id and a `macos` row cites a run, When the closure check runs, Then it fails naming both rows; with the Windows row citing a Windows run id (new or reused from DH-S-39) and the macOS row reading `not run (macos-return-stage)`, it passes [proof: service:tempfs; deps: `t.TempDir()` exit-table copies]
- [ ] Scenario: Product states the limit -- Given a detached fake tool that ignores cancellation and a Latin-1 file in `t.TempDir()`, When the tool is cancelled and `read_file` opens the file, Then the tool result contains "outcome unknown" and the read fails with the UTF-8-only message [proof: service:tempfs; deps: `t.TempDir()` fixture files]
- [ ] Scenario: Sandbox status shows partial and the unaudited statement -- Given the release candidate on the WSL lane and on the Windows host, When `dsh sandbox status` runs, Then each prints `partial`, one line per exposure listed on the 47.7 page for that platform, and the DH-ADR-SANDBOX-11 statement [proof: service:linux-wsl; deps: `wsl.sh` lane with bwrap installed and `service:windows-host` on `win.ps1`]

## Stage 9.4: Known Limit Rows of Delegation Context and Connectors

### Implementation Steps
- [ ] 47.9 subagents and teams (26) and 47.10 jobs, schedules, goals and plan mode (13) page text.
- [ ] 47.11 context, compaction and skills (30) page text.
- [ ] 47.12 mcp, language servers, web and connectors (19), 47.13 documents (3), 47.14 interactions and credentials (15; 16 before [DH-ADR-41](../../harness/design.md#dh-adr-41) resolved `UP-DEBT-limit.packages.account.deepseek-account.1`) and 47.15 host and telemetry (2); confirm each document tool reports `unavailable` with the missing program's name and the permissions page names the design.md section 6 gaps present on this machine; add a local test per surface.
- [ ] D-7 inclusion (M4-C-24): both ids already exist in the ledger with `stage: DH-S-35`, `class: unresolved` (`UP-DEBT-limit.packages.llm.llm-deepseek-account.4` in `K1.jsonl` line 8: reasoning-effort levels not read from the vendor listing, so no effort selector is exposed; `UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245` line 187: vendor business error codes surface as the generic provider error with the numeric code). Do not add new rows and do not change their ledger stage (DH-S-35 keeps them as unresolved); add them by id to a fixed `d7Units` list in the publication-set builder, published under a "Vendor contract gaps (D-7)" group. Record the publication total 177 + 2 = 179 in `evidence/DH-S-47.md`.
- [ ] Verify each row against the built product with the 9.3 platform rule (M4-C-21), including both D-7 rows: no effort selector in the composer, and a vendor business code returns the generic provider error carrying the code.

### Dependencies
- phase-signed-release-and-known-limits/stage-signed-release-pipeline-and-operator-lifecycle

### Test Scenarios
- [ ] Scenario: Per-area counts from the ledger -- Given the committed ledger, When the builder counts 47.9..47.15, Then the counts are 26, 13, 30, 19, 3, 15, 2 [proof: golden; deps: committed `docs/harness/trace/ledger.jsonl`]
- [ ] Scenario: D-7 rows are members of the publication set exactly once -- Given the committed ledger, When the publication set is built, Then both D-7 ids are members (not merely present in the ledger), each appears once, the ledger still records them `stage: DH-S-35`, the set has 179 unique ids, and their page descriptions are reasoning-effort listing fields and vendor business error codes respectively [proof: golden; deps: committed ledger and generated set listing `testdata/limits/set.golden`]
- [ ] Scenario: Vendor business code surfaces as the generic error -- Given a fake vendor endpoint on loopback returning HTTP 200 with business code `40001`, When a turn calls the provider, Then the turn ends with the generic provider error showing `40001` and no code-specific text [proof: service:loopback-http; deps: `httptest.Server` fake vendor]
- [ ] Scenario: Missing program named -- Given a PATH seam without `soffice`, When the document tool runs, Then it reports `unavailable` naming `soffice` [proof: in-process; deps: none -- PATH injected]

## Stage 9.5: Known Limits Pages Publication

### Implementation Steps
- [x] 47.16 DH-D-TOOLCHAIN-10 (C160): generate the known-limits pages from the S47 publication set (not from `K1.jsonl` alone, which would miss `UP-DEBT-found.Q3.1`) into the site.
- [ ] Redeploy GitHub Pages (second deployment, M4-DOD-4/-5) and record the URL and deployed commit in `evidence/DH-S-47.md`.
- [ ] Run `tools/harness-trace` link check over the publication set: all 179 ids resolve to a page anchor; complete the exit table (unit id, platform, page, product surface, asserting test, observation run id or `not run (macos-return-stage)`); manual check of one observed limit per step; set DH-S-47 `built`.

### Dependencies
- phase-signed-release-and-known-limits/stage-catalogues-operator-guide-and-documentation-website
- phase-signed-release-and-known-limits/stage-signed-release-pipeline-and-operator-lifecycle
- phase-signed-release-and-known-limits/stage-known-limit-rows-of-tools-sessions-and-execution
- phase-signed-release-and-known-limits/stage-known-limit-rows-of-delegation-context-and-connectors

### Test Scenarios
- [x] Scenario: Every publication row has a page -- Given the committed ledger, the generated pages and the recorded total 179, When the `harness-trace` link check runs, Then 179 ids resolve and zero are missing; removing the `UP-DEBT-found.Q3.1` anchor makes it fail naming that id [proof: golden; deps: committed ledger, generated pages and evidence record]
- [ ] Scenario: Every row was observed on its platform -- Given the committed exit table, When the closure check runs, Then each of the 179 rows has a page anchor and either a run id from its own platform or `not run (macos-return-stage)` for a `macos` row (and for the macOS half of a `macos+windows` row), and each row with a product surface names an asserting test that exists in the repository [proof: golden; deps: committed `evidence/DH-S-47.md`]
- [ ] Scenario: Pages live -- Given the redeployed site, When the known-limits index is fetched, Then it returns 200 and lists every area group and the D-7 group [proof: service:website-host; deps: GitHub Pages, preflight HEAD request]

## Stage 9.6: Zone Data Source in Host Status

### Implementation Steps
Stage 10.2 found this gap on 2026-12-06. `DH-E-UTIL-3` (48.1) and `DH-E-JOBS-6` (48.8) pass only when a diagnostic names the embedded zone data as the source ([DH-LIB-TEMPORAL-R9](../../harness/libs/js-temporal-polyfill.md), [DH-E-UTIL-3](../../harness/areas/util-test-support.md#dh-e-util-3), [DH-E-JOBS-6](../../harness/areas/jobs-schedule-goal-plan.md#dh-e-jobs-6)). `caltime.ZoneDataSource` (23.17) works out that source, but nothing in the product calls it, so no released `dsh` reports it. This stage makes the host report it in `dsh status`, the host status both scenarios read. It then cuts a new candidate, so stages 10.2 and 10.3 run those rows against a build that has the report. The steps finish 23.17 and 30.1; impl.md has no step of its own for this.
- [x] 23.17 DH-D-UTIL-11 (C96, DH-LIB-TEMPORAL-R9): give `caltime.ZoneDataSource` seams for the environment lookup, the file probe and the Go root. A local test can then reach each of its four answers (`ZONEINFO=<value>`, `system:<dir>`, `goroot:<zip>`, `embedded`) on any lane. The search order and the released behaviour do not change.
- [x] 30.1 DH-D-JOBS-4 (C126): add `ZoneData string` (JSON `zoneData`) to `host/launch.Status`, set once at host start from `caltime.ZoneDataSource()`. `dsh status` shows it for each live host: the text output adds the line `zone data: <source>` under the host's line, and `--json` carries `zoneData`. An unreachable host's entry has no zone line. Update the `dsh status` help and the CLI surface golden (TC-26) in the same commit.
- [ ] Cut a new release candidate through the 46.4 pipeline from the commit that lands this stage. Record its tag, archive checksums and `dsh --version` in `evidence/DH-S-48.md`, so the 10.1 install and the 48.1 and 48.8 rows use it. Earlier candidates do not report the zone source, so they cannot pass those rows.

### Dependencies
- phase-signed-release-and-known-limits/stage-signed-release-pipeline-and-operator-lifecycle

### Test Scenarios
- [x] Scenario: Each zone-data answer is reachable -- Given injected seams for `ZONEINFO`, the system directories and the Go root, When `ZoneDataSource` runs with (a) `ZONEINFO=custom.zip`, (b) only `/usr/share/zoneinfo/UTC` present on a non-Windows lane, (c) only `<goroot>/lib/time/zoneinfo.zip` present, (d) none of them, Then it returns `ZONEINFO=custom.zip`, `system:/usr/share/zoneinfo/`, `goroot:<goroot>/lib/time/zoneinfo.zip` and `embedded` respectively [proof: in-process; deps: none -- seams injected]
- [x] Scenario: `dsh status` names the zone data source -- Given a real `dsh web` started on a temp home with `ZONEINFO` set to a copy of Go's `zoneinfo.zip` in `t.TempDir()`, When `dsh status` and `dsh status --json` run from a second process, Then the text output has the line `zone data: ZONEINFO=<that path>` and the JSON host entry has `zoneData` equal to `ZONEINFO=<that path>` [proof: service:dsh-process; deps: two real `dsh` processes on one temp home, `testkit/dshbin` binary]
- [x] Scenario: Status surface golden -- Given the built `dsh`, When `dsh help --all --json` is compared with `testdata/cli/surface.golden`, Then they are equal and the `status` entry documents the `zone data` line and the `zoneData` field [proof: golden; deps: committed surface golden, `testkit/dshbin` binary]
- [ ] Scenario: The new candidate reports embedded zone data -- Given the candidate cut by this stage installed on the clean Windows VM (no Go, `ZONEINFO` unset), When its host starts on an empty home and `dsh status` runs, Then the output has the line `zone data: embedded` [proof: service:clean-vm; deps: `DSH_CLEAN_VM_WIN` OpenSSH alias, the 10.1 `rc-preflight` install of the new tag]

# Phase 10: UI and Release Candidate Acceptance

## Dependencies
- phase-signed-release-and-known-limits

## Stage 10.1: Release Candidate Acceptance Preflight

### Implementation Steps
- [ ] Confirm the DH-S-48 entry: DH-S-40..DH-S-47 built, guarded 42.8, 43.9, 46.7 passed, M3 step 22.12 done (D-1).
- [ ] Add preflights for `chromium`, `firefox`, `windows-host`, `linux-wsl` and `clean-vm`; Safari and macOS rows are pre-filled `not run (macos-return-stage)`.
- [ ] Install the release candidate from the 46.4 release on each machine and record its version and checksum.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Entry refuses an unbuilt stage -- Given an evidence set where DH-S-45 is not `built`, When the DH-S-48 entry check runs, Then it fails naming DH-S-45 [proof: in-process; deps: none -- entry check over fixture records]
- [ ] Scenario: Candidate checksum matches -- Given the downloaded candidate, When its SHA-256 is compared with the release checksums file, Then they match [proof: service:windows-host; deps: provided Windows and `service:linux-wsl` machines, release download preflight]

## Stage 10.2: Release Candidate Shell and Page Policy Scenarios

### Implementation Steps
- [ ] 48.1 run `DH-E-ELECTRONBUILDER-1`, `DH-E-BUNDLE-4`, `DH-E-UTIL-3` and the remaining 48.1 ids from impl.md.
- [ ] 48.2 run `DH-E-WEBAPP-1`, `-2`; 48.3 run `DH-E-WEBAPP-4`, `DH-E-GOUISTACK-4`.
- [ ] 48.4 run `DH-E-UICONV-2`, `DH-E-GOUISTACK-3`; 48.5 run `DH-E-UICORE-4`, `DH-E-UIKIT-3`.

### Dependencies
- phase-ui-and-release-candidate-acceptance/stage-release-candidate-acceptance-preflight

### Test Scenarios
- [ ] Scenario: Shell scenarios pass in Chromium -- Given the candidate on Linux and Windows, When 48.1..48.5 run in Chromium, Then every row records `pass` [proof: service:chromium; deps: pinned Chrome via `DSH_BROWSER`, `service:windows-host` and `service:linux-wsl`]
- [ ] Scenario: Firefox checklist -- Given Firefox on the same machines, When the manual checklist for 48.2..48.5 runs, Then each row records `pass` with the tester and date; Safari rows read `not run (macos-return-stage)` [proof: service:firefox; deps: operator-installed Firefox, manual checklist]

## Stage 10.3: Composer Chat and Conversation Scenarios

### Implementation Steps
Operator decision (2026-12-07), as for Stage 10.2: this stage merges its runner, scenario tests and record with every row of 48.6..48.10 recorded `not run`. Its live Chromium runs need the release candidate (`DSH_BIN`, `DSH_RELEASE_TAG`), a pinned Chrome (`DSH_BROWSER`), the rows' `DSH_SCENARIO_<ID>_UI` / `_LAYER` drivers and a signed-in `claude-code` route, none of which the lab has yet, and DH-S-48's entry is not met; they run, and the rows record `pass`, once both are ready.
- [ ] 48.6 run `DH-E-UICHAT-1`, `DH-E-LEXICAL-1`; 48.7 run `DH-E-UICHAT-2`, `-3`, `-4`.
- [ ] 48.8 run `DH-E-UICONV-3`, `-6`, `DH-E-JOBS-5`, `DH-E-JOBS-6`.
- [ ] 48.9 run `DH-E-BUNDLE-1`, `-2`; 48.10 run `DH-E-VIEW-6`, `DH-E-LLM-5`.

### Dependencies
- phase-ui-and-release-candidate-acceptance/stage-release-candidate-acceptance-preflight

### Test Scenarios
- [ ] Scenario: Chat rows are recorded not run until the entry -- Given DH-S-48's entry is not met, When `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n>` runs each of 48.6..48.10 on lanes win and wsl, Then it is refused before any row starts, and the DH-S-48 record has a Scenarios row for every Linux and Windows half of those rows reading `not run (entry refused)` and every Safari half reading `not run (macos-return-stage)`, never `pass` [proof: in-process; deps: none]
- [ ] Scenario: A missing lab input fails the row, never skips it -- Given the entry is met but `DSH_BROWSER`, `DSH_BIN` or the signed-in model route is absent, When a 48.6..48.10 row runs, Then its preflight records `fail (preflight: <input>)` naming the missing input, no scenario test starts, and DH-S-48 stays open [proof: in-process; deps: none]
- [ ] Scenario: A missing DSH_BIN fails every row at its release-candidate preflight -- Given the entry is met, a stand-in Chrome that identifies itself as the pinned Chrome for Testing build to the `chromium` preflight (no browser is downloaded or started, so no network is needed) and an answering model route are provided and `DSH_RELEASE_TAG` is set but `DSH_BIN` is not, When each step of 48.6..48.10 runs on this host's lane, Then each step selects exactly its chat rows, every row passes the host, model-route and `chromium` checks and records `fail (preflight: release-candidate)` naming `DSH_BIN`, no scenario test starts, and DH-S-48 stays open [proof: in-process; deps: none]
- [ ] Scenario: The chat rows of this lane are steps 48.6 to 48.10 -- Given the DH-S-48 row table, When the rows of this host's lane are selected for steps 48.6..48.10, Then they are exactly `DH-E-UICHAT-1`, `DH-E-LEXICAL-1` (48.6), `DH-E-UICHAT-2`, `-3`, `-4` (48.7), `DH-E-UICONV-3`, `-6`, `DH-E-JOBS-5` (48.8), `DH-E-BUNDLE-1`, `-2` (48.9) and `DH-E-VIEW-6`, `DH-E-LLM-5` (48.10), each bound to its scenario test; `DH-E-JOBS-6` keeps impl.md's step 48.1 and runs on the clean Windows VM only, so it is not a row of this selection [proof: in-process; deps: none]
- [ ] Scenario: Chat scenarios pass with a real model -- Deferred, required later (operator decision above): not run until DH-S-48's entry is met and the lab inputs exist; until then it is deselected, never recorded as a pass, and the stage stays open. Given the release candidate installed by `harness-gate rc-preflight`, the signed-in `claude-code` route answering a one-turn request and the pinned Chromium, When each row of 48.6..48.10 runs in Chromium against the candidate with `DSH_E2E_S103_VENUE=chromium` on lanes win and wsl, Then every row records `pass`; a missing input fails the row [proof: service:chromium; deps: DH-S-48 entry met (Stage 10.1) and the 46.4 candidate installed, then venue `DSH_E2E_S103_VENUE=chromium` on `service:windows-host` and `service:linux-wsl` with `DSH_BIN`, `DSH_RELEASE_TAG`, pinned Chrome via `DSH_BROWSER`, the rows' `DSH_SCENARIO_<ID>_UI` / `_LAYER` drivers and `service:model-route-claude-code` signed in]
- [ ] Scenario: Input methods in Firefox -- Deferred, required later (operator decision above): not run until DH-S-48's entry is met and the lab inputs exist; until then it is deselected, never recorded as a pass, and the stage stays open. Given the release candidate installed by `harness-gate rc-preflight`, the signed-in `claude-code` route and the pinned Firefox (`DSH_FIREFOX`, else Firefox 140.0.2) with Gecko's test input method, When `DH-E-LEXICAL-1` runs in Firefox with `DSH_E2E_S103_VENUE=firefox`, Then the composed text lands once, nothing is sent while composing and the row records `pass`. It proves the composer handles Gecko's composition events, not an operating-system input method; that stays the `DH-E-LEXICAL-1` item of the DH-S-48 Firefox checklist, walked by hand [proof: service:firefox; deps: DH-S-48 entry met (Stage 10.1) and the 46.4 candidate installed, then venue `DSH_E2E_S103_VENUE=firefox` on `service:windows-host` or `service:linux-wsl` with `DSH_BIN`, `DSH_RELEASE_TAG`, the pinned Firefox (or the operator's `DSH_SCENARIO_LEXICAL1_FIREFOX_UI`) and `service:model-route-claude-code` signed in]

## Stage 10.4: Files Terminals Settings and Work View Scenarios

### Implementation Steps
- [ ] 48.11 run `DH-E-UISIDE-2`, `-5`, `DH-E-API-4`; 48.12 run `DH-E-UISIDE-3`, `DH-E-API-3`, `DH-E-EXEC-9`, `DH-E-API-5`.
- [ ] 48.13 run `DH-E-UISET-6`, `DH-E-HOST-6`.
- [ ] 48.14 run `DH-E-UIWORK-1`, `-3`, `-4`, `-5`, `DH-E-FS-6`; 48.15 run `DH-E-WEBAPP-6`, `DH-E-UICONV-7`.

### Dependencies
- phase-ui-and-release-candidate-acceptance/stage-release-candidate-acceptance-preflight

### Test Scenarios
- [ ] Scenario: Side panel and settings pass -- Given the candidate, When 48.11..48.13 run in Chromium on Linux and Windows, Then every row records `pass` [proof: service:chromium; deps: pinned Chrome, `service:windows-host` and `service:linux-wsl`]
- [ ] Scenario: Work views pass -- Given a session with subagents, jobs and a workflow, When 48.14 and 48.15 run, Then every row records `pass` [proof: service:chromium; deps: pinned Chrome, signed-in model route preflight]

## Stage 10.5: M4 Closure and Enabling Table

### Implementation Steps
- [ ] Write the DH-S-48 `ClosureRecord`; every required row `pass`, macOS and Safari rows excluded.
- [ ] Regenerate the enabling table per feature and platform; features without a passing row stay disabled (M4-I-10).
- [ ] Set `acceptance-index.yaml` `built-through: DH-S-48` and update the held-open register (H-6, H-8, H-15..H-18, H-20, H-22 status).
- [ ] Run the gate plus `harness-trace verify` (M4-DOD-10); mark M4-SL-3 complete.

### Dependencies
- phase-ui-and-release-candidate-acceptance/stage-release-candidate-shell-and-page-policy-scenarios
- phase-ui-and-release-candidate-acceptance/stage-composer-chat-and-conversation-scenarios
- phase-ui-and-release-candidate-acceptance/stage-files-terminals-settings-and-work-view-scenarios
- phase-connectors-plugins-credentials-and-operations/stage-withdraw-vendor-account-sign-in

### Test Scenarios
- [ ] Scenario: Closure needs every required row -- Given the committed DH-S-48 record, When closure runs, Then DH-S-48 is `closed`; a copy with one Chromium row `fail` stays `open` [proof: golden; deps: committed `evidence/DH-S-48.md` and a mutated copy in `t.TempDir()`]
- [ ] Scenario: Trace verify clean -- Given the final repo state, When `harness-trace verify` runs, Then it exits 0 with no orphan or unresolved ids [proof: golden; deps: committed trace fragments and acceptance index]
- [ ] Scenario: Feature without a pass stays disabled -- Given an enabling-table input where a feature passes only on Linux, When the table is generated, Then it is enabled on Linux and disabled on Windows and macOS [proof: in-process; deps: none]
