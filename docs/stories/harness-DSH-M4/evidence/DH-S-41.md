# DH-S-41 evidence

Closure status: open

Evidence record of impl.md DH-S-41 for story `harness:DSH-M4`. This file holds the **Stage 8.4** part
(implementation-plan Stage 8.4, conversation controls, feedback and long sessions: steps 41.3, 41.6,
41.7, 41.8, 41.9 and 41.10). Stage 8.3 (the composer steps of DH-S-41) is recorded by its own workstream.
DH-S-41 is **not** `built`. For a harness:DSH-M4 stage the gate reads `built` only from this status line
(`closed`) or from the index's `built-through` (`closure.ReadStageStates`). Neither may move while the
items under Open items stay open.

**Kind.** Build, P1.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 41.3 | DH-D-UICHAT-5 (C152) | `7c00e505`, `35cc5760` | `ui/mask`, `ui/usertext`: mentions drawn as chips, credentials (format table and store-released values, masked over the whole input) drawn `[redacted]`. Reveal route deferred to a follow-up workstream (operator answer) |
| 41.6 | DH-D-UICHAT-8 (C152) | `40d6edbe` and the iteration-4 commit | `ui/feedbackui` over `human.feedback` (C141): rate, withdraw, remark; nothing is sent. `human.feedback` is mounted by the `web` profile; a committed feedback record redraws the control out of band on every connection (`transcript.Options.Redraw`). The export/send exit stays unreachable (H-15) |
| 41.7 | DH-D-UICONV-5 (C153) | `35cc5760`, `40d6edbe` | `ui/remoteimage`: remote images are click-to-load slots; fetch through egress, the web-fetch sharing permit and the public-host guard; raster only, 4 MiB cap, no redirects, same-origin cache |
| 41.8 | DH-D-UICONV-7 (C153) | the iteration-5 commit | `ui/docks` (mounted by the `web` profile): plan mode control (`plan.set`), goal strip (`goal.edit`/`goal.clear`/`goal.pause`/`goal.resume`, revision-checked, 409 on a stale revision or an illegal transition) and task list from the todo fold, redrawn out of band on plan/goal/todo records (`transcript.Service.AddRedraw`). `ui/interaction` draws `exit_plan_mode`'s question (intent `plan-review`) as the plan review card: approve, request changes, dismiss. Iteration 6: the `web` profile mounts `jobs.plan-mode` and `jobs.goal`; the docks read stored sessions that are not live (`OpenRead`, `plan.Controller.Stored`, `goal.Service.Stored`), so a reopened session is steerable before its first prompt (`web.MayResume` resumes it on change). Iteration 7: the `web` profile mounts `tool.todo` with `allowParallelInProgress: false` (the field is required with no default, tools.md §4), so the shipped model can write the task list the docks draw |
| 41.9 | DH-D-UICONV-8 (C153) | the iteration-6 commit | `conversation.body` (`GET /sessions/{sid}/nodes/{key}/body?part=&from=&at=`, `access.Session("sid")`, fragment): a closed node (`NodeDef.Closed`) is drawn as its summary with a cut `at` = last record + 1; its body is folded as of `at` (cut-consistent; 404 before the cut, for an unknown part/key or past the end; 422 for a bad cut). `ui/toolcard` draws a finished card with its output omitted, behind `<details hx-trigger="toggle once">`, paged by `OutputHeadLines` with a "Show N more lines" button |
| 41.10 | H-8 closure, stage built | `7c00e505` (H-8 notice removed) | H-8 closed in code; the stage is not built (Open items) |

## Scenarios

No indexed scenario belongs to DH-S-41 (`DH-S-41: []` in `test/harness/acceptance-index.yaml`). impl.md
says the DH-S-41 UI scenarios are "authored here, run in DH-S-48"; DH-E-UICONV-7 and DH-E-UICHAT-1..4 are
indexed under DH-S-48 and DH-E-UICONV-5 under DH-S-32, so this table has no rows. The Stage 8.4 checks
are under Stage checks below.

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |

