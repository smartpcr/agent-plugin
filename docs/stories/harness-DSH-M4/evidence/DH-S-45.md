# DH-S-45 evidence

Closure status: open

This is the evidence record for impl.md DH-S-45 in story `harness:DSH-M4`. It covers implementation-plan Stage 8.10: the web product's first run, its status, stop and host-gone notice, and the speed gate.

DH-S-45 is **not** `built`. One part is still missing: approval notifications from the attention stream (45.2, DH-E-WEBAPP-4). The `/events/attention` route exists in `host.stream`, but no component feeds it yet. The stream's producer is DH-D-API-4 (A19) and the script that shows notifications is DH-D-UICORE-3 (C1). The gate lanes have not run on the evidence commit.

## Steps

| Step | Deliverable | State | Notes |
| --- | --- | --- | --- |
| 45.1 | DH-D-WEBAPP-3 first run | done | `ui/setup`. It refuses to save while model requests are off and links to Data sharing. It keeps the Model field. The key is rolled back truthfully. When a provider is removed, the conversation moves to the next provider whose key resolves. |
| 45.2 | DH-D-WEBAPP-4 manifest | done | `brand/app.webmanifest` and the drawn icons. |
| 45.2 | DH-D-WEBAPP-4 attention | open | The "this browser" card, the `dsh-notify` cookie and a test notification exist. Approval notifications need the attention stream's producer. |
| 45.3 | DH-D-WEBAPP-5 status, stop | done | The routes are owner-only. The live `product` stream source replaces the status on `product.Changed`. The stop page lists all running work. A failed stop can be retried. |
| 45.3 | Host-gone notice, release parity | done | `#product-gone` names `dsh web` in en and zh. The stylesheet shows it only while `#ui-state` is reconnecting or stalled. `#ui-state` `data-release` equals `/about`'s release on the assembled profile. The signed-out page belongs to A18. |
| 45.4 | DH-D-WEBAPP-7 speed gate | done (server half) | `TestBudgetOpenSessionPage` and `TestBudgetLoadEarlierPage` time the transcript paths over the seeded 240-turn session against the compiled ceilings. Local medians: about 0.23-0.30 s against a 1.125 s ceiling, and about 0.22-0.26 s against 0.875 s. The browser half is DH-E-WEBAPP-6 (48.15). |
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