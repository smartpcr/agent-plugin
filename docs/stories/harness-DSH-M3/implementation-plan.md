---
title: "dsh M3 -- the web UI, a first working harness"
storyId: "harness:DSH-M3"
---

> **Livedoc.** Tick a box only when the work it names has merged (steps) or the proof it names has passed and is recorded (scenarios). This plan executes [impl.md](../../harness/impl.md) stages [DH-S-19](../../harness/impl.md#dh-s-19) to [DH-S-22](../../harness/impl.md#dh-s-22) in impl.md's order, with impl.md's step ids (19.1..22.12), under the contract of [tech-spec.md](tech-spec.md) (scope sec. 3, constraints M3-C-1..15, operator decisions M3-DEC-1..7, definition of done M3-DOD-1..7) and the design of [architecture.md](architecture.md) (components C58..C86, routes sec. 5.3, Test & Environment Contract rows TC-01a..TC-26m, `service:*` names). Scenario scripts are owned by [e2e-scenarios.md](e2e-scenarios.md). M1 and M2 decisions ([../harness-DSH-M1/decisions.md](../harness-DSH-M1/decisions.md)) stay in force; a step that follows one cites it by name.
>
> **Reading the tags.** Every step names its impl.md step id, its deliverable (`DH-D-*`) and component (`C*`). Every scenario carries `[proof: ...; deps: ...]` with the four proof kinds of architecture.md's contract: `in-process` (logic, zero external I/O), `golden` (a committed snapshot is the oracle), `service:<name>` (an ephemeral gate-host service -- `sqlite-embedded`, `loopback-http`, `tempfs`, `dsh-process`, `go-toolchain` -- or a provided service reached only through its preflight -- `chromium`, `model-route-claude-code`, `linux-scratch-home`, `windows-host`, `second-machine`, `trusted-tls-proxy`, `firefox-geckodriver`), `lab` (not used: M3 has no lab row). Persisted or external state is never `in-process`. Only `in-process` and `golden` rows are proved inline by the implementing step (architecture.md "Rules for downstream documents" rule 1).
>
> **Two orders (M3-DEC-1, operator decision `m3-entry-records`).** *Code* of Phases 2 to 4 may be written and merged now, against the M2 contracts in the tree, in the dependency order below. *Records and runs* -- any stage record, step tick, guarded batch (Stages 2.12, 4.13), manual check (Stages 2.11, 3.14) and every Phase 5 run -- wait for `harness-gate entry --story harness:DSH-M3` (Stage 1.2) to pass. Merged code is not "built"; "built" is decided by `harness-gate ready --stage DH-S-n --built`, never by code in the tree. *Built* and *done* are never merged (M2-C-3).
>
> **Venues (M3-C-15).** `gate` (`tools/harness-gate/lanes/win.ps1`, `lanes/wsl.sh`, hosted CI; Go `1.27.4`) runs only `in-process`, `golden` and ephemeral `service:*` rows and never needs a browser. `browser-lane` is a separate required hosted CI job on `ubuntu-latest` and `windows-latest` (Stage 4.12). `guarded` and `acceptance` run on the lane machines with `DSH_BROWSER` pointing at a pinned Chrome for Testing. Every Chromium venue calls `browser.Preflight` first (Stage 1.3), which fails the run and never skips.
>
> **Outcome of this plan (M3-DEC-2, M3-DOD-7).** Step 22.12 stays open (Firefox `manual`, Safari `not run`), so this plan ends with "S22 steps 22.1 to 22.11 passed; 22.12 open; M3 reached: no". No box in this document claims S22 or M3 closed.

# Phase 1: M3 Entry and Evidence Scaffolding

## Dependencies
- _none -- start phase_

## Stage 1.1: M3 Evidence Records and Closure Skeleton

### Implementation Steps
- [ ] Create `docs/stories/harness-DSH-M3/evidence/DH-S-19.md`, `DH-S-20.md`, `DH-S-21.md`, `DH-S-22.md` in the impl.md sec. 7.3 form used by `docs/stories/harness-DSH-M2/evidence/DH-S-12.md` (environment, commit, scenario, browser name and version, result, artifacts, closure status), each starting `Closure status: open`, each with a step table (19.1..19.7, 20.1..20.15, 21.1..21.13, 22.1..22.12) whose rows read `not built` / `not run`, and an "Owner defaults (M3-C-10)" table citing decision `m3-unconfirmed-defaults`: S19 the six continuation failure codes; S20 the on-screen name `dsh` with a neutral mark (I5 Q2), phones best effort (U-K2-10), F-5 import-map hash sources.
- [ ] Create `docs/stories/harness-DSH-M3/evidence/closure.md` with one row per deliverable of tech-spec sec. 3.2 (33 rows: API-2, API-3, API-4, API-5, HOST-8, API-6; UICORE-7, -1, -3, -4, HOST-10, UICORE-2, -5, -6, UIKIT-1, -2, -3, -4, -5, -9, -10; UICONV-2, UICHAT-1, UICHAT-6, UICONV-1, -3, -4, -6, UISIDE-1, UISIDE-8, WEBAPP-2, WEBAPP-1, WEBAPP-6), prefilled with its class from tech-spec sec. 3.2 ("done when built", "done when 22.1..22.11 pass", "done only when 22.12 passes", "built, done later at S32/S42/S48/S58", "built, held open"); five rows for earlier deliverables this story finishes (STORAGE-7, HUMAN-1, BOOT-7, HUMAN-5, HOST-1); five held-open rows (H-5, H-6, H-8, H-9, H-22) with their closing steps (23.13, 25.8, 41.10, 34.8, 43.2); an "M2 blockers" table copied from `docs/stories/harness-DSH-M2/evidence/closure.md` (M3-R-01); and the line `M3 reached: no` naming every open step.
- [ ] Extend `test/harness/acceptance-index.yaml` (C86): keep the existing `DH-S-19` (STORAGE-1), `DH-S-21` (BOOT-2) and `DH-S-22` (BOOT-1, HUMAN-6, HOST-1, HOST-2, BUNDLE-3) entries; add `DH-S-21` DH-E-HUMAN-2 and the missing `DH-S-22` entries DH-E-WEBAPP-5, DH-E-API-1, DH-E-API-2, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2, DH-E-UICORE-1, -2, -3, DH-E-UIKIT-1, -2, -5, DH-E-UICONV-1, DH-E-UICHAT-5, DH-E-HUMAN-1, DH-E-HUMAN-7; add the authored-here, run-later entries DH-E-UICONV-2 and DH-E-API-5 under `DH-S-48`, DH-E-UICONV-4 under `DH-S-39`, DH-E-UICONV-5 under `DH-S-32`; give every M3 entry an `env:` tag (`replay`, `real-model`, `no-model`) copied from tech-spec sec. 4.2 and a YAML comment naming its TC row and venue; `built-through` stays `DH-S-11`.
- [ ] Extend `tools/harness-gate/stageclose.go` (`ready` and `close`) for M3-C-6 and M3-C-7: a record row whose index entry reads `env: real-model` and whose row reads `env: replay` is a blocker `replay-not-real-model`; a row reading `manual` or `not run` is a blocker `manual-is-not-passed` / `not-run-is-not-passed`; a scenario that lists more than one browser (UICONV-1 per M3-DEC-4; the 22.12 repeats per M3-DEC-3) needs a `passed` row per browser.
- [ ] Commit immutable fixtures `tools/harness-gate/testdata/closure/m3_real_model_replay/`, `m3_manual_row/` and `m3_multi_browser/` (index plus one record each) and their `expected.golden` lines; tests read these fixtures only, never the live `docs/stories/harness-DSH-M3/evidence/` records.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: Replay row never passes a real-model entry -- Given an in-memory index listing DH-E-HUMAN-1 under `DH-S-22` with `env: real-model` and an in-memory record whose only DH-E-HUMAN-1 row reads `env: replay, result: passed`, When the `ready` predicate evaluates `DH-S-22`, Then it returns exactly one blocker `replay-not-real-model` naming DH-E-HUMAN-1; with a second row `env: real-model, result: passed` it returns none (M3-C-6) [proof: in-process; deps: none -- index and record are string fixtures]
- [ ] Scenario: Manual and multi-browser rows block -- Given an in-memory record where DH-E-UIKIT-5 reads `browser: firefox, result: manual` and DH-E-UICONV-1 has only `browser: chromium, result: passed`, When `ready --stage DH-S-22` evaluates, Then it returns `manual-is-not-passed` for DH-E-UIKIT-5 and one `missing-browser` blocker each for `firefox` and `safari` on DH-E-UICONV-1 (M3-C-7, M3-DEC-4) [proof: in-process; deps: none]
- [ ] Scenario: Subcommands over the new fixtures -- Given the committed trees `testdata/closure/m3_real_model_replay/`, `m3_manual_row/`, `m3_multi_browser/`, When `harness-gate ready --stage DH-S-22 --root <tree>` runs on each, Then exit codes and stdout equal the committed `testdata/closure/expected.golden` lines [proof: golden; deps: committed immutable fixture trees are the input, the committed golden is the oracle]
- [ ] Scenario: Live index lists every M3 scenario -- Given the committed `test/harness/acceptance-index.yaml`, When the index test loads it, Then each of the 23 scenarios of tech-spec sec. 4.2 and the 4 of sec. 4.5 appears exactly once under the stage tech-spec names, each M3 entry has an `env:` tag, and `built-through` is unchanged at `DH-S-11` [proof: golden; deps: the committed index file is both input and oracle; no service]
- [ ] Scenario: Closure skeleton has every row -- Given the committed `docs/stories/harness-DSH-M3/evidence/closure.md`, When the evidence parser in `tools/harness-gate/evidence.go` reads it, Then it finds 33 deliverable rows, 5 earlier-deliverable rows, 5 held-open rows and the line `M3 reached: no` [proof: golden; deps: committed record is the input; expected counts are committed in `testdata/closure/m3_skeleton.golden`]

## Stage 1.2: M2 Closure Entry Check for M3

### Implementation Steps
- [ ] Extend `tools/harness-gate/entry.go` (`runEntry`) with `--story harness:DSH-M3` (M3-DEC-1): every `docs/stories/harness-DSH-M2/evidence/DH-S-12.md` .. `DH-S-18.md` reads `Closure status: closed`; `docs/stories/harness-DSH-M2/evidence/closure.md` reads `M2 reached: yes`; the M2 entry condition (`--story harness:DSH-M2`: M1 closed) also holds; `built-through` in `test/harness/acceptance-index.yaml` is at least `DH-S-18`. It exits non-zero naming each unmet condition.
- [ ] Add `--for s22` to the M3 entry (impl.md DH-S-22 "Entry"): additionally requires `DH-S-17` `closed` and `harness-gate ready --stage DH-S-21 --built` to pass with the 21.13 rows (DH-E-HUMAN-2, DH-E-BOOT-2) `passed`.
- [ ] Commit immutable fixtures `tools/harness-gate/testdata/entry/m2_open/` (seven M2 records, closure `M2 reached: no`, `built-through: DH-S-11`), `m2_closed/` (seven closed records, `M2 reached: yes`, `built-through: DH-S-18`) and `m2_closed_s21_open/` (as `m2_closed` plus an M3 `DH-S-21.md` reading `not built`), and their goldens `m2_open.golden`, `m2_closed_s21_open.golden`.
- [ ] Document in `tools/harness-gate/README.md` that `harness-gate entry --story harness:DSH-M3` is the mandatory first command of the guarded batches (Stages 2.12, 4.13), the S19 and S20 manual checks (Stages 2.11, 3.14) and, with `--for s22`, of every Phase 5 run; the gate venue (`verify`) never calls it.
- [ ] Record in `evidence/DH-S-19.md` the entry state at the first M3 commit (M2 open, commit SHA, the `harness-gate entry` output) and the operator answer `m3-entry-records` in force.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m3-evidence-records-and-closure-skeleton

### Test Scenarios
- [ ] Scenario: Entry refused while an M2 record is open -- Given seven in-memory M2 records of which `DH-S-17` reads `Closure status: open` and a closure record reading `M2 reached: no`, When the M3 entry predicate runs, Then it fails naming `DH-S-17` and `M2 reached: no`; with all seven closed, `M2 reached: yes`, M1 closed and `built-through: DH-S-18` it passes [proof: in-process; deps: none -- records are string fixtures]
- [ ] Scenario: S22 entry needs DH-S-21 built with 21.13 passed -- Given the committed fixture tree `testdata/entry/m2_closed_s21_open/`, When `harness-gate entry --story harness:DSH-M3 --for s22 --root <tree>` runs, Then it exits non-zero with output equal to `m2_closed_s21_open.golden` naming `DH-S-21 not built` and `DH-E-HUMAN-2 not run`; on `m2_closed/` without `--for s22` it exits 0 [proof: golden; deps: committed immutable fixture trees are the input, committed goldens are the oracle]
- [ ] Scenario: Live entry result agrees with live records -- Given the repository's current `docs/stories/harness-DSH-M2/evidence/` and index (whatever their state), When `harness-gate entry --story harness:DSH-M3` runs, Then it exits 0 if and only if all seven M2 records read `closed`, the M2 closure reads `M2 reached: yes` and `built-through` is at least `DH-S-18`, and otherwise names exactly the unmet conditions [proof: golden; deps: committed live M2 records and index are both input and oracle; state-relative, so it stays valid as M2 closes]

## Stage 1.3: Chromium Driver and Preflight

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
- [ ] Add the closed `web.Response` set `View`, `NoContent`, `Go` (303 or `HX-Location`), `Problem`, `Bytes`, `Hijack` (unexported marker method) and `web.Problem{Status, Code, Detail, RequestID, RetryAfter}` rendered as a fragment into `#notices` for htmx, a page for navigation, `application/problem+json` for `Accept: application/json`; codes limited to tech-spec sec. 7.3.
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
- [ ] Journal class over `session/query` `Service.Follow(ctx, sid, from)`: event id `<sid>:<seq>`; resume from `Last-Event-ID` or `after=`; more than `ReplayLimit` 2000 missed events, an unknown tab or a cursor beyond the log sends `reset` first; after a host restart the cursor resumes from the store.
- [ ] Liveness: heartbeat every 15s, `WriteTimeout` 10s closes a stuck writer, `MaxAge` 30m closes for a clean reconnect; headers `Cache-Control: no-store` and `X-Accel-Buffering: no` (architecture.md R-05); `#stream-cursor` is the cursor the page carries.
- [ ] Add the new stream config keys to the `host.stream` entry already in `boot/profile/bundles/web.yml`; regenerate `boot/profile/testdata/composed.golden` in this step only and review the diff.
- [ ] Tests DH-T-API-20, -21 on loopback with a real store (TC-04s).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-hub-tabs-and-interests

### Test Scenarios
- [ ] Scenario: Resume by Last-Event-ID misses nothing and repeats nothing -- Given a host on `127.0.0.1:0` over a store in `t.TempDir()` with a session at seq 10, When an SSE client reads to `s1:6`, the connection drops, the session appends seq 11..14, and the client reconnects with `Last-Event-ID: s1:6`, Then it receives seq 7..14 exactly once each in order (DH-T-API-20; TC-04s) [proof: service:loopback-http; deps: ephemeral loopback listener plus service:sqlite-embedded store via `testkit/temphome`]
- [ ] Scenario: Resume after a host restart -- Given the same store and a client cursor `s1:12`, When the in-test host is stopped, a new host starts on the same home and the client reconnects with `after=12`, Then it receives seq 13 onward with no `reset`; with `after=0` against 2500 events it receives `reset` first (DH-T-API-21; TC-04s) [proof: service:sqlite-embedded; deps: ephemeral store file reopened across two in-test hosts on service:loopback-http]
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

## Stage 2.11: DH-S-19 Manual Checks and Stage Record

### Implementation Steps
- [ ] Before any record work, run `harness-gate entry --story harness:DSH-M3` and paste its output into `evidence/DH-S-19.md`; stop if it fails (M3-DEC-1).
- [ ] Manual check 1 (TC-26m, impl.md DH-S-19 "Manual checks"): on a lane machine run `browser.Preflight` with `DSH_BROWSER`, then with `curl` and a valid cookie open `/sessions/{sid}/live`, drop the connection, reconnect with the last event id, and record that no event id is missing or repeated; repeat in Chromium; record `manual` with both event id lists.
- [ ] Manual check 2 (TC-26m): send a state-changing request without `_token` and one with a foreign `Origin`; record both `web/forgery` refusals as `manual`.
- [ ] Fill `evidence/DH-S-19.md` for steps 19.1..19.6: merge commit SHAs, local test names, coverage of every touched package at or above 85% (QG), the registration test proving that a handler with no rule cannot register (exit evidence), and the owner-defaults row citing `m3-unconfirmed-defaults` (M3-DOD-5).
- [ ] When `harness-gate ready --stage DH-S-19 --built` exits 0, tick the impl.md pointer lines 19.1..19.6 only (DC-2 `impl-md-pointer-lines-only`).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes

### Test Scenarios
- [ ] Scenario: Reconnect walk recorded -- Given `browser.Preflight` passed on the lane machine and a signed-in `dsh web` on a scratch home, When the operator performs manual check 1, Then `evidence/DH-S-19.md` holds a `manual` row with the event ids before and after the cut, contiguous and without repeats (TC-26m) [proof: service:chromium; deps: provided, lane machine Chrome for Testing via `DSH_BROWSER`; preflight fails the run when absent]
- [ ] Scenario: Forgery walk recorded -- Given the same host, When manual check 2 runs, Then the record holds two rows each showing status 403 and code `web/forgery` (TC-26m) [proof: service:chromium; deps: provided, as above]
- [ ] Scenario: Built check over the live record -- Given the committed `evidence/DH-S-19.md` and index, When `harness-gate ready --stage DH-S-19 --built` runs, Then it exits 0 if and only if steps 19.1..19.6 each carry a commit SHA, coverage and manual checks are recorded, the owner-defaults row cites `m3-unconfirmed-defaults` and the M3 entry passes; otherwise it names each blocker [proof: golden; deps: committed live record and index are input and oracle; state-relative]

## Stage 2.12: Guarded Shared Machine State Scenario

### Implementation Steps
- [ ] impl.md 19.7: retarget the DH-E-STORAGE-1 scenario in `internal/testkit/scenarios` (`//go:build scenario`, extending `storage_workspace_scenario_test.go`) to drive the C64 HTTP routes: web host A adds a workspace with `POST /workspaces`; command-line run B (`dsh headless` via `testkit/launcher`) starts a session in it; A archives B's session (409 while running, then `stop=1`) and unarchives it; both processes list the registry.
- [ ] Run it as the guarded batch on the WSL lane (`tools/harness-gate/guarded`): `harness-gate entry --story harness:DSH-M3` first, then the M2 signed-in preflight (`llm/manual_signedin_test.go`), then the scenario on a disposable ext4 home (M3-C-8).
- [ ] Record in `evidence/DH-S-19.md`: real-model env, commit, result, the scratch home listed before and after, both processes' views of the workspace registry (exit evidence); update the STORAGE-1 and STORAGE-7 rows of `closure.md` from the result.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes

### Test Scenarios
- [ ] Scenario: Web host and command line share machine state -- Given a Linux scratch home under WSL and the signed-in Claude Code route, When host A adds workspace `w1`, B starts a real-model session in it, and A archives with `stop=1` and then unarchives, Then B's turn ends `cancelled`, both A's `GET /workspaces` and B's registry listing show `w1` with the session unarchived, and the home after cleanup is empty (DH-E-STORAGE-1; TC-07b) [proof: service:linux-scratch-home; deps: provided WSL lane home with its preflight, plus service:model-route-claude-code through the M2 signed-in preflight; a replay run never counts]
- [ ] Scenario: Guarded batch refuses to start before entry -- Given the committed fixture tree `testdata/entry/m2_open/`, When the guarded runner is invoked for step 19.7 with `--root` on it, Then it exits non-zero before starting any process, writes no result row, and its output equals `tools/harness-gate/testdata/guarded/m3_refused.golden` [proof: golden; deps: committed fixture tree is the input, committed golden is the oracle]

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
- [ ] Write the stream script on `EventSource`: the seven connection states shown in `#ui-state` (connecting, live, reconnecting, parked, reset, offline, stopped), resume with the last event id, `park` handling (stays parked until focus), `reset` reloads `#main`, `Retry-After` honoured; unsent composer text is never lost across a reconnect.
- [ ] Wire the shell source: a change of `Epoch` re-renders regions through the stream (`shell` event).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell

### Test Scenarios
- [ ] Scenario: Manifest covers the tree -- Given the embedded asset tree, When the manifest test walks it, Then every file has exactly one manifest row with matching hash and size and a licence, and htmx's row reads version `2.0.11` (TC-14a) [proof: in-process; deps: none -- `embed.FS`]
- [ ] Scenario: Connection states rendered without script -- Given the shell page for each of the seven `#ui-state` values, When it is rendered, Then each equals its committed golden with the state label in en and zh (TC-08g) [proof: golden; deps: committed `ui/assets/testdata/state-*.golden`]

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
- [ ] impl.md 20.13 / DH-D-UIKIT-5 (C72): new `ui/dock` with the region layout and `Intent.Apply` (collapse, resize, swap) keeping a readable centre at every width; phones best effort (U-K2-10, confirmed by `m3-unconfirmed-defaults`).
- [ ] Tests DH-T-UIKIT-18, -19, -21 (TC-09a).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-typed-partial-library
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-commands-and-keymap

### Test Scenarios
- [ ] Scenario: Dock intents keep a readable centre -- Given widths 360, 768, 1280 and 1920 px and a dock with nav and aside open, When `Intent.Apply` is evaluated, Then `#main` is at least the readable minimum at every width and the aside collapses first below 1024 px (TC-09a) [proof: in-process; deps: none]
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
- [ ] Run `harness-gate entry --story harness:DSH-M3` and confirm `harness-gate ready --stage DH-S-19 --built` exits 0 (DH-S-20 "Entry" via tech-spec sec. 3.1 table (b)); paste both outputs into `evidence/DH-S-20.md`.
- [ ] Manual gallery walk (TC-26m, impl.md DH-S-20 "Manual checks"): after `browser.Preflight` on a lane machine, open `/gallery` in Chromium, operate each widget by keyboard alone, switch language and scheme, record what was seen as `manual`; record the Firefox walk from the written checklist as `manual` and Safari as `not run` (no macOS machine, `macos-return-stage`).
- [ ] Fill `evidence/DH-S-20.md` for steps 20.1..20.15: commits, local tests, coverage at or above 85%, the gallery goldens, the single-CSP-writer check, held-open rows H-9 and H-22, and the owner-defaults rows (name `dsh` and neutral mark, phones best effort, F-5) citing `m3-unconfirmed-defaults` (M3-DOD-5).
- [ ] When `harness-gate ready --stage DH-S-20 --built` exits 0, tick the impl.md pointer lines 20.1..20.15 only (DC-2).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-dh-s-19-manual-checks-and-stage-record
- phase-dh-s-20-ui-shell-and-design-system/stage-gallery-and-golden-pins
- phase-dh-s-20-ui-shell-and-design-system/stage-component-inventory

### Test Scenarios
- [ ] Scenario: Gallery walk recorded per browser -- Given `browser.Preflight` passed with `DSH_BROWSER` on the lane machine, When the operator walks `/gallery` by keyboard in en, zh, light and dark, Then `evidence/DH-S-20.md` holds a Chromium `manual` row with browser name and version, a Firefox `manual` row, and a Safari `not run` row with its reason, and none reads `passed` (TC-26m; M3-C-7) [proof: service:chromium; deps: provided, lane machine Chrome for Testing via `DSH_BROWSER`; preflight fails the run when absent]
- [ ] Scenario: Built check over the live record -- Given the committed `evidence/DH-S-20.md` and index, When `harness-gate ready --stage DH-S-20 --built` runs, Then it exits 0 if and only if 20.1..20.15 carry commits, the owner-defaults rows cite `m3-unconfirmed-defaults`, DH-S-19 is built and the M3 entry passes; otherwise it names each blocker [proof: golden; deps: committed live record and index are input and oracle; state-relative]

# Phase 4: DH-S-21 Chat Transcript Approvals and the Assembled Web Product

## Dependencies
- _none -- start phase_

## Stage 4.1: Safe Rendering of Model and Tool Text

### Implementation Steps
- [ ] impl.md 21.1 / DH-D-UICONV-2 (C76; M3-C-1 -- lands before any other S21 step that shows model or tool text): new `src/harness/internal/ui/render` turning Markdown into `ui.SafeHTML` through `goldmark` (raw HTML off) and a `bluemonday` allow-list policy; add both modules to `src/harness/go.mod` with `go mod tidy` and record their licences in the third-party notice.
- [ ] Links get `rel="noopener noreferrer nofollow"` and only `http`, `https` and `mailto` schemes; images are not fetched (alt text shown); code blocks are escaped text with a language class only.
- [ ] Commit the TC-11g corpus under `ui/render/testdata/corpus` (script tags, `javascript:` URLs, event-handler attributes, SVG and MathML payloads, nested and unterminated fences, oversized input) with one golden output per case.
- [ ] Archtest rule 1: only `ui/render` imports `goldmark` or `bluemonday`, and `ui.FromSanitizer` is called only from `ui/render`.
- [ ] Author DH-E-UICONV-2 in the scenario catalogue for its S48 run (held as `authored`, not run at M3).

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-ui-root-contract-and-page-shell

### Test Scenarios
- [ ] Scenario: Hostile corpus renders inert -- Given every case in the committed TC-11g corpus, When `render.Markdown` renders it, Then the output equals its golden and contains no `<script`, no `on*=` attribute, no `javascript:` or `data:` URL and no `<svg`/`<math` element (TC-11g) [proof: golden; deps: committed `ui/render/testdata/corpus/*.golden`]
- [ ] Scenario: Only the sanitizer mints SafeHTML from model text -- Given the tree, When archtest rule 1 runs, Then `goldmark`/`bluemonday` imports and `ui.FromSanitizer` calls appear only in `internal/ui/render`; a seeded fixture importing `goldmark` in `ui/chat` fails (TC-10s) [proof: service:go-toolchain; deps: ephemeral package loader]
- [ ] Scenario: Oversized input is bounded -- Given a 4 MiB Markdown body, When it is rendered, Then rendering stops at the documented byte limit, appends the "truncated" catalogue notice and returns within the time budget (TC-11g) [proof: in-process; deps: none]

## Stage 4.2: Plain Message Composer

### Implementation Steps
- [ ] impl.md 21.2 / DH-D-UICHAT-1 (C77): new `src/harness/internal/ui/composer` with a `<form>` posting to `session.send` (works without script), `Enter` sends and `Shift+Enter` breaks a line through the keymap (Stage 3.8), send disabled while a turn runs with `Esc` cancelling via `session.cancel`.
- [ ] Draft per session and principal on `storage.db` (`Draft{Session, Text, Rev}`), saved on input with optimistic `Rev`; a stale `Rev` returns 409 `web/draft-stale` with the stored text, so text typed in one tab is never silently overwritten by another.
- [ ] Unsent text survives reconnect and reload (Stage 3.3 promise).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-20-ui-shell-and-design-system/stage-typed-partial-library
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-commands-and-keymap

### Test Scenarios
- [ ] Scenario: Stale draft refused -- Given a draft at `Rev` 3 in `storage.db`, When tab A saves with `Rev` 3 and tab B then saves with `Rev` 3, Then A's save stores `Rev` 4 and B receives 409 `web/draft-stale` carrying A's text, and the row holds A's text (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: Composer works without script -- Given the composer partial for an idle and a running session, When rendered, Then each equals its golden: a plain form with a CSRF token and, while running, a disabled send and an enabled cancel (TC-08g) [proof: golden; deps: committed `ui/composer/testdata/*.golden`]

## Stage 4.3: Chat Row Planner

### Implementation Steps
- [ ] impl.md 21.3 / DH-D-UICHAT-2 (C78): new `src/harness/internal/ui/chat` with the pure `Plan(entries []convo.Entry) []Row` grouping user, assistant, tool, approval, question and notice rows, folding consecutive tool calls of one turn and marking turn boundaries; no I/O, no clock.
- [ ] Table tests DH-T-UICHAT-1..-6 over recorded transcripts from `testkit/model` replay cassettes.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-conversation-commands

### Test Scenarios
- [ ] Scenario: Planner is deterministic -- Given a recorded transcript with two turns, three tool calls and one approval, When `Plan` runs twice, Then both results are equal and match `ui/chat/testdata/plan.golden` row for row (TC-12g) [proof: golden; deps: committed `plan.golden` and recorded transcript]
- [ ] Scenario: Interrupted turn closes its rows -- Given a transcript whose last turn ends with a `cancelled` entry mid tool call, When planned, Then the tool row reads state `cancelled` and no row is left `running` (TC-12g) [proof: in-process; deps: none -- pure function]

## Stage 4.4: Transcript Nodes and Projection

### Implementation Steps
- [ ] impl.md 21.4 / DH-D-UICHAT-3 (C79): `chat.Node` views rendering each `Row` once, used by both the page (`session.open`) and the stream (`conversation` events), so a page load and a live session show the same markup.
- [ ] H-8 at M3: user text is rendered as plain escaped text (`kit.Data`), model text through `ui/render` (Stage 4.1); the richer user-text treatment stays held open with DH-D-UICONV-1.
- [ ] Replace the Stage 2.8 placeholder view (M3-C-1) with the transcript; the placeholder test is retired in this step.

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-safe-rendering-of-model-and-tool-text
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-chat-row-planner

### Test Scenarios
- [ ] Scenario: Page and stream agree -- Given a recorded session, When it is rendered as a page and replayed as `conversation` events into an in-memory DOM model, Then both produce byte-identical `#main` transcript markup equal to `transcript.golden` (TC-12g) [proof: golden; deps: committed `ui/chat/testdata/transcript.golden`]
- [ ] Scenario: User text stays plain -- Given a user message `**hi** <script>x</script>`, When its node is rendered, Then it contains the literal escaped characters, no `<strong>` and no `<script` (H-8; TC-11g) [proof: in-process; deps: none]

## Stage 4.5: Live Tail Streaming

### Implementation Steps
- [ ] impl.md 21.5 / DH-D-UICHAT-4 (C79): the assistant row's tail updated from `agent.StreamFrame` (Stage 2.4) as `conversation` delta events, coalesced per tab at the hub's frame budget; the final entry replaces the tail with the projected node.
- [ ] A dropped or parked tab resumes from the last event id and receives the completed node, not the partial deltas (Stage 2.6 rules).

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-agent-streamframe-notice
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-stream-resume-reset-and-restart
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-transcript-nodes-and-projection

### Test Scenarios
- [ ] Scenario: Deltas coalesce and finish clean -- Given a replay model emitting 200 frames in 1 s, When a tab follows the session over `loopback-http`, Then it receives at most the budgeted number of delta events and the final event's node equals the projected node golden (TC-12g) [proof: service:loopback-http; deps: ephemeral `httptest` server and replay model from `testkit/model`]
- [ ] Scenario: Resume after drop skips partial deltas -- Given a tab that disconnects mid reply, When it reconnects with `Last-Event-ID` after the turn finished, Then it receives the completed assistant node once and no delta for that turn (TC-12g) [proof: service:loopback-http; deps: ephemeral server, replay model]

## Stage 4.6: Tool Cards with Honest States

### Implementation Steps
- [ ] impl.md 21.6 / DH-D-UICHAT-6 (C80): `chat.ToolCard` with states `proposed`, `awaiting approval`, `running`, `succeeded`, `failed`, `denied`, `cancelled`, `interrupted` taken from the stored tool entry only (never guessed from timing); arguments and output through `ui/render` as code text, long output folded.
- [ ] A card is restored after restart from `storage.db` with its last stored state; a run interrupted by a stop reads `interrupted`, not `running`.
- [ ] Author DH-E-UICONV-4 (for S39) and DH-E-UICONV-5 (for S32) in the scenario catalogue as `authored`.

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-transcript-nodes-and-projection

### Test Scenarios
- [ ] Scenario: Every state pinned -- Given a tool card in each of the eight states in en and zh, When rendered, Then each equals its golden under `ui/chat/testdata/toolcard-*.golden` (TC-08g) [proof: golden; deps: committed goldens]
- [ ] Scenario: Restart shows interrupted -- Given a stored session whose last tool entry was `running` when the process stopped, When `dsh` is restarted on the same `DSH_HOME` and the session page is fetched, Then the card reads `interrupted` and offers no cancel action (TC-13s) [proof: service:dsh-process; deps: ephemeral built `dsh` via `testkit/dshbin` and `testkit/launcher` on a `testkit/temphome` home]

## Stage 4.7: Inline Approvals Questions and Session Grants

### Implementation Steps
- [ ] impl.md 21.7 / DH-D-UICHAT-7 (C81): register the `ui` answerer with the human-question broker; approval and question rows render inline with "Allow once" as the default focused action, "Allow for this session" and "Deny"; posts go to `approval.reply` and `question.reply` routes with CSRF and `Rev`.
- [ ] Any tab of the principal can answer; the first answer wins, later answers get 409 `web/already-answered` showing who answered and when (HUMAN-6), and an answer after the agent stopped waiting is recorded as late, never applied (HUMAN-7).
- [ ] The session grant strip lists active session grants with revoke; grants are restored after restart by wiring `Restore` into `MayResume` (DH-D-HUMAN-1).
- [ ] `question.read` marks a question seen per tab without answering it.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-workspace-archive-and-interaction-routes
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-tool-cards-with-honest-states

### Test Scenarios
- [ ] Scenario: First answer wins across tabs -- Given one pending approval and two tabs of the owner on `loopback-http`, When both post `approval.reply` within the same second, Then exactly one returns 303 and is applied, the other returns 409 `web/already-answered`, and both tabs receive the resolved row (TC-17a) [proof: service:loopback-http; deps: ephemeral `httptest` server and in-memory broker]
- [ ] Scenario: Session grant restored after restart -- Given "Allow for this session" granted for `fs.write` in session S, When the process restarts on the same `storage.db` and S resumes, Then the next `fs.write` runs without a prompt and the grant strip lists it; after revoke the next call prompts (TC-13s) [proof: service:sqlite-embedded; deps: ephemeral store via `testkit/temphome`]
- [ ] Scenario: Late answer recorded not applied -- Given a question whose wait ended by cancel, When `question.reply` is posted, Then it returns 409 `web/question-closed` and the store records the answer as late with no tool effect (HUMAN-7; TC-17a) [proof: service:sqlite-embedded; deps: ephemeral store]

## Stage 4.8: Live Session List

### Implementation Steps
- [ ] impl.md 21.8 / DH-D-UICHAT-8 (C82): the `#nav` session list per workspace with state badges (idle, running, waiting for you, failed, archived hidden), updated through the `sessions` source; new, rename and archive actions as forms.
- [ ] Filtered by the access rules of Stage 2.3, so a principal never sees a row it may not open.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-session-routes
- phase-dh-s-20-ui-shell-and-design-system/stage-contribution-points

### Test Scenarios
- [ ] Scenario: List follows session state live -- Given two sessions and a subscribed tab, When one starts a turn and then waits on an approval, Then the tab receives `sessions` events whose rows read `running` then `waiting for you`, matching `ui/chat/testdata/list-*.golden` (TC-12g) [proof: golden; deps: committed goldens; in-memory hub]
- [ ] Scenario: Hidden rows stay hidden -- Given a shared-machine principal without access to workspace W, When the list renders and the stream emits a W session change, Then neither the page nor the tab's stream contains W's rows (TC-17a) [proof: in-process; deps: none -- in-memory access table and hub]

## Stage 4.9: Directory Chooser and Add Workspace

### Implementation Steps
- [ ] impl.md 21.9 / DH-D-UICHAT-9 (C83): the add-workspace dialog using the host directory browser of Stage 2.9 (breadcrumbs, keyboard list, typed path), posting `workspace.add`; refusals (not a directory, outside allowed roots, already added) shown from the Problem detail in the catalogue language.

### Dependencies
- phase-dh-s-19-routes-access-event-stream-and-conversation-api/stage-host-directory-browser
- phase-dh-s-20-ui-shell-and-design-system/stage-keyboard-widgets-and-region-layout

### Test Scenarios
- [ ] Scenario: Add a real directory -- Given a temp tree with `proj/` and a file `notes.txt`, When the owner browses to `proj` and posts `workspace.add`, Then the workspace row is stored and listed; posting the file path returns 422 `web/not-a-directory` shown in the dialog (TC-13s) [proof: service:tempfs; deps: ephemeral `t.TempDir()` tree and `testkit/temphome` store]
- [ ] Scenario: Chooser markup pinned -- Given the chooser at a three-level path in en and zh, When rendered without script, Then it equals `ui/chat/testdata/chooser.golden` with links per breadcrumb and a plain path form (TC-08g) [proof: golden; deps: committed golden]

## Stage 4.10: Embedded Asset Audit

### Implementation Steps
- [ ] impl.md 21.10 / DH-D-WEBAPP-2: a test over the embedded tree of the built binary: every served asset is in the manifest, hashes match, no source map, no file above the size budget, no external URL in any asset, and every licence is in the third-party notice.
- [ ] Fail the build on a stray file under `ui/assets` or `host/assets` not referenced by the manifest.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-icons-and-product-mark
- phase-dh-s-20-ui-shell-and-design-system/stage-stylesheet-tokens-and-appearance
- phase-dh-s-20-ui-shell-and-design-system/stage-islands-and-import-map

### Test Scenarios
- [ ] Scenario: Built binary serves only the manifest -- Given `dsh` built by `testkit/dshbin`, When the audit lists `/assets/*` over loopback, Then the served set equals the manifest, every body hashes to its row and none contains `http://` or `https://` (TC-14a) [proof: service:dsh-process; deps: ephemeral built binary via `testkit/dshbin` and `testkit/launcher`]
- [ ] Scenario: Stray asset fails -- Given a fixture tree with an unreferenced `extra.js`, When the audit runs, Then it fails naming `extra.js` (TC-14a) [proof: in-process; deps: none -- fixture `embed.FS`]

## Stage 4.11: Assembled Web Product

### Implementation Steps
- [ ] impl.md 21.11 / DH-D-WEBAPP-1 (C84): compose every S19..S21 component in `web.yml`; `dsh` prints the URL only after readiness (listener bound, store open, route table swapped, first page renderable); regenerate `composed.golden` in this step and assert it equals the inventory listing (Stage 3.5).
- [ ] `dsh` with no flags opens the default browser to the URL unless `--no-open`; launch failures stay loud (BOOT-1, Stage 5.4).

### Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-live-tail-streaming
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-inline-approvals-questions-and-session-grants
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-live-session-list
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-directory-chooser-and-add-workspace
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-embedded-asset-audit

### Test Scenarios
- [ ] Scenario: Composition equals inventory -- Given the composed `web` profile, When the composition is listed, Then it equals `composed.golden` and the C69 inventory listing entry for entry (TC-14g) [proof: golden; deps: committed `composed.golden`]
- [ ] Scenario: URL only after readiness -- Given `dsh --no-open` started by `testkit/launcher`, When stdout prints the URL, Then an immediate `GET /` returns 200 with the shell page and the log shows readiness before the URL line (TC-18a) [proof: service:dsh-process; deps: ephemeral built binary and `testkit/temphome`]

## Stage 4.12: Keyless Browser Lane

### Implementation Steps
- [ ] impl.md 21.12 / DH-D-WEBAPP-5 (C85): new `src/harness/testkit/web` with `web.Start(t)` launching the built `dsh` on a temp home with the replay model, and driving Chromium through the Stage 1.3 driver after `browser.Preflight`.
- [ ] Tripwires: the lane fails on any console error, CSP violation report, request to a non-loopback host or uncaught promise rejection.
- [ ] TC-15s first page and sign-in path; TC-16s send, stream, approve, reload and see the same transcript.
- [ ] New `.github/workflows/harness-browser-lane.yml` on `ubuntu-latest` and `windows-latest` with the hosted Chrome exported as `DSH_BROWSER`; no model key in the job; it is not a gate dependency (M3-C-15).

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-assembled-web-product

### Test Scenarios
- [ ] Scenario: Keyless chat round trip -- Given `web.Start` with the replay model and Chromium from `DSH_BROWSER`, When the test sends a message, approves the tool call once and reloads, Then the transcript after reload equals the one before and no tripwire fired (TC-16s) [proof: service:chromium; deps: provided, hosted-runner Chrome via `DSH_BROWSER`; `browser.Preflight` fails the job when absent]
- [ ] Scenario: Tripwire catches a CSP violation -- Given a test build injecting one inline script, When the lane opens `/`, Then the run fails with the CSP report named (TC-15s) [proof: service:chromium; deps: provided, as above]
- [ ] Scenario: Lane carries no secret -- Given `harness-browser-lane.yml`, When the workflow lint runs, Then no step references a `secrets.*` model key and the job runs on both OS runners (TC-15s) [proof: golden; deps: committed workflow file is the oracle]

## Stage 4.13: Guarded Two-Process Web Scenarios

### Implementation Steps
- [ ] impl.md 21.13: retarget `testkit/scenarios/human_question` (HUMAN-2, TC-17b) to answer through the web route from a second process, and `testkit/scenarios/boot_two_process` (BOOT-2, TC-18b) to prove the second `dsh` reuses the first host and opens its URL.
- [ ] Register both under `tools/harness-gate/guarded` for the M3 story with the evidence rows they write.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-assembled-web-product

### Test Scenarios
- [ ] Scenario: Question answered from a second process -- Given host A running a session waiting on a question, When process B posts `question.reply` over loopback with the owner's token, Then A's turn resumes with the answer and the evidence row reads `passed` (TC-17b) [proof: service:dsh-process; deps: ephemeral two built `dsh` processes via `testkit/launcher` on one `testkit/temphome`]
- [ ] Scenario: Second launch reuses the host -- Given host A serving, When `dsh` is started again on the same home, Then B exits 0 after printing A's URL and no second listener is bound (TC-18b) [proof: service:dsh-process; deps: as above]

## Stage 4.14: DH-S-21 Stage Record and M3 Open List

### Implementation Steps
- [ ] Run `harness-gate ready --stage DH-S-20 --built` and paste the output into `evidence/DH-S-21.md` (entry).
- [ ] Fill `evidence/DH-S-21.md` for steps 21.1..21.13: commits, tests, coverage at or above 85%, the TC-11g corpus, browser-lane run links, guarded scenario rows, and the S21 manual check (pasted script tag inert in Chromium, recorded `manual`).
- [ ] Publish the M3 open list in the record: H-1..H-6 and H-8..H-12 with the closing step of each (tech-spec sec. 3.2), and the authored-not-run rows DH-E-API-5, DH-E-UICONV-2, -4, -5.
- [ ] When `harness-gate ready --stage DH-S-21 --built` exits 0, tick impl.md pointer lines 21.1..21.13 only.

### Dependencies
- phase-dh-s-20-ui-shell-and-design-system/stage-dh-s-20-gallery-walk-and-stage-record
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-keyless-browser-lane
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product/stage-guarded-two-process-web-scenarios

### Test Scenarios
- [ ] Scenario: Open list complete -- Given `evidence/DH-S-21.md`, When `harness-gate ready --stage DH-S-21 --built` runs, Then it exits 0 only when each of H-1..H-6 and H-8..H-12 names a closing step and every authored row reads `authored`, not `passed` (M3-DOD) [proof: golden; deps: committed live record and index]
- [ ] Scenario: Manual check never closes a step -- Given a record where step 21.1's only row is the `manual` Chromium check, When the built check runs, Then 21.1 is reported open with reason "manual evidence only" (M3-C-7) [proof: golden; deps: fixture record under `tools/harness-gate/testdata`]

# Phase 5: DH-S-22 Acceptance of the Web UI in Real Browsers

## Dependencies
- phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product

## Stage 5.1: Browser-Driven Acceptance Scenario Files

### Implementation Steps
- [ ] C86: retarget the operator-step scenarios in `src/harness/testkit/scenarios` (`host_signin`, `host_network`, `boot_first_page`, `boot_two_process`, `human_question`, `bundle_egress`) from recorded operator steps to the Stage 1.3 driver, keeping each scenario's evidence row id.
- [ ] Add godog feature files and step bindings under `src/harness/test/e2e/harness-DSH-M3` for the 22.x rows (one feature per row id), each starting with `browser.Preflight` and writing its row through `tools/harness-gate` evidence.
- [ ] Add `harness-gate entry --story harness:DSH-M3 --for s22` that requires DH-S-21 `built` and the M2 closure (Stage 1.2) before any 22.x run.

### Dependencies
- phase-m3-entry-and-evidence-scaffolding/stage-m2-closure-entry-check-for-m3
- phase-m3-entry-and-evidence-scaffolding/stage-chromium-driver-and-preflight

### Test Scenarios
- [ ] Scenario: Every 22.x row has one feature -- Given the 22.x rows in `acceptance-index.yaml`, When the catalogue test lists `test/e2e/harness-DSH-M3/*.feature`, Then each row id maps to exactly one feature and each feature's first step is the preflight (C86) [proof: golden; deps: committed index and feature files]
- [ ] Scenario: S22 entry refuses before S21 is built -- Given a fixture record with DH-S-21 not built, When `harness-gate entry --story harness:DSH-M3 --for s22` runs, Then it exits non-zero naming DH-S-21 [proof: golden; deps: fixture record under `tools/harness-gate/testdata`]

## Stage 5.2: Keyless Lane on a Clean Runner

### Implementation Steps
- [ ] impl.md 22.1 / DH-E-WEBAPP-5 (TC-19s): run the Stage 4.12 lane from a clean checkout on hosted `ubuntu-latest` and `windows-latest` with no model key and no cached home; record both run links in `evidence/DH-S-22.md`.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Clean runners pass keyless -- Given a fresh hosted runner per OS with Chrome exported as `DSH_BROWSER` and no secrets, When the lane runs, Then both jobs pass with zero tripwires and the row reads `passed` with two run links (TC-19s) [proof: service:chromium; deps: provided, hosted-runner Chrome via `DSH_BROWSER`; preflight fails the job when absent]
- [ ] Scenario: Row needs both OS runs -- Given a record with only the Linux run link, When the built check evaluates 22.1, Then it reports 22.1 open naming the missing Windows run [proof: golden; deps: fixture record]

## Stage 5.3: Sign-In Host Reuse and Admission

### Implementation Steps
- [ ] impl.md 22.2 / DH-E-HOST-1 (TC-21s): in Chromium, first page, sign-in with the printed link, second `dsh` reuses the host, sign-out clears the session.
- [ ] DH-E-HOST-2 and DH-E-API-2 (TC-22s, E5): a second machine on the LAN is refused until admitted, then admitted through the trusted TLS proxy; forged cross-site posts are refused.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Sign-in and reuse in Chromium -- Given `dsh` on a lane machine, When the driver opens the printed link, starts a second `dsh` and signs out, Then the page signs in, the second launch opens the same host and after sign-out `/` redirects to sign-in (TC-21s) [proof: service:chromium; deps: provided, lane machine Chrome via `DSH_BROWSER`, preflight first]
- [ ] Scenario: Second machine admitted only after approval -- Given host on `windows-host` and a browser on `second-machine` through `trusted-tls-proxy`, When the remote opens the URL before and after the owner admits it, Then the first request gets 403 `web/not-admitted` and the second reaches the shell; a forged cross-site post gets 403 `web/forgery` (TC-22s) [proof: service:second-machine; deps: provided, operator's second LAN machine and `trusted-tls-proxy`; run records `not run` with reason when absent]

## Stage 5.4: Launch That Cannot Serve Fails Loudly

### Implementation Steps
- [ ] impl.md 22.3 / DH-E-BOOT-1 (TC-23s): with the port taken, the home unwritable and the store locked, `dsh` exits non-zero with a catalogue message and prints no URL; the browser never opens.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Each failure is loud -- Given each of the three failure setups on a temp home, When `dsh` is launched, Then it exits non-zero within 5 s, stderr carries the matching catalogue message, stdout has no URL and no browser process is started (TC-23s) [proof: service:dsh-process; deps: ephemeral built binary via `testkit/dshbin` on `testkit/temphome`]
- [ ] Scenario: Failure messages pinned -- Given the three failures in en and zh, When their messages are rendered, Then each equals its golden (TC-23s) [proof: golden; deps: committed goldens]

## Stage 5.5: Event Stream Across Cut Park and Restart

### Implementation Steps
- [ ] impl.md 22.4 / DH-E-API-1, DH-E-GOUISTACK-1, DH-E-GOUISTACK-2 (TC-20s): in Chromium, cut the network mid reply, background the tab until parked, restart `dsh`; the page shows the honest connection state each time and ends with the complete transcript and unsent composer text intact.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Cut park restart recover -- Given a replay-model reply in progress in Chromium, When the driver blocks the network for 10 s, hides the tab past the park delay and restarts `dsh`, Then `#ui-state` reads `reconnecting`, `parked`, `reset` in turn and finally `live`, and the transcript equals the stored one (TC-20s) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`, preflight first]
- [ ] Scenario: Unsent text survives -- Given text typed but not sent, When the same sequence runs, Then the composer holds the text afterwards and the draft row in `storage.db` matches (TC-20s) [proof: service:chromium; deps: provided, as above; draft read from the run's temp home]

## Stage 5.6: Feature Lifecycle Reconnect and Keyboard in Chromium

### Implementation Steps
- [ ] impl.md 22.5 / DH-E-UICORE-1, DH-E-UICORE-2: in Chromium, unloading and reloading a feature group removes and restores its nav item and island without a page reload; a reconnect keeps scroll position and pane sizes.
- [ ] impl.md 22.6 / DH-E-UICORE-3: every action reachable by keyboard alone; a rebound shortcut works after reload.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Feature leaves and returns live -- Given a test feature contributing a nav item and an island, When it is unloaded and reloaded, Then the DOM loses and regains both within 2 s and no navigation occurs (UICORE-1) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: Keyboard only round trip -- Given the driver sending keys only, When it creates a session, sends a message, approves once and rebinds send, Then all succeed and after reload the new binding sends (UICORE-3) [proof: service:chromium; deps: provided, as above]

## Stage 5.7: Widgets and Appearance in Chromium

### Implementation Steps
- [ ] impl.md 22.7 / DH-E-UIKIT-1, DH-E-UIKIT-2: drive `/gallery` widgets in Chromium (dialog focus trap and return, menu arrows, tabs, tooltip) and switch appearance and text size, checking computed styles.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Dialog traps and returns focus -- Given the gallery dialog, When opened, tabbed past its last control and closed with `Esc`, Then focus stays inside while open and returns to the opener (UIKIT-1) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: Dark appearance applied -- Given appearance switched to `dark`, When the computed background of `body` is read, Then it equals the dark token value and persists after reload (UIKIT-2) [proof: service:chromium; deps: provided, as above]

## Stage 5.8: Transcript and Streaming in Chromium

### Implementation Steps
- [ ] impl.md 22.8 / DH-E-UICONV-1, DH-E-UICHAT-5 (TC-20s replay acceptance): in Chromium with the replay model, the reply streams visibly, tool cards move through honest states and a pasted script is inert.
- [ ] Per M3-DEC-4 the DH-E-UICONV-1 row stays open after this run (it needs the other engines); record it `passed (Chromium)` with the open reason.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Reply visible while written -- Given a replay reply of 50 frames, When the driver samples the assistant row every 100 ms, Then its text grows at least five times before the final node, and the tool card passes `running` then `succeeded` (UICHAT-5) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]
- [ ] Scenario: UICONV-1 stays open -- Given the Chromium run passed, When the built check evaluates 22.8, Then the UICONV-1 row reads open with reason `m3-uiconv1-engines` (M3-DEC-4) [proof: golden; deps: committed live record]

## Stage 5.9: Approvals Grants and Late Answers with a Real Model

### Implementation Steps
- [ ] impl.md 22.9 / DH-E-HUMAN-1 (TC-24s): with the `claude-code` model route, approve once, allow for session, deny, and confirm the grant strip and restart restore.
- [ ] impl.md 22.10 / DH-E-HUMAN-6, DH-E-HUMAN-7: answer from two tabs at once and answer after cancel; first wins, late recorded.
- [ ] Replay evidence never satisfies these rows (M3-C-6): the record names the real route and model id.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Real model approvals -- Given the `model-route-claude-code` route on the operator machine, When the driver approves once, then allows for session, then denies, Then the tool runs, runs again without prompt, and is refused, and the row records the model id (TC-24s) [proof: service:model-route-claude-code; deps: provided, operator's signed-in Claude Code route; run records `not run` when absent]
- [ ] Scenario: Replay evidence refused -- Given a 22.9 row whose evidence names the replay model, When the built check runs, Then 22.9 is open with reason "replay evidence cannot close a real-model row" (M3-C-6) [proof: golden; deps: fixture record under `tools/harness-gate/testdata`]

## Stage 5.10: Profile Egress Limited to Model Requests

### Implementation Steps
- [ ] impl.md 22.11 / DH-E-BUNDLE-3 (TC-24s): run `bundle_egress` against the composed `web` profile on `linux-scratch-home` with a real model session; every outbound connection is to the model route's hosts.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-browser-driven-acceptance-scenario-files

### Test Scenarios
- [ ] Scenario: Only model traffic leaves -- Given a scratch home under an egress recorder, When a real-model session with one tool call runs in Chromium, Then the recorded destinations are a subset of the model route's allowed hosts (TC-24s) [proof: service:linux-scratch-home; deps: provided, operator's WSL scratch home with egress capture plus `model-route-claude-code`]
- [ ] Scenario: Asset fetches stay local -- Given the same run, When the page's resource log is read, Then every asset URL is loopback (TC-24s) [proof: service:chromium; deps: provided, lane Chrome via `DSH_BROWSER`]

## Stage 5.11: Firefox and Safari Checklist

### Implementation Steps
- [ ] impl.md 22.12 (TC-25m): walk the written checklist (Stages 5.5..5.7 flows) in Firefox through `firefox-geckodriver` and record `manual`; record Safari `not run` (`macos-return-stage`). Step 22.12 stays open (M3-C-7).

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-event-stream-across-cut-park-and-restart
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-feature-lifecycle-reconnect-and-keyboard-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-widgets-and-appearance-in-chromium

### Test Scenarios
- [ ] Scenario: Firefox walk recorded manual -- Given Firefox with geckodriver on the lane machine, When the operator walks the checklist, Then the record holds a Firefox `manual` row with version and per-item result (TC-25m) [proof: service:firefox-geckodriver; deps: provided, operator's Firefox and geckodriver; `not run` when absent]
- [ ] Scenario: 22.12 stays open -- Given Firefox `manual` and Safari `not run`, When the built check evaluates 22.12, Then it reports open with both reasons (M3-C-7) [proof: golden; deps: committed live record]

## Stage 5.12: DH-S-22 Record and M3 Closure

### Implementation Steps
- [ ] Fill `evidence/DH-S-22.md` for 22.1..22.12 with run links, browser versions, model ids and held-open reasons; set `built-through` in `acceptance-index.yaml` only as far as rows actually passed.
- [ ] Write the M3 closure record: met rows, open rows (22.12, UICONV-1, H-list) and the line "M3 reached: no" while 22.12 is open (tech-spec outcome).
- [ ] Tick impl.md pointer lines only for steps the closure check reports closed.

### Dependencies
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-keyless-lane-on-a-clean-runner
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-sign-in-host-reuse-and-admission
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-launch-that-cannot-serve-fails-loudly
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-transcript-and-streaming-in-chromium
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-approvals-grants-and-late-answers-with-a-real-model
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-profile-egress-limited-to-model-requests
- phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers/stage-firefox-and-safari-checklist

### Test Scenarios
- [ ] Scenario: Closure line follows the record -- Given the committed record with 22.12 open, When `harness-gate ready --stage DH-S-22 --closed` runs, Then it exits non-zero, lists 22.12 and UICONV-1 as open, and the closure record reads "M3 reached: no" [proof: golden; deps: committed live record and index; state-relative]
- [ ] Scenario: Index not ahead of evidence -- Given `acceptance-index.yaml`, When the index check compares `built-through` with the records, Then no step past the last passed one is marked built [proof: golden; deps: committed index and records]
