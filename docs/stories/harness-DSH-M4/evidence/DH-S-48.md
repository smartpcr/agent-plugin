# DH-S-48 evidence

Closure status: open

Evidence record of impl.md DH-S-48 for story `harness:DSH-M4`. It covers implementation-plan Stage 10.1 (release candidate acceptance preflight). Stages 10.2 to 10.5 add their scenario rows to this record later.

**Kind.** Acceptance, P0. Entry: DH-S-40 to DH-S-47 built (the guarded rows of 42.8, 43.9 and 46.7 passed), DH-S-39 closed, and for a scored run DH-S-22 closed (step 22.12 done; D-1, M4-C-1). The `closure` entry table (`M4StageEntries["DH-S-48"]`) now requires each of DH-S-40..DH-S-47 built: impl.md links DH-S-46 and DH-S-47, and DH-S-48 pairs with the build stages DH-S-40..DH-S-46 whose browser scenarios it runs. **The entry is not met today** (below): no DH-S-48 scenario may start, and none is recorded.

## Entry confirmation

`harness-gate entry --story harness:DSH-M4 --stage DH-S-48 --scored --root .` at 78cb9770 exited 1 with 10 blockers:

```text
harness-gate entry: harness:DSH-M4: scored run of DH-S-48 refused (impl.md DH-S-48 "Entry"; M4-C-1); no run may start, 10 blockers:
  - DH-S-48: entry needs DH-S-40 built; it is not
  - DH-S-48: entry needs DH-S-41 built; it is not
  - DH-S-48: entry needs DH-S-42 built; it is not (the guarded rows of step 42.8 have not passed)
  - DH-S-48: entry needs DH-S-43 built; it is not (the guarded rows of step 43.9 have not passed)
  - DH-S-48: entry needs DH-S-44 built; it is not
  - DH-S-48: entry needs DH-S-45 built; it is not
  - DH-S-48: entry needs DH-S-46 built; it is not (the guarded rows of step 46.7 have not passed)
  - DH-S-48: entry needs DH-S-47 built; it is not
  - DH-S-48: entry needs DH-S-39 closed; it is not
  - DH-S-48: a scored run is refused while DH-S-22 has no closed ClosureRecord (open: step 22.1 (...) ... step 22.12 (DH-E-UIKIT-5 [firefox], DH-E-UIKIT-5 [safari], ...)) (D-1, M4-C-1, M4-I-1)
```

(The DH-S-22 line is shortened here; it lists every open step 22.1 to 22.12 and their rows.)

## Preflights

`harness-gate rc-preflight --lane wsl|win` runs `acceptance.S48Preflights` on the machine of its lane, then installs the candidate (next section). A failed preflight records `fail (preflight: <service>)`, never a skip. The Safari and macOS rows are pre-filled and never probed (D-2, M4-C-3).

| Service | Lanes | Machine | Preflight |
| --- | --- | --- | --- |
| linux-wsl | wsl | WSL2 Ubuntu (E2) | probed |
| windows-host | win | provided Windows host (E1) | probed |
| chromium | wsl, win | Chrome for Testing pinned by `DSH_BROWSER` (E5) | probed |
| firefox | wsl, win | Firefox pinned by `DSH_FIREFOX` (E5); `--version` must print `Mozilla Firefox <version>` | probed |
| clean-vm | win | clean Windows VM reached by `DSH_CLEAN_VM_WIN` (E7): Windows, no go on its PATH, no `ZONEINFO` | probed |
| safari | - | Safari on macOS | not run (macos-return-stage) |
| macos-host | - | clean macOS host | not run (macos-return-stage) |

Results at 78cb9770 plus this stage's working tree (a dry run of the bootstrap: the entry is unmet, so these rows admit no scenario):

| Service | Lane | Environment | Result |
| --- | --- | --- | --- |
| windows-host | win | dev workstation, Windows NT 10.0.28000 | pass |
| chromium | win | dev workstation | fail (preflight: chromium): `DSH_BROWSER` is unset and no Chrome is on PATH |
| firefox | win | dev workstation | fail (preflight: firefox): `DSH_FIREFOX` is not set |
| clean-vm | win | dev workstation | fail (preflight: clean-vm): `DSH_CLEAN_VM_WIN` is not set |
| linux-wsl | wsl | Ubuntu under WSL on the dev workstation | pass |
| chromium | wsl | Ubuntu under WSL | fail (preflight: chromium): `DSH_BROWSER` is unset and no Chrome is on PATH |
| firefox | wsl | Ubuntu under WSL | fail (preflight: firefox): `DSH_FIREFOX` is not set |
| safari | - | | not run (macos-return-stage) |
| macos-host | - | | not run (macos-return-stage) |

## Release candidate

Each machine installs the candidate of the 46.4 release: `gh release download "$DSH_RELEASE_TAG" --pattern dsh_checksums.txt --pattern dsh_<version>_<goos>_<goarch>.<tar.gz|zip>`, then `harness-gate rc-preflight --lane <lane> --version <version> --archive <archive> --checksums dsh_checksums.txt`. `publish.InstallCandidate` extracts `dsh` only when the archive's SHA-256 equals its `dsh_checksums.txt` line, and the installed `dsh --version` must print `dsh <version> (`.

