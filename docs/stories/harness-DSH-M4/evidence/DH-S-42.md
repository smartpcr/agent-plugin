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
- complete browser drivers for the guarded batch 42.8. Both scenarios drive Chromium in the repository
  (`ui_side_scenario_test.go`); UIKIT-4 has the testhook fast/slow menu fixture `ui.testkit-menus`
  (`boot/builtin/testhook_menus.go`), and a session row now names its menu (`data-menu`) whenever "session" has
  contributions (`ui/nav`). UISIDE-1 now replays its turns through the testhook `llm.testkit-route` and an
  in-test model server (`newSideModel`: a turn that runs for seconds, one that runs until stopped, one the model
  fails), and asserts the running mark in the other tab, unread in both tabs while A is minimized and cleared on
  show, the stop-and-archive dialog (cancel, then stop, undo, the turn recorded `aborted`). Behaviours the
  product lacks are real assertions that fail and let later steps run, not skipped steps: a mark-unread row
  action, a failure mark on a failed session's row, and the list's keyboard (arrows, Home/End, Left/Right on a
  group, arrows into search results), all DH-D-UISIDE-1 gaps. UIKIT-4 opens the shortcut help and searches it by a key, a check that fails while the help has no search field
  (Stage 8.2). Neither scenario has passed a full local run yet: UIKIT-4's local runs (`.forge/k10.log`, `.forge/k11.log`) pass every
  step through the keymap and fail only at the shortcut help's search field (Stage 8.2);
- the guarded run itself. By the operator's decision, the operator runs it on a machine with pinned Chrome
  (`DSH_BROWSER`) after the batch lands;
- gate lane runs on the evidence commit;
- reviewer approval.

## Steps

