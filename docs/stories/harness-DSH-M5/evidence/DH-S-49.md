# DH-S-49 evidence

Closure status: open

Evidence record of [impl.md DH-S-49](../../../harness/impl.md#dh-s-49), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 49.1 | DH-D-CORDIS-6 |  |  |
| 49.2 | DH-D-CORDIS-11 |  |  |
| 49.3 | DH-D-LOADER-9 |  |  |
| 49.4 | DH-D-LOADER-14 |  |  |
| 49.5 | DH-D-FS-8 |  | Branch commits (Stage 2.2, unmerged; the Commit column takes the merge commit): 9529203c (forge iter 1), viewDir fix 945a611c. `str_replace_editor`, default off; DH-T-FS editor tests in `world/fs/tools/editor_test.go` |
| 49.6 | DH-D-CONTEXT-10 |  | Branch commits (Stage 2.2, unmerged): 945a611c (forge iter 2); boot item and fixes forge iter 4. `context/compact/recall`: `history_read`, `history_search`; DH-T-CONTEXT-24; mounted by the `compact.recall` preset child (optional.yml row), exercised through a release `dsh` in `TestReleaseRecallToolsMountInThePreset` |
| 49.7 | DH-D-STORAGE-10 |  | Branch commits (Stage 2.2, unmerged): 357c4dfc (forge iter 3); request path forge iter 4; read-back retry forge iter 5. `storage/attachments/quarantine`: `Resolve`, `Quarantine`, `Recover`, `Sweep`, `attachment/quarantined` (rewrite to placeholder) and `attachment/recovered`; DH-T-STORAGE-22; `storage.attachments` raises `llm/attachment-unreadable` when a request image cannot be copied and its `agent.AttemptFailed` listener quarantines and retries once per step, also when the reread succeeds and nothing is quarantined (`TestReleaseDeletedAttachmentIsQuarantined`, `TestAttachmentRepairRetriesAReadThatRecovers`). Forge iter 12: `blob.Store.Stat` sizes a message's reference and keeps absence apart from a failed metadata read (`attachment/read-failed`, retried once) in `OpenRef` and `CopyRequestImages` (`TestStatTellsAbsenceFromAFailedRead`, `TestFailedMetadataReadIsRetriedNotQuarantined`) |
| 49.8 | DH-D-SANDBOX-10 |  |  |
| 49.9 | DH-D-CONTEXT-11 |  |  |
| 49.10 | DH-D-CONTEXT-12 |  | Branch commit (Stage 2.2, unmerged): 945a611c (forge iter 2). `sessionref.BodyMatches` feeding `@` completions below title matches; DH-T-CONTEXT-26. Forge iter 11: it follows the search's pages, so sessions the caller skips never hide a later eligible match (`TestBodyMatchesFollowPagesPastSkippedSessions`) |
| 49.11 | DH-D-CONNECT-10 |  |  |
| 49.12 | DH-D-CONNECT-11 |  | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. |
| 49.13 | DH-D-MEDIA-7 |  | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. |
| 49.14 | DH-D-SDK-11 |  | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. |
| 49.15 | DH-D-EXT-9 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-CONTEXT-6 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-CONNECT-8 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-MEDIA-6 | 58.19 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 49.7 | Delete an attachment file under a scratch home; the session continues with a placeholder | Seen, Windows: `dsh.exe` built from the tree with `go build ./cmd/dsh`, scratch home `%TEMP%\dsh-quarantine-manual\home`, keyless `llm.replay` layer adding `storage.attachments`. Run 1: `dsh --home ... --layer r1\layer.yml headless --json --attach photo.png "describe the photo"` exited 0, session `ses_6bc2226dd136d8d51d30359062b9d20e`. The one object `blobs\v1\file\6b\6b7fa434f92a…` was then deleted by hand (`Remove-Item`). Run 2: `dsh ... headless --json --session ses_6bc2… "what was in it?"` exited 0 with `run/result` `completed`; its log shows `assistant/attempt` failed `llm/attachment-unreadable` (seq 19), then one `attachment/quarantined` (seq 20, class `not-found`, name `photo.png`); the one request the model saw (`r2\requests\000.json`) carried `[image unavailable: photo.png (file:6b7fa434f92a), not-found; the stored image could not be read and was set aside]` in the image's place | engineer agent at a PowerShell prompt running the `dsh` binary (not a person at a terminal) | forge iter 4 commit (built from 357c4dfc plus this iteration's changes) | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

