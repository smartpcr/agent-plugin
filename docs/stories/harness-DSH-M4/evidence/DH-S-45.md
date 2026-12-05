# DH-S-45 evidence

Closure status: open

This is the evidence record for impl.md DH-S-45 in story `harness:DSH-M4`. It covers implementation-plan Stage 8.10: the web product's first run, its status, stop and host-gone notice, and the speed gate.

DH-S-45 is **not** `built`. The speed gate (45.4, DH-E-WEBAPP-6) is still open. Every DH-E-WEBAPP-6 measurement, the request budget and the startup and size caps are authored and within their limits locally, and the lane passes with its tripwire clean. What is missing is the reference-runner calibration, which has not run. Attention is done: `ui.interaction` feeds `/events/attention` with waiting approvals and questions, their settlement and finished turns; one tab per browser holds the stream whatever the choice (an element a swap removes gives the lock up, and a grant that races the abort is given straight back: `TestLaneAttentionSurvivesASwap`, `TestLaneAttentionGrantRacingASwap`), shows the notifications while `dsh-notify` is on, and every tab's title carries a marker while something waits. The stream's connect baseline redraws `#shell-notices`, so the island sits in a preserved `#dsh-attention` holder and `dsh-notify` keeps its stream across the move (`connectedMoveCallback`; `TestLaneAttentionKeptAcrossARedraw` counts one attention stream, connected once). On a browser without `moveBefore`, htmx falls back to `replaceChild`, which detaches the holder and reattaches it within the same swap. `disconnectedCallback` therefore waits a microtask and aborts only if the element is still detached; the `withoutMoveBefore` subtest covers that path. The gate lanes have not run on the evidence commit.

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
| resume-baseline (`TestBudgetResumeBaseline`, 100,000 deltas, no race detector) | 18-27 ms | 125 ms |
| launch-to-url (`TestBudgetLaunchToURL`, fresh home, after one untimed launch) | 0.44-0.95 s | 3 s (first measurement) |

Size caps, set from the first measurement (`bench.Caps`, `TestBudgetEmbeddedUIBytes`, `TestBudgetResumeBaseline`):

| Size | Measured | Cap |
| --- | --- | --- |
| embedded-ui-bytes (every file `internal/ui/...` embeds) | 946,073 B | 1,179,648 B |
| first-party-script-bytes (`.js`, no vendored library, no htmx) | 107,353 B | 131,072 B |
| resume-baseline-bytes (the live baseline of 100,000 deltas) | 689,050 B | 786,432 B |

Request budget (DH-ADR-WEBAPP-7): `firstLoad` in `TestLaneSpeedBudgets` waits for both streams and 1 s of quiet, then asserts, in the page, exactly one navigation, exactly the `/events/attention` and `{session}/live` streams each connected once, and every other request a fingerprinted recorded asset (`/assets/...` or `/ui/{component}/...`), none fetched twice and none an XHR or fetch. The model picker that used to load by `hx-trigger="load"` is drawn inline by the composer (`composer.Picker`, `TestComposerDrawsTheModelPickerInPlace`); with the old wiring the lane fails on `/sessions/{sid}/model (xmlhttprequest)`.

The trajectory page used to replay the whole log over its stream (25 out-of-band errors), so it now draws at the head (`ui.Page.Cursor`). It also holds hidden `#transcript`, `#transcript-live` and `#stream-cursor` targets, so the live-tail baseline every session stream sends lands out of sight instead of failing the lane's tripwire.

Still open:

- the reference-runner calibration. |
| 45.5 | DH-D-WEBAPP-8 duty checklist, guide | done | `TestDesktopDuties` and `docs/guide/{install-and-start,coming-from-desktop,service-manager}.md`. |

## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| First-run redirects on an empty home (TC-34) | Windows, local | passed: `go test -tags scenario -count=2 -run '^TestWebapp(FirstRun\|ShellGolden)$' ./internal/testkit/scenarios/` |
| Shell HTML and CSP header stable, host-gone wording and release parity (TC-35 golden, DH-T-WEBAPP-11) | Windows, local | passed: the same command, two runs in one process |
| CSP-violation-free load in Chromium (TC-35 browser) | Windows, local Chrome via `DSH_BROWSER` | passed: `TestLaneFirstRunWithoutCSPViolations` |
| Speed budgets and caps (DH-T-WEBAPP-13) | Windows, local | passed: `go test -run '^TestBudget' -v ./test/bench/web/` (no race detector; timings are judged uninstrumented) |
| Speed budgets under the race detector | Windows, local | not a timing record: `go test -race ./test/bench/web/` fails `TestBudgetResumeBaseline` (samples 194.8, 203.1 and 228.9 ms against 125 ms) because instrumentation multiplies the cost about 8 times; the ceiling is unchanged and the race check of the code it measures is the `-race` run of `ui/transcript`, `ui/work/trajectory` and `llm/replay` |
| Request budget and speed lane in Chromium | Windows, local Chrome via `DSH_BROWSER` | passed: `go test -tags scenario -run '^TestLaneSpeedBudgets$' ./internal/testkit/web/` |
| Product unit tests | Windows, local | passed except `TestCompositionEqualsInventory`. That test fails because of an existing clash between the `ui.files` and `preview.files` routes that this stage did not cause. |
| All rows | Linux (WSL), macOS | not run (lanes start on the evidence commit only) |