| Step | Deliverable | State |
| --- | --- | --- |
| vendor | xterm 6.0.0 and addon-fit 0.11.0 under `internal/ui/vendor/files/xterm`, byte-identical to the registry tarballs; `Family(FamilyXterm)` keeps xterm out of the main import map | built |
| 42.3 | `internal/ui/side`: kind registry, per-person tabs in kv `ui-side` (a second process reads them fresh), `?side=`, strip, pop-out, open/close routes; roster kinds (`Kind.Tabs`) whose tabs are not stored; ask-first close of a busy tab (`Kind.Busy`); release of a deleted session's tabs for every person (sweep at start and every minute); `side.layout` (`PUT /sessions/{sid}/side/layout`: order, pane of each tab, split; unknown, repeated or unordered ids refused with 422) and `?side=<tab>&side2=<tab>` drawing two panes, with split, unsplit and move-to-other-pane controls; live `side` stream topic (another page's or another process's change redraws `#side`; an unchanged state draws nothing); the header toggle `#side-toggle` | built |
| 42.6 | `internal/ui/term`: framed `<dsh-terminal>` island (fit, resize message, reconnect, snapshot on attach, host-answered queries muted in the viewer, sizes clamped to `proc.MaxSide`); `term:<id>` tabs are the owner's userterm roster; closing a non-idle terminal asks first; typed control frames (`?ctl=1`): an earlier viewer is read-only, follows the host size and can Take control; an agent's terminal (world terminal of the session not owned by `user:`) is an `aterm:<id>` tab after the user's, showing its screen read-only, never closed from the page, and marks `#side-toggle` (`data-mark="agent-terminal"`, link to that tab), drawn with the page header; an open panel's strip picks the tab up within the `side` topic's 2 s poll |  built; open: full-screen redraw after an owner resize and terminal-socket recovery are not yet exercised in a browser (see Scenarios) |
| 42.7 | `internal/ui/sessionpanel`: facts, regions, docking preference; no "open in" control (`/panel/open-in` answers 404). Entry choices (DH-ADR-UISIDE-9): `ui/entries` More menu and toggle route; `nav.hidden` (`ui/nav/entries.go`, route `nav.entries`) filters labelled `shell.nav` entries through `Shell.Hide`/`Entries`; `side.hidden` (`ui/side/entries.go`, route `side.entries`) filters the start page's "new" buttons; "Browse plugins"/"Create your plugin" drawn only when routes `plugins.page`/`plugins.create` exist | built |
| 42.8 | batch `42.8` in `tools/harness-gate/guarded/batch.go` (`TestBatchOfDHS42`); scenario bindings `//dsh:scenario DH-E-UISIDE-1` and `//dsh:scenario DH-E-UIKIT-4` in `internal/testkit/scenarios/ui_side_scenario_test.go` | partly built: bindings registered and compiling; browser drivers written in the repository; product gaps fail as assertions; the operator runs the batch after it lands |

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
| Agent terminal in the roster: `aterm:` tab after the user's, screen read-only, toggle marked and pointing at it, guest sees neither, closing the tab leaves the agent's terminal, mark gone once it ends | `go -C src/harness test -race ./internal/ui/term ./internal/world/terminal ./internal/host/userterm` (`TestTerminalTab`) | passed |
| Side toggle on a fresh session opens the empty panel's start page (`?side=t1`), not the collapsed page | `$env:DSH_BROWSER=<chrome>; go -C src/harness test -tags scenario -run '^TestLaneTerminalSurvivesReload$' ./internal/testkit/web/` (first step) | passed |
| Live toggle and agent screen: an agent's terminal starting while the panel is closed redraws only `#side-toggle` (marked, pointing at it); the shown agent screen's new output (`Tab.Rev`, the terminal's output seq) redraws only `#side-live-<tab>`; the mark goes when it ends | `go -C src/harness test -race ./internal/ui/side` (`TestTheToggleAndAnAgentScreenFollow`) | passed |
| Session panel in a browser: "keep docked" at 1440 px draws it beside the transcript, not as a popover; at 700 px it is hidden until the toggle opens the overlay; Escape closes it and focus returns to the toggle | `$env:DSH_BROWSER=<chrome>; go -C src/harness test -tags scenario -run '^TestLaneSessionPanelDocksAndCloses$' ./internal/testkit/web/` | passed |
| Entry choices: hidden entries kept per person, reachable from More, unknown id refused, plugin links conditional | `go -C src/harness test -race ./internal/ui/side ./internal/ui/shell ./internal/ui/nav` (`TestStartPageEntries`, `TestHiddenEntriesLeaveTheRegion`) | passed |

Blocked baseline checks (they fail before this stage's changes too, so they prove nothing about it either way):

| Check | Command | Result |
| --- | --- | --- |
| Egress census (`census.golden`) | `go -C src/harness test ./internal/archtest -run '^TestEgressCensus$'` | fails: five pre-existing omissions (`tools/endpoint`, `tools/scriptwire`, `ui/modelpicker`, `ui/nav`, `ui/transcript`), none in a package this stage adds; `ui/side`, `ui/term` and `ui/sessionpanel` are not reported |
| Whole catalog package | `go -C src/harness test ./internal/boot/catalog` | fails in `TestSourceRules` (pre-existing) |
## Scenarios

| Scenario | Venue | Result |
| --- | --- | --- |
| DH-E-UISIDE-1 (two browser tabs and a second dsh process on scratch homes) | operator, pinned Chrome | not run as a batch. The in-repo driver (`TestTwoTabsAndAProcessKeepOneSessionList`) drives two tabs, rename/move/pin, archive and undo, a second `dsh session import` process, a restart, delete returning 404, and the docked and overlay panel, plus the replayed running, hidden-unread, failing and stop-and-archive steps. The third session is made through s1's workspace id (the nav group's `nav-new` form), never by re-adding the path. Product gaps (mark unread, failure mark, list keyboard) fail as assertions |
| DH-E-UIKIT-4 (a stale context-menu item fails and says so) | operator, pinned Chrome | not run. The in-repo driver (`TestContextMenuAndShortcuts`) and the testhook fixture `ui.testkit-menus` cover: a right-click on the real session row (fast item, omitted-slow row, within the timeout), Shift+F10 placing the menu at the row, the text field keeping the browser menu, the stale item putting a notice in `#notices` after another tab deletes the session, and on `/ui/keymap` a clashing chord refused beside its row, a free chord kept after reload and sending in a second tab, and the default sending after the restore. It opens the shortcut help (`/ui/shortcuts` into `#dialogs`) and asserts that typing the send chord's key into its search field leaves only rows holding that key; the help has no search field yet, so that check fails. Clicks are bounded (`sideVisible`, `sideDo`) so a hidden target fails with its rect instead of hanging. k-context now leaves a used item's form in place (hidden) until its request is answered, so the refusal reaches `#notices` ("404 Not Found the resource does not exist"), and Escape returns focus to the row redrawn for the same `data-menu`. Two local runs: every step passes except the shortcut help's search field |
| xterm island survives reload with a full-screen program (`top`) | browser lane | passed on the Windows lane (`TestLaneTerminalSurvivesReload`): the lane proxy drops the terminal socket and holds the network down; what is typed meanwhile never reaches the shell, and the island reattaches by itself and takes input. A full-screen program on the alternate screen (`laneFullScreen`: pwsh on Windows, bash on POSIX, which redraws its size on its last row) redraws at the new size after the owner's pane shrinks and is restored after a reload. `top` itself is not run: the lane's program stands in for it. The same lane on Linux/WSL runs the bash form |
| Session panel docking (wide), overlay (narrow), Escape and focus | browser lane | passed (`TestLaneSessionPanelDocksAndCloses`) |
