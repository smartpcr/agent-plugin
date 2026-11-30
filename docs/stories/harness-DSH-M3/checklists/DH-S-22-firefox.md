# DH-S-22 step 22.12 -- Firefox checklist (TC-25m)

The written checklist a person walks in Firefox for impl.md step 22.12
(implementation-plan Stage 5.11). It runs last, per tech-spec sec. 3.3, after 22.1,
after 22.2 and 22.3, and after every Chromium row of 22.4 to 22.11. The Chromium
driver does not reach Firefox or Safari, so these rows are recorded `manual` and
never `passed`. **Step 22.12 stays open by design** (M3-DEC-2, M3-C-7).

This file is deliberately not under `evidence/`. The M3 gate tests treat any entry
under `docs/stories/harness-DSH-M3/evidence/` as a record, and no record may come
before the M3 entry (M3-DEC-1). The operator keeps the filled walk files. The
binding writes its run files to `evidence/runs/` at acceptance time.

## Rows

| Row | Legs | Flow (Chromium twin) |
| --- | --- | --- |
| DH-E-UIKIT-5 | firefox, safari | Gallery composition (Stage 5.7, 22.7) |
| DH-E-UICONV-1 | firefox, safari | Transcript and streaming (Stage 5.7, 22.8; M3-DEC-4) |
| DH-E-API-1 | firefox, safari | Event stream across a cut, a park and a restart (Stage 5.5, 22.4) |
| DH-E-GOUISTACK-1 | firefox, safari | Honest connection state (Stage 5.5, 22.4) |
| DH-E-GOUISTACK-2 | firefox, safari | Unsent composer text survives (Stage 5.5, 22.4) |
| DH-E-UICORE-2 | firefox, safari | Reconnect keeps scroll position and pane sizes (Stage 5.6, 22.6) |
| DH-E-UICORE-3 | firefox, safari | Keyboard-only round trip (Stage 5.6, 22.6) |

Safari: every row is recorded `not run (macos-return-stage)`, because this story
has no macOS machine. The feature records these rows; the operator does nothing.

## Setup (lane machine)

1. Run `harness-gate entry --story harness:DSH-M3 --stage DH-S-22` and confirm it
   exits 0.
2. Build dsh and start `dsh web` on a scratch home with the replay layer, as the
   Chromium rows of 22.4 to 22.11 do. Note the URL.
3. Set `DSH_FIREFOX` to the Firefox binary and put `geckodriver` on `PATH`.
   `"$DSH_FIREFOX" --version` must print `Mozilla Firefox <version>`. The binding
   records a row as `not run` if its walk names a different version.
4. Open Firefox with a fresh profile: `"$DSH_FIREFOX" -profile <empty dir> <url>`.

## Walk file

Write one plain-text file per row. Name every item of the row's section below by
its ID (the code-formatted word that opens the item), each exactly once:

```text
version: Firefox 140.0.2
pass: <item ID>
differs: <item ID> -- <the defect filed, or the fallback seen>
# comment
```

The version number on the `version:` line must appear in the output of
`"$DSH_FIREFOX" --version`. The binding reads the item IDs of the row from this
file and records the row `not run` when the walk misses an item, names one twice,
names an item of another row, leaves a `pass:` or `differs:` line empty, gives a
`differs:` line no text after ` -- `, or holds a line of any other kind.

## The page's connection state

The rows of the event stream read the page's state from the element `#ui-state`:
in the Firefox devtools console, `document.querySelector('#ui-state').dataset.state`
prints `live`, `reconnecting`, `parked` or `reset`.

To **park** a tab (the stream cap, `StreamsPerPeer` = 4 streams per browser): with
the session open in tab 1, open the same session URL in four more tabs of the same
Firefox window. The fifth stream exceeds the cap and the longest-open stream, tab 1,
is parked. Before returning, switch back to tab 1 only long enough to read its state
in the console and confirm it is `parked`; bringing tab 1 to the front then
reconnects it, and tab 2 is parked in its place. This is the procedure the Chromium
twin drives (`stream_cut_park_restart_scenario_test.go`).

