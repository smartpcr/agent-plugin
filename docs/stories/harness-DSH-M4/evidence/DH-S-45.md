# DH-S-45 evidence

Closure status: open

This is the evidence record for impl.md DH-S-45 in story `harness:DSH-M4`. It covers implementation-plan Stage 8.10: the web product's first run, its status, stop and host-gone notice, and the speed gate.

DH-S-45 is **not** `built`. The speed gate (45.4, DH-E-WEBAPP-6) is still open. Every DH-E-WEBAPP-6 measurement is now authored and within its ceiling locally, but three things are missing. The lane's tripwire still flags one `#transcript-live` out-of-band frame on the trajectory page. The request budget is logged, not judged. The reference-runner calibration has not run. Attention is done: `ui.interaction` feeds `/events/attention` with waiting approvals and questions, their settlement and finished turns; one tab per browser holds the stream whatever the choice, shows the notifications while `dsh-notify` is on, and every tab's title carries a marker while something waits. The gate lanes have not run on the evidence commit.

## Steps

| Step | Deliverable | State | Notes |
| --- | --- | --- | --- |
| 45.1 | DH-D-WEBAPP-3 first run | done | `ui/setup`. It refuses to save while model requests are off and links to Data sharing. It keeps the Model field. The key is rolled back truthfully. When a provider is removed, the conversation moves to the next provider whose key resolves. |
| 45.2 | DH-D-WEBAPP-4 manifest | done | `brand/app.webmanifest` and the drawn icons. |
| 45.2 | DH-D-WEBAPP-4 attention | done | The "this browser" card, the `dsh-notify` cookie and a test notification exist. Approvals and questions are notified from `/events/attention` by the tab that holds the `dsh-attention` Web Lock; a click opens the session. A finished turn in a root session is told once (`Committed` turn end, not interrupted). The `dsh-waiting` list puts ● before every tab's own title until the item settles. Turning notifications on in Settings takes effect in the page already loaded. The island is pinned in view so a scrolled page loads it (`TestAttentionTellsEachWaitingItemOnce`; `TestLaneAttentionNotifies` in Chromium enables through Settings, then checks the approval, the marker set and cleared, and the finished-turn notification). |
| 45.3 | DH-D-WEBAPP-5 status, stop | done | The routes are owner-only. The live `product` stream source replaces the status on `product.Changed`. The stop page lists all running work. A failed stop can be retried. |
| 45.3 | Host-gone notice, release parity | done | `#product-gone` names `dsh web` in en and zh. The stylesheet shows it only while `#ui-state` is reconnecting or stalled. `#ui-state` `data-release` equals `/about`'s release on the assembled profile. The signed-out page belongs to A18. |
| 45.4 | DH-D-WEBAPP-7 speed gate | open (browser half) | The 240-turn session is journaled as production events (240 turns, 40 `read_file` calls with `tool/result` drawn as tool cards, 20 code fences; the counts are asserted). `TestBudgetOpenSessionPage`, `TestBudgetLoadEarlierPage` and `TestBudgetSlowestEarlierPage` time the transcript paths against the compiled ceilings. Local medians: 64 ms against a 1.125 s ceiling; 61 ms and, for the slowest of 6 earlier pages, 71 ms against 0.875 s. In Chromium, `TestLaneSpeedBudgets` runs 3 fresh hosts and browsers over a home seeded by `bench.Seed` and judges open-session (local medians 0.46-0.59 s of 1.125 s), load-earlier-page (66-73 ms of 0.875 s), longest-stall (0 ms of 250 ms) and enter-to-first-reply (61-106 ms of 2.75 s), with raw samples and the host's first-byte share. Before the footer fix the same lane measured open-session at 1.0-1.43 s (failing) and load-earlier-page at 0.69 s: a CPU profile of the host showed `feedback.Service.List` folding the whole session once per assistant message drawn. The transcript now reads the footer state once per render. Iteration 8:

- The replay paces a reply (`pace: {every: 16ms, deltas: 120}`).
- The lane sends in the benchmark session and asserts turn 241.
- It loads every older page (6) and opens the trajectory view.
- It checks that the typing overlaps the reply.
- It times replies at a rendering opportunity.

Local medians against their ceilings:

| Measurement | Median | Ceiling |
| --- | --- | --- |
| open-session | 0.65 s | 1.125 s |
| load-earlier-page | 138 ms | 875 ms |
| first-trajectory-view | 244 ms | 650 ms |
| enter-to-first-reply | 379 ms | 2.75 s |
| whole-reply | 2.19 s | 4.484 s; the floor is 1.92 s |
| typing-while-streaming | 214 ms | 1.25 s |
| longest-stall | 0 ms | 250 ms |
| resume-baseline (`TestBudgetResumeBaseline`, 100,000 deltas, 689 KB, no race detector) | 25 ms | 125 ms |

The trajectory page used to replay the whole log over its stream (25 out-of-band errors), so it now draws at the head (`ui.Page.Cursor`).

Still open:

- one `#transcript-live` baseline frame the trajectory page has no target for, which fails the lane's tripwire;
- the request-budget assertion, which is logged only;
- the reference-runner calibration. |
| 45.5 | DH-D-WEBAPP-8 duty checklist, guide | done | `TestDesktopDuties` and `docs/guide/{install-and-start,coming-from-desktop,service-manager}.md`. |

## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| First-run redirects on an empty home (TC-34) | Windows, local | passed: `go test -tags scenario -count=2 -run '^TestWebapp(FirstRun\|ShellGolden)$' ./internal/testkit/scenarios/` |
| Shell HTML and CSP header stable, host-gone wording and release parity (TC-35 golden, DH-T-WEBAPP-11) | Windows, local | passed: the same command, two runs in one process |
| CSP-violation-free load in Chromium (TC-35 browser) | Windows, local Chrome via `DSH_BROWSER` | passed: `TestLaneFirstRunWithoutCSPViolations` |
| Speed budgets (DH-T-WEBAPP-13) | Windows, local | passed: `go test -race ./test/bench/web/` |
| Product unit tests | Windows, local | passed except `TestCompositionEqualsInventory`. That test fails because of an existing clash between the `ui.files` and `preview.files` routes that this stage did not cause. |
| All rows | Linux (WSL), macOS | not run (lanes start on the evidence commit only) |