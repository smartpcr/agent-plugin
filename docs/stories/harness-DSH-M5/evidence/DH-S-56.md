# DH-S-56 evidence

Closure status: open

Run kind: rehearsal

Evidence record of [impl.md DH-S-56](../../../harness/impl.md#dh-s-56), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2; steps 56.1 and 56.2 are built by implementation-plan Stage 9.1, and steps 56.3 to 56.5 by Stage 9.2; the only run recorded below is the 56.10 rehearsal of Stage 9.6, which started no scenario and never counts (D-M5-1, P-284). Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 56.1 | DH-D-XINSPECT-1 | 075d47d92bf2292953cbe1cc9279fc7673e1ec54 | `x/inspect` (`Snapshot`, `Recorder`, owner-only `/debug` routes), the observer seam in `util/egress`, and the default-off bundle `x.inspect.yml`. The log and statistics pages are step 56.3. |
| 56.2 | DH-D-XINSPECT-2 | 075d47d92bf2292953cbe1cc9279fc7673e1ec54 | `x/inspect/profile`: seven kinds, local host only, 60 s maximum, its own switch, `enabled` on `x.inspect:profile`, off by default. |
| 56.3 | DH-D-XINSPECT-3 | 94ae14bd10bcaec4ee944f626ff49f28fedddc40 | `x/inspect` (`log.go`): owner-only `session.log` and `session.log.event`, every event once and in order, page by page, filtered by type and class. `internal/x/stats`: the `stepStats` projection and the owner-only `session.stats` page; its rows are the fold's checkpointed state, so there is no new table and no migration. Golden `testdata/step_stats.golden`. Step (5) of `DH-E-XINSPECT-1` is authored, not run. |
| 56.4 | DH-D-UIWORK-2 | 94ae14bd10bcaec4ee944f626ff49f28fedddc40 | `ui/work/trajectory/overview.go`: `trajectory.overview`, an inline SVG strip with links for zoom and pan, with the totals inside the fragment. Golden `testdata/trajectory.golden`. |
| 56.5 | DH-D-UIWORK-3 | 94ae14bd10bcaec4ee944f626ff49f28fedddc40 | `ui/work/trajectory/values`: memory only, bounded by count and bytes, `live`, `evicted`, `too-large` or `not-live`, shown masked. `TestTypedValuesAreNeverDurable` restarts the built host and searches its home. |
| 56.6 | DH-D-XINSPECT-4 | 220e27cd436c8e1596f3d82c99f400e4a613380e | `internal/x/timeline`: `timeline/tree` records, `Service.View/Edit/Export/Import`, five agent tools; bundle `x.timeline`; `internal/x/timeline/ui`: strip, session-panel section, owner-only `timeline.*` routes, and a transcript card per written tree with the progress it recorded. A root agent's `todo_write` is hidden and refused while the tree is on. |
| 56.7 | DH-D-XINSPECT-5 | 220e27cd436c8e1596f3d82c99f400e4a613380e | `internal/x/timeline/report`: off by default; the request is flushed before the model call and settled by one attempt; no report while no turn is open: the request is logged only at a head where a turn is open, and one whose turn ends before the provider is called settles `cancelled` unsent; the request logs where its reading ended (`to`) and the next window starts there; usage is billed in `tokenUsage`. The switch is a Live settings card. |
| 56.8 | DH-D-XINSPECT-6 | d93b30fb6cdba2e6a536ff814dda46aaa28a0a70 | Built in Stage 9.4: `x.recall.tools` in `src/harness/internal/x/recall`, bundle `x.session-recall`, off by default; DH-T-XINSPECT-11 is that package's tests and, for the keyless replay, `TestReleaseRecallInKeylessReplay` in `internal/boot/builtin`. `DH-E-XINSPECT-3` is authored, not run |
| 56.9 | DH-D-XINSPECT-7 | 1a7f390304914add3d52bbbe0e95784af6a29b30 | Built in Stages 9.5 and 9.7: `x.chatimport` in `src/harness/internal/x/chatimport` (converter, importer, upload form, staging file), bundle `x.chat-import`, off by default, and `dsh import chat` in every build. DH-T-XINSPECT-12 to DH-T-XINSPECT-14 are that package's tests, with two built hosts on one home (`TestTwoHostsImportOnOneHome`) and a host killed during an import of 500 conversations (`TestKilledImportIsCompletedByTheNext`); `TestImportChat` in `internal/cli` is the command and `TestLaneChatImportForm` in `internal/testkit/web` the form in a browser. `DH-E-XINSPECT-4` is authored, not run. Stage 9.7 also re-recorded `internal/x/sessionshare/testdata/viewer_access.golden` for a route it did not add: `trajectory.overview` came with #1077 without its two lines (`other:403`, `shared:403`), so `TestViewerAccessOverEveryRegisteredRoute` failed on `main` too |
| 56.10 | -- |  | Not ticked: authored in Stage 9.6 and rehearsed once, at bbc4b73a, where it was dropped because nobody provided an export; see the Evidence record below. `DH-E-XINSPECT-4` and guarded batch 56.10 (`tools/harness-gate/guarded/dhs56.go`, WSL only). It follows P-284 (6): the first import through the form, the second through the command, the host killed during a form import on a home of its own. |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XINSPECT-4 | 56.10 | Linux (WSL) | guarded | scratch homes, pinned Chrome and the signed-in Claude Code route | bbc4b73 | dropped (environment unavailable: vendor-chat-export) | [preflight record](runs/DH-S-56-guarded-wsl-bbc4b73.txt#preflight) |  | none |
| DH-E-XINSPECT-1 | 58.15 | -- | later |  |  | pending |  |  |  |
| DH-E-XINSPECT-2 | 58.15 | -- | later |  |  | pending |  |  |  |
| DH-E-XINSPECT-3 | 58.15 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 56.1 | Every credential is masked in the HTTP capture | `testdata/masked_capture.golden` read after `-update`: the `Authorization`, `Cookie` and `X-Api-Key` headers and the `api_key` and `token` query parameters each hold `***`, and no `cred-` string remains. JSON, form, multipart and XML bodies and the addresses in headers are checked as stored by `TestStoredBodyIsMaskedInItsFormat` and `TestStoredAddressHeaderIsMaskedByParameter`. Test data on loopback only. A built host's own keyed request is checked by `TestInspectListsAKeyedLoopbackModelRequest`, and in a real browser by DH-E-XINSPECT-1 at 58.15, both against a server of the test (P-283); no request to a vendor's endpoint has been looked at. | Engineer agent, Stage 9.1 | 7225a583f2fd4aaa6003de9a13e2e3b1166f2340 | golden review |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

The 56.10 rehearsal of 2027-01-01 (Pacific), run by Stage 9.6's agent (P-284). All of it is in one
runner file, [runs/DH-S-56-guarded-wsl-bbc4b73.txt](runs/DH-S-56-guarded-wsl-bbc4b73.txt).
No scenario ran: nobody had provided a real vendor chat export.

### Source and build identity

Commit `bbc4b73ab3d5ad4016d895d28b76ff4190e6b150`, in a clean checkout of its own; go1.27.5
linux/amd64; `dsh` (tag `testhook`) SHA-256
`bb822553195b8f6a15b9ed259600199aa4872c53ace4d303cd52491dee37f37f`. The scenario and its batch's
checks were changed after this commit (the kill's trigger, the session list before the restart, the
conversations matched by session id, the row of a failed model route; then how the preflight reads
an export, round by round and with the plan's image count, and how steps (3) and (4) recognise a
short reply or question). The outcome rests on the unset input alone, which those changes do not
touch; a run with an export needs a new record.

### Environment and fixture

Ubuntu 24.04.5 on WSL2, kernel 6.18.64.2. No import home was made, and no model route, browser or
archive was used. No vendor key was used (D-M5-3).

### Exact tests and commands

```
harness-gate guarded --root ../.. --story harness:DSH-M5 --batch 56.10 --lane wsl --evidence <file>
```

Exit code 0; gates entry, require, inputs, build, preflight and scenarios passed.
`DSH_REQUIRE_SCENARIOS=` is empty: the plan held nothing to start.

| Preflight | Outcome |
| --- | --- |
| `service:vendor-chat-export` | `DSH_VENDOR_CHAT_EXPORT` is unset, nobody provided it, so DH-E-XINSPECT-4 started nothing; the `preflight:` lines of the runner file are its preflight record |
| `service:model-route-claude-code` | not checked: no planned scenario needed it |
| `service:chromium` | not checked: the scenario checks it, and did not start |

### Run identifiers

SHA-256 of the output, as the runner wrote it on the file's last line:
`903549ae6d4636fe005cdffbc2b439c18189d27f160ca2c22f9943fd3a80b16b`. Started 2027-01-02T06:43:58Z, ended
06:44:06Z.

### Results

- DH-E-XINSPECT-4 `TestVendorChatExportIsImportedTwice`: dropped (environment unavailable: vendor-chat-export).

### Cleanup evidence

There is no import home and no session list to show. After the run the runner's scratch directory was
gone (checked by hand). The runner's secret scan of the file passed.

### Open items

The six steps of P-284 (6) have no run on a real export. That run needs a person's own export from
the vendor's chat website, with an image, a web search and a regenerated reply in three different
conversations, and the signed-in Claude Code route on the WSL lane.

- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.
- The counted batch 56.10 was not run, because DH-S-48 is open: [DH-S-58.md, Entry refusals (P-285), Stage 11.1](DH-S-58.md#stage-111).

## ClosureRecord
