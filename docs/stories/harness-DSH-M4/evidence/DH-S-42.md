# DH-S-42 evidence

Closure status: open

This is the evidence record of impl.md DH-S-42 for story `harness:DSH-M4`. It holds **Stage 8.6** of the
implementation plan:
- vendoring xterm;
- 42.3, the side panel;
- 42.6, terminals;
- 42.7, the session panel and entry choices;
- 42.8, the guarded batch of DH-E-UISIDE-1 and DH-E-UIKIT-4.

The work is on branch `ws/harness-DSH-M4/phase-browser-ui-at-parity-stage-side-panel-terminals-and-sidebar-guarded-batch`,
which is not merged.

DH-S-42 is **not** `built`, and `test/harness/acceptance-index.yaml` does not mark it built. It is still missing:
- the implementation gaps listed below;
- the scenario bodies of the guarded batch 42.8;
- the guarded run itself. By the operator's decision, the operator runs it on a machine with pinned Chrome
  (`DSH_BROWSER`) after the batch lands;
- gate lane runs on the evidence commit;
- reviewer approval.

## Steps

| Step | Deliverable | State |
| --- | --- | --- |
| vendor | xterm 6.0.0 and addon-fit 0.11.0 under `internal/ui/vendor/files/xterm`, byte-identical to the registry tarballs; `Family(FamilyXterm)` keeps xterm out of the main import map | built |
| 42.3 | `internal/ui/side`: kind registry, per-person tabs in kv `ui-side` (a second process reads them fresh), `?side=`, strip, pop-out, open/close routes; roster kinds (`Kind.Tabs`) whose tabs are not stored; ask-first close of a busy tab (`Kind.Busy`); release of a deleted session's tabs for every person (sweep at start and every minute); `side.layout` (`PUT /sessions/{sid}/side/layout`: order, pane of each tab, split; unknown, repeated or unordered ids refused with 422) and `?side=<tab>&side2=<tab>` drawing two panes, with split, unsplit and move-to-other-pane controls | partly built: no live push of side state to open pages |
| 42.6 | `internal/ui/term`: framed `<dsh-terminal>` island (fit, resize message, reconnect, snapshot on attach, host-answered queries muted in the viewer, sizes clamped to `proc.MaxSide`); `term:<id>` tabs are the owner's userterm roster; closing a non-idle terminal asks first | partly built: no read-only state or host-size following for an earlier viewer, no agent-terminal mark (agent terminals are not in the userterm roster) |
| 42.7 | `internal/ui/sessionpanel`: facts, regions, docking preference; no "open in" control (`/panel/open-in` answers 404). Entry choices (DH-ADR-UISIDE-9): `ui/entries` More menu and toggle route; `nav.hidden` (`ui/nav/entries.go`, route `nav.entries`) filters labelled `shell.nav` entries through `Shell.Hide`/`Entries`; `side.hidden` (`ui/side/entries.go`, route `side.entries`) filters the start page's "new" buttons; "Browse plugins"/"Create your plugin" drawn only when routes `plugins.page`/`plugins.create` exist | built |
| 42.8 | batch `42.8` in `tools/harness-gate/guarded/batch.go` (`TestBatchOfDHS42`); scenario bodies `//dsh:scenario DH-E-UISIDE-1` and `//dsh:scenario DH-E-UIKIT-4` in `internal/testkit/scenarios/ui_side_scenario_test.go` | built; run by the operator after the batch lands |

## Checks run

Passing targeted checks:

| Check | Command | Result |
| --- | --- | --- |
| Terminal in a real browser: new terminal, fit, muted queries, typed command, reload restores the screen, close (confirmed when asked) ends it | `go -C src/harness test -tags scenario -run '^TestLaneTerminalSurvivesReload$' ./internal/testkit/web/` (local Chrome) | passed |
| Side store, routes, sweep, layout (`TestLayout`: two connections, 422 refusals, two panes, close unsplits) | `go -C src/harness test -race ./internal/ui/side` | passed (coverage 83.6%) |
| Terminal tabs from the roster, busy confirm, owner only | `go -C src/harness test -race ./internal/ui/term` | passed |
| Packages around them | `go -C src/harness test ./internal/ui/shell ./internal/ui/msg ./internal/ui/preview ./internal/ui/sessionpanel ./internal/ui/vendor ./internal/ui/composer ./internal/host/web ./internal/host/userterm ./internal/host/routes/terminals ./internal/world/terminal` | passed |
| Catalogue golden (`catalog.golden`) | `go -C src/harness test ./internal/boot/catalog -run '^TestCatalogListsComponentsByName$'` | passed |
| Composed golden (`composed.golden`) | `go -C src/harness test ./internal/boot/profile -run '^(TestAdminCompositionIsOffline\|TestWebProfileHasNoGallery)$'` and `go -C src/harness test ./internal/ui/product` | passed |
| Batch registration | `GOWORK=off go -C tools/harness-gate test ./guarded -run '^TestBatchOfDHS42$'` | passed |
| Split panes, `side2` kept on first draw and on reconnect, side-by-side then stacked geometry, a layout change from another page drawn live | `$env:DSH_BROWSER=<chrome>; go -C src/harness test -tags scenario -run '^TestLaneSidePanesSplit$' ./internal/testkit/web/` | passed |
| Viewer ownership: a second socket makes the island read-only, it follows a 97x23 host resize, Take control makes it the fitted owner | `go -C src/harness test -tags scenario -run '^TestLaneTerminalSurvivesReload$' ./internal/testkit/web/`; `go -C src/harness test -race ./internal/host/routes/terminals ./internal/host/userterm` (`TestATypedSocketKnowsWhetherItOwnsInput`) | passed |
| Live side state (`side` topic): another page's change is drawn, an unchanged state is not | `go -C src/harness test -race ./internal/ui/side` (`TestOtherPagesFollowTheSideState`) | passed |
| Entry choices: hidden entries kept per person, reachable from More, unknown id refused, plugin links conditional | `go -C src/harness test -race ./internal/ui/side ./internal/ui/shell ./internal/ui/nav` (`TestStartPageEntries`, `TestHiddenEntriesLeaveTheRegion`) | passed |

Blocked baseline checks (they fail before this stage's changes too, so they prove nothing about it either way):

| Check | Command | Result |
| --- | --- | --- |
| Egress census (`census.golden`) | `go -C src/harness test ./internal/archtest -run '^TestEgressCensus$'` | fails: five pre-existing omissions (`tools/endpoint`, `tools/scriptwire`, `ui/modelpicker`, `ui/nav`, `ui/transcript`), none in a package this stage adds; `ui/side`, `ui/term` and `ui/sessionpanel` are not reported |
| Whole catalog package | `go -C src/harness test ./internal/boot/catalog` | fails in `TestSourceRules` (pre-existing) |
## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| DH-E-UISIDE-1 (two browser tabs and a second dsh process on scratch homes) | operator, pinned Chrome | not run yet: body authored, the operator runs batch 42.8 after it lands |
| DH-E-UIKIT-4 (a stale context-menu item fails and says so) | operator, pinned Chrome | not run yet: body authored, the operator runs batch 42.8 after it lands |
| xterm island survives reload with a full-screen program (`top`) | browser lane | not run as named: the lane test uses a shell and `echo` (Windows has no `top`), and does not yet cover host resize or a network drop |
| Session panel docking (wide), overlay (narrow), Escape and focus | browser lane | not run: the CSS rules are checked in a unit test, not in a browser |