| Machine | Lane | Tag | Archive | SHA-256 | Version | Result |
| --- | --- | --- | --- | --- | --- | --- |
| dev workstation | win | | | | | fail (preflight: release-candidate): no 46.4 release exists |
| Ubuntu under WSL | wsl | | | | | fail (preflight: release-candidate): no 46.4 release exists |
| clean Windows VM | win | | | | | not run (no `DSH_CLEAN_VM_WIN` machine provisioned) |
| macOS | - | | | | | not run (macos-return-stage) |

`gh release list` shows only `v0.1.4` and `v0.1.3` (cordis-sample and NuGet assets, no `dsh_checksums.txt`): step 46.4 is not ticked in DH-S-46.md and its live release is parked for the operator (answer `live-release-steps`).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 48.1 | Entry confirmation (Stage 10.1) | not ticked | The check is written and refuses today (above); `TestDHS48EntryRefusesUnbuiltStage`, `TestDHS48EntryNeedsEachOfDHS40To47`, `TestDHS48Entry` (`tools/harness-gate/closure`). |
| 48.2 | Preflights (Stage 10.1) | not ticked | `acceptance.S48Preflights`, `S48Probe`, `RunS48Preflights`; `TestS48MacOSRowsPrefilled`, `TestRunS48Preflights`, `TestS48FirefoxProbe`, `TestS48CleanWindowsVMProbe`. Waits for `DSH_BROWSER`, `DSH_FIREFOX` and the clean Windows VM on the provided machines. |
| 48.3 | Candidate installed on each machine (Stage 10.1) | not ticked | `publish.InstallCandidate`, `harness-gate rc-preflight`; `TestInstallCandidateChecksumMatches`, `TestInstallCandidateRefuses` (`tools/harness-gate/publish`), `TestRCPreflight` (`tools/harness-gate`). Waits for the 46.4 release. |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Entry refuses an unbuilt stage | in-process | local | required | dev workstation | 78cb9770 + working tree | passed | `TestDHS48EntryRefusesUnbuiltStage` |
| Candidate checksum matches | Windows | acceptance | required | provided Windows host | | not run (no 46.4 release: `DSH_RELEASE_TAG` has no candidate) | the logic is covered with fixture archives by `TestInstallCandidateChecksumMatches` (linux/amd64 tar.gz, windows/amd64 zip) |
| Candidate checksum matches | Linux (WSL) | acceptance | required | `service:linux-wsl` | | not run (no 46.4 release) | |

## Owner defaults (M4-C-10)

DH-S-48 has no impl.md sec. 9.1 default (README, "Owner defaults to answer before a stage starts").

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 48.3 | `gh release list` for a dsh candidate | only `v0.1.4` and `v0.1.3`, neither with `dsh_checksums.txt` | engineer, Stage 10.1 iteration 1 | 78cb9770 | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-release-candidate-acceptance-preflight` at 78cb9770 plus the Stage 10.1 working tree (unmerged). `harness-gate` built with Go 1.27.4 (`go -C tools/harness-gate build`; the WSL copy cross-compiled with `GOOS=linux CGO_ENABLED=0`). No dsh candidate exists, so no candidate build identity is recorded.

### Environment and fixture
Windows NT 10.0.28000 (dev workstation, go1.27.4 windows/amd64) and Ubuntu under WSL on it. No browser is pinned (`DSH_BROWSER`, `DSH_FIREFOX` unset), no clean Windows VM is provisioned (`DSH_CLEAN_VM_WIN` unset). The unit tests use in-process entry states and fixture archives in temporary directories.

### Exact tests and commands
- `GOWORK=off go -C tools/harness-gate test ./closure/ ./acceptance/ ./publish/ .`
- `harness-gate entry --story harness:DSH-M4 --stage DH-S-48 --scored --root .` (exit 1, above)
- `harness-gate rc-preflight --lane win` (exit 1) and, under WSL, `harness-gate rc-preflight --lane wsl` (exit 1)

`DSH_REQUIRE_SCENARIOS` is not set: no scenario runs before the entry is met.

### Run identifiers
Local runs only; no CI run, session or provider request. Credential kind: `none` (no model is called by the entry check, the preflights or the install).

### Results
Entry refused (10 blockers). Preflights: `windows-host` and `linux-wsl` pass; `chromium`, `firefox` and `clean-vm` fail as listed; Safari and macOS `not run (macos-return-stage)`. Candidate: `fail (preflight: release-candidate)` on both lanes. Unit tests pass.

### Manual checks
One row in the Manual checks register above (`gh release list`).

### Cleanup evidence
`rc-preflight` without a candidate writes nothing. The temporary `harness-gate` binaries (`%TEMP%\hg48.exe`, `/tmp/hg48` under WSL) were removed after the runs.

### Open items
- 48.1: waits for DH-S-40..DH-S-47 built (with the guarded rows of 42.8, 43.9, 46.7), DH-S-39 closed and DH-S-22 closed (22.12).
- 48.2: waits for `DSH_BROWSER`, `DSH_FIREFOX` and `DSH_CLEAN_VM_WIN` on the provided machines.
- 48.3: waits for the 46.4 release (parked, `live-release-steps`); then each machine records its tag, archive, SHA-256 and version above.
