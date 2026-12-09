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
| 49.7 | DH-D-STORAGE-10 |  | Branch commits (Stage 2.2, unmerged): 357c4dfc (forge iter 3); request path forge iter 4; read-back retry forge iter 5. `storage/attachments/quarantine`: `Resolve`, `Quarantine`, `Recover`, `Sweep`, `attachment/quarantined` (rewrite to placeholder) and `attachment/recovered`; DH-T-STORAGE-22; `storage.attachments` raises `llm/attachment-unreadable` when a request image cannot be copied and its `agent.AttemptFailed` listener quarantines and retries once per step, also when the reread succeeds and nothing is quarantined (`TestReleaseDeletedAttachmentIsQuarantined`, `TestAttachmentRepairRetriesAReadThatRecovers`) |
| 49.8 | DH-D-SANDBOX-10 |  |  |
| 49.9 | DH-D-CONTEXT-11 |  |  |
| 49.10 | DH-D-CONTEXT-12 |  | Branch commit (Stage 2.2, unmerged): 945a611c (forge iter 2). `sessionref.BodyMatches` feeding `@` completions below title matches; DH-T-CONTEXT-26 |
| 49.11 | DH-D-CONNECT-10 |  |  |
| 49.12 | DH-D-CONNECT-11 |  |  |
| 49.13 | DH-D-MEDIA-7 |  |  |
| 49.14 | DH-D-SDK-11 |  |  |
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

Lane runs (implementation-plan P-1, P-33) of Stage 2.2's code commit `e4485580`. The records are committed unchanged under `docs/stories/harness-DSH-M1/evidence/runs/`:

- `win-e448558-20261209T0139Z.txt` and `win-e448558-20261209T0233Z.txt`: interrupted (the lane host's session ended; no `exit:` or `sha256:` line).
- `wsl-e448558-20261209T0237Z.txt`: interrupted (no `exit:` or `sha256:` line; its `-rehearse` record was never written). The record of an earlier WSL run of the same commit was lost when its clone was recreated.
- `win-e448558-20261209T0948Z.txt`: complete, `tree: clean`, `exit: 1` (line 742), `sha256: 2370de0764a28d9c862cfe9dde777968532bf117e7a792e8717506e2f6977d5a`.
- `wsl-e448558-20261209T0948Z.txt`: complete, `tree: clean`, `exit: 1` (line 570), `sha256: f4724507ce1b4858e81f09fc7b2250c45726046e83c12d80b9e91088c82fc7db`; `wsl-e448558-20261209T0948Z-rehearse.txt`: `exit: 0`.

### Results

- **WSL, `exit: 1`: lane environment, not code.** After the WSL VM restarted, user 1000 had no login session, so `XDG_RUNTIME_DIR=/run/user/1000` named a directory that did not exist. `internal/tools/endpoint` (`endpoint.go`) places its socket under `XDG_RUNTIME_DIR` and fails `stat /run/user/1000`. Seven packages failed through it: `boot/builtin`, `delegate/subagent`, `delegate/workflow/tools`, `program`, `tools/endpoint`, `ui/product`, `world/shellexec/tools`. `boot/builtin` is in this stage's diff, so the run is not eligible under P-33 (2), and `e4485580` cannot be the final evidence commit. Fix: lingering is enabled for the lane user (`loginctl enable-linger dsh`), so `/run/user/1000` exists after every VM restart. With that, the seven packages pass in the same clone with `GOWORK=off go test -race`.
- **Windows, `exit: 1`: failures outside this stage's diff.** Gate `test` only; gofmt, vet, staticcheck and modules passed. The failing packages are `internal/cli` (`TestHeadlessJSONWritesExportLines` hit the 10m test timeout), `internal/session/transcript` (`TestWriteTranscriptSurfaceMemoryIsBounded` hit the 10m test timeout) and `internal/ui/preview` (`TestALightPreviewRedrawsWhenItsFileChanges`, `TestSwitchingPreviewsFollowsOnlyTheShownFile`). None of these three package directories holds a file of `git diff --name-only $(git merge-base origin/main e4485580) e4485580`; `internal/cli/output`, which the stage does change, is a separate package. The two timeouts ran while about 30 gate and test processes of other workstreams shared the 32-core lane host. The `ui/preview` test is the one P-33 already records as failing outside every M5 diff.
- **Stage record shape.** `TestCommittedM5SkeletonRecords` (`tools/harness-gate/closure`) failed because the Steps rows of 49.5, 49.6, 49.7 and 49.10 carried branch commits in the Commit column. The Commit column takes the merge commit; the branch commits now sit in Notes.

### Open items

- **Lanes not yet green on the final evidence commit (P-1).** The final evidence commit is the one holding this record. Both lanes run once on it, detached, in fresh checkouts.
- **External dependencies of the Windows lane.** No stage owns these tests and M5 does not change them (P-33). A run that fails only in `internal/cli`, `internal/session/transcript` or `internal/ui/preview` is eligible under P-33 (2), and the Windows lane alone is run again on the same commit, at most twice. Such a run still needs a lane host free of other workstreams' gate runs, so that the 10m package timeouts are not reached. A third failure of the same test on one commit makes it this stage's to fix under P-33.

## ClosureRecord