## Stage checks (TC-29, TC-30)

The workstream's own test scenarios (implementation-plan Stage 8.4). These are not DH-E scenario records
and the gate does not read this table. "iter-4" is the commit Forge makes of this iteration's worktree.

| Check | Platform | Where | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- |
| Sent text masks credentials, mentions as chips (TC-29, golden) | Windows | dev workstation | go1.27.4 | iter-4 | passed | `ui/transcript` `TestSentTextMasksCredentials`, `testdata/usertext.golden`; `ui/usertext`, `ui/mask` |
| No remote `img src` before a click; click loads same-origin (TC-30 gate half) | Windows | dev workstation | go1.27.4 | iter-4 | passed | `ui/transcript` `TestRemoteImageWaitsForAClick`, `testdata/remoteimage.golden`; `ui/remoteimage` (incl. `fetch_test.go`) |
| Rating and remark stay local; package reaches no network | Windows | dev workstation | go1.27.4 | iter-4 | passed | `ui/feedbackui` `TestRatingAndRemarkStayLocal`, `TestPackageReachesNoUploadOrNetwork` |
| A committed rating redraws the control on a second connection (DH-T-UICHAT-16) | Windows | dev workstation | go1.27.4 | iter-4 | passed | `ui/feedbackui` `TestCommittedRatingRedrawsAnotherConnection`; `ui/transcript` `TestRecordRedrawsOutOfBand` |
| Shipped `dsh web` binary draws the rating control and keeps a rating | Windows | dev workstation | go1.27.4, real binary | iter-4 | passed | `test/e2e/harness-DSH-M3` "URL only after readiness" (21 steps passed) |
| Plan mode, goal strip and task list visible and controllable (DH-D-UICONV-7) | Windows | dev workstation | go1.27.4 | iter-5 | passed | `ui/docks` `TestPlanModeIsVisibleAndControllable`, `TestGoalStripIsVisibleAndControllable`, `TestTaskListFollowsTheLastWrite` |
| Plan review card approves through the real `exit_plan_mode`; plan mode ends by review | Windows | dev workstation | go1.27.4 | iter-5 | passed | `ui/interaction` `TestPlanReviewCardApprovesAndEndsPlanMode`; `ui/transcript` `TestAddedRedrawLeavesWithItsOwner` |
| Live stream and plan review in Chromium (TC-30 browser half) | Windows | dev workstation | go1.27.4, real `dsh web` (testhook build), Chrome via `DSH_BROWSER` | iter-5 | passed | `testkit/web` `TestLaneLiveStreamAndPlanReview` (docks toggle on, review card live, approve, docks plan off live, answer streamed, same document) |
| All `TestLane*` browser scenarios | Windows | dev workstation | Chrome via `DSH_BROWSER` | iter-5 | passed | `go test -tags scenario ./internal/testkit/web -run '^TestLane'`: ok (7 tests) |
| Closed tool output omitted, fetched on expansion, paged, cut-consistent, session-scoped (DH-D-UICONV-8) | Windows | dev workstation | go1.27.4 | iter-6 | passed | `ui/toolcard` `TestClosedCardFetchesItsOutputOnDemand`; `ui/transcript` `TestBodyAsOfCut` |
| Cold stored session steerable before its first prompt (docks) | Windows | dev workstation | go1.27.4 | iter-6 | passed | `ui/docks` `TestColdSessionIsSteerableBeforeItsFirstPrompt` |
| Chromium: shipped `web` profile, plan mode on a cold session before any prompt, review card, approve; closed card output fetched on click | Windows | dev workstation | Chrome via `DSH_BROWSER` | iter-6 | passed | `go test -tags scenario ./internal/testkit/web -run '^TestLane'`: ok (all lanes, 68s; `TestLaneLiveStreamAndPlanReview` with no test layer, `TestLaneSendApproveOnceAndReload` lazy output) |
| Chromium, shipped `web` profile: a `todo_write` from `tool.todo` (serial config) draws two tasks, one in progress, on the live docks | Windows | dev workstation | Chrome via `DSH_BROWSER` | iter-7 | passed | `TestLaneLiveStreamAndPlanReview` (second turn); all `TestLane*`: ok (65s) |
| All checks | Linux, macOS | | | | not run | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| Secret masking wiring (`secret.Store.MaskString` in `ui/transcript/component.go`) | iteration 1 | | approved as is | operator (Forge default) | `7c00e505` |
| Credential reveal route | iteration 1 | | deferred to a follow-up workstream | operator (Forge default) | |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| none yet | | | | | |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source: the branch above at the iteration-4 worktree, based on `ae2bdff2` (origin/main `5452e3db`
merged). Toolchain `go1.27.4` windows/amd64. The e2e test builds its own `dsh` from the checkout.

