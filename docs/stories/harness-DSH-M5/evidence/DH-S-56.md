# DH-S-56 evidence

Closure status: open

Evidence record of [impl.md DH-S-56](../../../harness/impl.md#dh-s-56), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2; steps 56.1 and 56.2 are built by implementation-plan Stage 9.1, and steps 56.3 to 56.5 by Stage 9.2; no scenario has run, and nothing below is a record of a scenario run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 56.1 | DH-D-XINSPECT-1 |  | `x/inspect` (`Snapshot`, `Recorder`, owner-only `/debug` routes), the observer seam in `util/egress`, and the default-off bundle `x.inspect.yml`. The log and statistics pages are step 56.3. |
| 56.2 | DH-D-XINSPECT-2 |  | `x/inspect/profile`: seven kinds, local host only, 60 s maximum, its own switch, `enabled` on `x.inspect:profile`, off by default. |
| 56.3 | DH-D-XINSPECT-3 |  | `x/inspect` (`log.go`): owner-only `session.log` and `session.log.event`, every event once and in order, page by page, filtered by type and class. `internal/x/stats`: the `stepStats` projection and the owner-only `session.stats` page; its rows are the fold's checkpointed state, so there is no new table and no migration. Golden `testdata/step_stats.golden`. Step (5) of `DH-E-XINSPECT-1` is authored, not run. |
| 56.4 | DH-D-UIWORK-2 |  | `ui/work/trajectory/overview.go`: `trajectory.overview`, an inline SVG strip with links for zoom and pan, with the totals inside the fragment. Golden `testdata/trajectory.golden`. |
| 56.5 | DH-D-UIWORK-3 |  | `ui/work/trajectory/values`: memory only, bounded by count and bytes, `live`, `evicted`, `too-large` or `not-live`, shown masked. `TestTypedValuesAreNeverDurable` restarts the built host and searches its home. |
| 56.6 | DH-D-XINSPECT-4 |  | `internal/x/timeline`: `timeline/tree` records, `Service.View/Edit/Export/Import`, five agent tools; bundle `x.timeline`; `internal/x/timeline/ui`: strip, session-panel section, owner-only `timeline.*` routes, and a transcript card per written tree with the progress it recorded. A root agent's `todo_write` is hidden and refused while the tree is on. |
| 56.7 | DH-D-XINSPECT-5 |  | `internal/x/timeline/report`: off by default; the request is flushed before the model call and settled by one attempt; no report while no turn is open: the request is logged only at a head where a turn is open, and one whose turn ends before the provider is called settles `cancelled` unsent; the request logs where its reading ended (`to`) and the next window starts there; usage is billed in `tokenUsage`. The switch is a Live settings card. |
| 56.8 | DH-D-XINSPECT-6 |  | Built in Stage 9.4: `x.recall.tools` in `src/harness/internal/x/recall`, bundle `x.session-recall`, off by default; DH-T-XINSPECT-11 is that package's tests and, for the keyless replay, `TestReleaseRecallInKeylessReplay` in `internal/boot/builtin`. `DH-E-XINSPECT-3` is authored, not run |
| 56.9 | DH-D-XINSPECT-7 |  | Built in Stages 9.5 and 9.7: `x.chatimport` in `src/harness/internal/x/chatimport` (converter, importer, upload form, staging file), bundle `x.chat-import`, off by default, and `dsh import chat` in every build. DH-T-XINSPECT-12 to DH-T-XINSPECT-14 are that package's tests, with two built hosts on one home (`TestTwoHostsImportOnOneHome`) and a host killed during an import of 500 conversations (`TestKilledImportIsCompletedByTheNext`); `TestImportChat` in `internal/cli` is the command and `TestLaneChatImportForm` in `internal/testkit/web` the form in a browser. `DH-E-XINSPECT-4` is authored, not run. Stage 9.7 also re-recorded `internal/x/sessionshare/testdata/viewer_access.golden` for a route it did not add: `trajectory.overview` came with #1077 without its two lines (`other:403`, `shared:403`), so `TestViewerAccessOverEveryRegisteredRoute` failed on `main` too |
| 56.10 | -- |  | Authored in Stage 9.6, not run: `DH-E-XINSPECT-4` and guarded batch 56.10 (`tools/harness-gate/guarded/dhs56.go`, WSL only). Being changed to the contract of P-284 (6): the first import through the form, the second through the command, the host killed during a form import. |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XINSPECT-4 | 56.10 | -- | guarded |  |  | pending |  |  |  |
| DH-E-XINSPECT-1 | 58.15 | -- | later |  |  | pending |  |  |  |
| DH-E-XINSPECT-2 | 58.15 | -- | later |  |  | pending |  |  |  |
| DH-E-XINSPECT-3 | 58.15 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 56.1 | Every credential is masked in the HTTP capture | `testdata/masked_capture.golden` read after `-update`: the `Authorization`, `Cookie` and `X-Api-Key` headers and the `api_key` and `token` query parameters each hold `***`, and no `cred-` string remains. JSON, form, multipart and XML bodies and the addresses in headers are checked as stored by `TestStoredBodyIsMaskedInItsFormat` and `TestStoredAddressHeaderIsMaskedByParameter`. Test data on loopback only. A built host's own keyed request is checked by `TestInspectListsAKeyedLoopbackModelRequest`, and in a real browser by DH-E-XINSPECT-1 at 58.15, both against a server of the test (P-283); no request to a vendor's endpoint has been looked at. | Engineer agent, Stage 9.1 |  | golden review |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