To **cut** the network, set the devtools network panel to *Offline* for 10 s
(impl.md 22.4). To **restart**, stop `dsh web` and start it again on the same home
and port.

## Items

### DH-E-UIKIT-5 -- gallery composition

- `uikit5.banner`: The unsupported-browser banner is hidden.
- `uikit5.keyboard`: The DH-E-UIKIT-1 keyboard steps match the widget table: Tab
  order is correct, the focus ring is visible, and Escape closes.
- `uikit5.scheme`: The DH-E-UIKIT-2 scheme steps match the widget table: the light,
  dark and system schemes all render, and contrast holds.
- `uikit5.popover`: A popover and a menu opened near each viewport edge are attached
  to their opener or, where anchoring is missing, centred and fully visible.
- `uikit5.icons`: Icons drawn from the sprite file render, with no missing glyphs.

### DH-E-UICONV-1 -- transcript and streaming

- `uiconv1.stream`: A reply streams in parts, and the transcript scrolls with it.
- `uiconv1.toolcard`: Tool cards show their real state (running, done, failed or
  denied) and their arguments.
- `uiconv1.script`: A pasted `<script>` renders as text and never runs.

### DH-E-API-1 -- the event stream across a cut, a park and a restart

- `api1.cut`: Cut the network for 10 s once the reply's first part shows: after
  reconnecting, the rest of the reply shows once, with no part missing or repeated.
- `api1.park`: Park tab 1 as above and confirm it reads `parked`; bring it to the
  front: it reads `live` and shows every event once, in order.
- `api1.restart`: Restart `dsh web`: tab 1 reads `reset` and then `live`, and its
  transcript equals the session's stored one.

### DH-E-GOUISTACK-1 -- honest connection state

- `gouistack1.cut`: During the cut tab 1 reads `reconnecting`, and `live` once the
  network is back.
- `gouistack1.park`: Once the fifth tab opens, tab 1 reads `parked`; after it is
  brought to the front it reads `live` and tab 2 reads `parked`.
- `gouistack1.restart`: Across the restart tab 1 reads `reconnecting`, then `reset`,
  then `live`, without a page reload.

### DH-E-GOUISTACK-2 -- unsent composer text survives

- `gouistack2.cut`: Text typed but not sent is still in the composer after the cut.
- `gouistack2.park`: It is still there after tab 1 is parked and brought back.
- `gouistack2.restart`: It is still there after the restart.

### DH-E-UICORE-2 -- reconnect keeps scroll and pane sizes

- `uicore2.scroll`: After a reconnect, the transcript keeps its scroll position.
- `uicore2.panes`: Resized panes keep their sizes across the reconnect.

### DH-E-UICORE-3 -- keyboard alone

- `uicore3.roundtrip`: Every action of the round trip is reachable with the
  keyboard alone: new session, send, open a tool card, switch scheme, close.
- `uicore3.focus`: Focus is never lost or trapped.
## Record

From the repository root, set one variable per row to its walk file, then run the
binding:

```text
DSH_S22_UIKIT5_FIREFOX_WALK=<file>  DSH_S22_UICONV1_FIREFOX_WALK=<file>
DSH_S22_API1_FIREFOX_WALK=<file>    DSH_S22_GOUISTACK1_FIREFOX_WALK=<file>
DSH_S22_GOUISTACK2_FIREFOX_WALK=<file>
DSH_S22_UICORE2_FIREFOX_WALK=<file> DSH_S22_UICORE3_FIREFOX_WALK=<file>
go -C src/harness test -tags e2e ./test/e2e/harness-DSH-M3/ \
  -run TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5
```

The binding prints one `row:` line per leg, each with venue `acceptance` and leg
`required`:

- Firefox: `manual (Firefox <v>; N items: P pass, D differ)` or `not run (<reason>)`.
- Safari: `not run (macos-return-stage)`.

Copy these rows into `evidence/DH-S-22.md`. After that,
`harness-gate ready --story harness:DSH-M3 --stage DH-S-22` names all fourteen
legs as open, so step 22.12 stays open (M3-C-7).
