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

Write one plain-text file per row, using these lines:

```text
version: Firefox 140.0.2
pass: <item>
differs: <item> -- <the defect filed, or the fallback seen>
# comment
```

The version number on the `version:` line must appear in the output of
`"$DSH_FIREFOX" --version`. A `differs:` line without ` -- `, or a line of any
other kind, makes the row `not run`. Write one `pass:` or `differs:` line for each
item below.

## Items

### DH-E-UIKIT-5 -- gallery composition

- The no-model banner is hidden once the replay layer answers.
- The DH-E-UIKIT-1 keyboard steps work: Tab order is correct, the focus ring is
  visible, and Escape closes.
- The DH-E-UIKIT-2 scheme steps work: the light, dark and system schemes all
  render, and contrast holds.
- A popover and a menu opened near each viewport edge stay inside the viewport.
- Sprite icons render, with no missing glyphs and no fallback boxes.
- In a narrow window the layout reflows without horizontal scrolling.

### DH-E-UICONV-1 -- transcript and streaming

- A reply streams token by token, and the transcript scrolls with it.
- Tool cards show their real state (running, done or failed) and their arguments.
- A pasted `<script>` renders as text and never runs.

### DH-E-API-1 -- the event stream across a cut, a park and a restart

- Cut the network (devtools offline) mid-reply: the stream resumes with no gap and
  no duplicate.
- Park the tab (switch away past the park timeout) and return: events resume in
  order.
- Restart `dsh web`: the page reconnects and the transcript is complete.

### DH-E-GOUISTACK-1 -- honest connection state

- The connected, reconnecting and offline states each show while they are true,
  and only then.
- After `dsh web` restarts, the state returns to connected without a page reload.

### DH-E-GOUISTACK-2 -- unsent composer text survives

- Text typed but not sent survives a network cut.
- The same text survives a park and a restart of `dsh web`.

### DH-E-UICORE-2 -- reconnect keeps scroll and pane sizes

- After a reconnect, the transcript keeps its scroll position.
- Resized panes keep their sizes across the reconnect.

### DH-E-UICORE-3 -- keyboard alone

- Every action of the round trip is reachable with the keyboard alone: new
  session, send, open a tool card, switch scheme, close.
- Focus is never lost or trapped.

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