### Environment and fixture
Windows, PowerShell 7. A temp home per test; the e2e seeds session `wp-held-open` with a user message
and the answer "two sources", starts `dsh web --port 0 --no-open`, and rates the answer through its
control with the page's form token and same-origin `Origin`.

### Exact tests and commands
- `go -C src/harness build ./...`
- `go -C src/harness test -race ./internal/ui/feedbackui/ ./internal/ui/transcript/... ./internal/ui/remoteimage/ ./internal/ui/mask/ ./internal/ui/usertext/ ./internal/ui/render/ ./internal/ui/product/ ./internal/human/feedback/ ./internal/boot/builtin/ ./internal/boot/profile/ ./internal/ui/msg/ ./internal/archtest/`
- `go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M3/ -run '^(TestE2E_WebProductPrintsURLOnlyWhenReady|TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_assembled_web_product)$'`
- `go -C src/harness test -race ./internal/ui/docks ./internal/ui/interaction ./internal/delegate/plan ./internal/delegate/goal` (iteration 5)
- `DSH_BROWSER=<chrome.exe> go -C src/harness test -tags scenario ./internal/testkit/web -run '^TestLane'` (iteration 5)
- `go -C src/harness test -race ./internal/ui/docks ./internal/ui/toolcard ./internal/ui/transcript/... ./internal/ui/interaction ./internal/ui/feedbackui ./internal/ui/remoteimage ./internal/delegate/plan/... ./internal/delegate/goal/... ./internal/tools/items/todo ./internal/ui/product` and `go -C src/harness test ./internal/boot ./internal/boot/builtin ./internal/boot/profile` (iteration 6)
- `DSH_REQUIRE_SCENARIOS`: unset. Credential kind: `none`.

### Run identifiers
No gate lanes and no hosted browser run yet: the lanes run only on the commit whose records are
committed as evidence, now that 41.8 and 41.9 have landed (next evidence commit).

### Results
- build: exit 0.
- `ok`: ui/feedbackui, ui/transcript, ui/transcript/live, ui/remoteimage, ui/mask, ui/usertext,
  ui/render, ui/product, human/feedback.
- e2e: `ok` (2 scenarios, 21 steps passed).
- Known failures identical on the base, outside this stage: archtest `TestNoHTTPClientOutsideEgress`,
  `TestEgressCensus` (tools/endpoint, tools/scriptwire, ui/modelpicker), `TestOnlyAttachmentsDecodeImages`,
  `TestNoSetenvOutsideTheStarter`; msg `TestEveryKeyHasBothLanguages` (gallery keys); boot/profile
  `TestBuiltinProfilesCompose` (wire.acp, ui.menu); boot/builtin `TestReleaseStorage6Seed` (seed PNG); ui/interaction `TestLiveAnswerAndDenialRedrawFromTheFold` (inherited, unchanged code).

### Cleanup evidence
Tests use `t.TempDir()` homes; the e2e stops its `dsh` process at cleanup.

### Open items
- Gate lanes (Windows, WSL) and the hosted browser lane on the evidence commit.
- 41.6 export/send exit (H-15, unreachable by design in M4); credential reveal route (follow-up workstream).
- `stage-status` keeps `DH-S-41: open`, and this record reads open, until the items above close.