Only the lane fields are filled while the stage is open; the other fields are written at closure.

### Run identifiers

No lane has passed on this stage's code. No passing Windows and WSL pair exists, and no record below is closure evidence. Records are committed unchanged under `docs/stories/harness-DSH-M1/evidence/runs/`. The latest runs come first.

Commit `b9cc089b` (latest runs; superseded, see Open items):

- `win-b9cc089-20261209T1127Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 437), `sha256: def69d913aa2571a1234883c6d1653d5f850cafe021f7dd2a33eb5fc7090f666`. Failed in gate `test`: `TestUnconfirmedCleanupBlocksReplacement` (`internal/connect/mcp/fleet`, line 102), `TestConnectionsBounded` (`internal/tools/endpoint`, line 298) and `TestFenceHoldsThroughASwappedLink` (`internal/world/fs/local`, line 395).
- `win-b9cc089-20261209T1145Z.txt`: incomplete. It stops during gate `vet` with no `exit:` or `sha256:` line (the lane host's session ended).
- `wsl-b9cc089-20261209T1127Z.txt`: incomplete. It ends at lines 381-383, after the `internal/host/sharing` coverage test binary failed, with no `exit:` or `sha256:` line and no `-rehearse` record (the WSL VM was terminated).

Commit `e4485580` (earlier runs; superseded):

- `win-e448558-20261209T0139Z.txt` and `win-e448558-20261209T0233Z.txt`: incomplete (no `exit:` or `sha256:` line).
- `wsl-e448558-20261209T0237Z.txt`: incomplete (no `exit:` or `sha256:` line; no `-rehearse` record).
- `win-e448558-20261209T0948Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 742).
- `wsl-e448558-20261209T0948Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 570); `wsl-e448558-20261209T0948Z-rehearse.txt`: `exit: 0`.

### Results

- **Every complete run failed** (`exit: 1`), and every other run is incomplete. A nonzero or incomplete run does not close the stage.
- `e4485580` WSL: `XDG_RUNTIME_DIR=/run/user/1000` named a directory that did not exist after a VM restart, so `internal/tools/endpoint` failed `stat /run/user/1000` in seven packages, among them `boot/builtin`, which this stage changes. The lane user now lingers (`loginctl enable-linger dsh`), and `/run/user/1000` exists after a restart.
- `e4485580` Windows: `internal/cli` and `internal/session/transcript` hit the 10m package timeout, and `internal/ui/preview` failed.
- **Stage record shape.** `TestCommittedM5SkeletonRecords` (`tools/harness-gate/closure`) failed while the Steps rows carried branch commits in the Commit column. The Commit column takes the merge commit, so branch commits now sit in Notes.

### Open items

- **No final evidence commit yet.** Merge `8eae064f` brought `main` (`1419fde8`) into this branch and resolved the nine conflicting files (`docs/reference/{configuration,events,persisted-types,services}.md`, `src/go/cordis/subscribe_test.go`, `boot/catalog/testdata/catalog.golden`, `host/telemetry/report/report_test.go`, `session/store/allevents/allevents_test.go`, `allevents/testdata/persisted.golden`). Its `internal/cli/output/status.go` kept both sides' copies of the same five `report/*` codes and did not compile. `917ee90b` removes the duplicates, and `go build ./...` passes at the branch head `f7a17a91`. That head merges into `main` (`42a3f63e`) without conflict (`git merge-tree --write-tree --name-only origin/main HEAD` exits 0). Review fixes after the merge (`917ee90b`, `283f8b7d`, `f7a17a91` and this record's update) move the head, so no commit has been named the final evidence commit yet.
- **Remaining lane runs.** The rule is P-1, P-33 and P-38 of `docs/stories/harness-DSH-M5/implementation-plan.md`, which the merge brought onto this branch. When review fixes stop, the branch head is the final evidence commit. On it, `win.ps1` and `wsl.sh` each run once. Their three records (`win-<sha7>-<UTC>.txt`, `wsl-<sha7>-<UTC>.txt` and `wsl-<sha7>-<UTC>-rehearse.txt`), plus every file of any interrupted or eligible failed run, go unchanged into a records-only commit. No lane has run on `8eae064f` or on any later commit. Neither `b9cc089b` nor `e4485580` is the final evidence commit, and no further lane runs on either.
## ClosureRecord
