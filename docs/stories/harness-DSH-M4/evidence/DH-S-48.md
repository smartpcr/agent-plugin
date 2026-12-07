# DH-S-48 evidence

Closure status: open

Evidence record of impl.md DH-S-48 for story `harness:DSH-M4`. It covers implementation-plan Stage 10.1 (release candidate acceptance preflight), Stage 10.2 (the shell and page-policy rows of steps 48.1 to 48.5, with their Firefox checklist) and Stage 10.4 (the rows of steps 48.11 to 48.15, under "Stage 10.4 rows", merged from main in #570; none has run). Stages 10.3 (steps 48.6 to 48.10) and 10.5 (closure) add theirs to this record later.

**Kind.** Acceptance, P0. Entry: DH-S-40 to DH-S-47 built (the guarded rows of 42.8, 43.9 and 46.7 passed), DH-S-39 closed, and for a scored run DH-S-22 closed (step 22.12 done; D-1, M4-C-1). The `closure` entry table (`M4StageEntries["DH-S-48"]`) now requires each of DH-S-40..DH-S-47 built: impl.md links DH-S-46 and DH-S-47, and DH-S-48 pairs with the build stages DH-S-40..DH-S-46 whose browser scenarios it runs. **The entry is not met today** (below): no DH-S-48 scenario may start, and none is recorded.

## Entry confirmation

`harness-gate entry --story harness:DSH-M4 --stage DH-S-48 --scored --root .` at 9cc274ff exited 1 with 10 blockers (the same 10 as at 78cb9770):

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

Results of `harness-gate rc-preflight --lane win|wsl` at 9cc274ff (a dry run of the bootstrap: the entry is unmet, so these rows admit no scenario):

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

The clean Windows VM (E7, the JOBS-6 and UTIL-3 no-tzdata machine) has no Go, no browsers and no `harness-gate`, so it is not a lane of its own: the win lane installs on it from the Windows host. Run on the Windows host, with `DSH_CLEAN_VM_WIN` naming the VM's OpenSSH alias, `harness-gate rc-preflight --lane win --version <version> --archive dsh_<version>_windows_amd64.zip --checksums dsh_checksums.txt` installs and checks the candidate locally, then, when the `clean-vm` preflight passed, installs that same verified `dsh.exe` on the VM (`installRCOnCleanVM`):

1. `ssh -o BatchMode=yes -o ConnectTimeout=10 <alias> cmd /c mkdir dsh-rc-<version>` (in the VM user's home; an existing directory from an earlier run is reused).
2. `scp -o BatchMode=yes -o ConnectTimeout=10 <local dsh.exe> <alias>:dsh-rc-<version>/dsh.exe`.
3. `ssh <alias> cmd /c certutil -hashfile dsh-rc-<version>\dsh.exe SHA256` must print the SHA-256 of the local `dsh.exe` (so the VM runs the file verified against `dsh_checksums.txt`).
4. `ssh <alias> cmd /c dsh-rc-<version>\dsh.exe --version` must print `dsh <version> (`; the file is run by its path, never a `dsh.exe` on the VM's PATH.

It prints `release-candidate | clean-vm | pass: <archive> sha256=<archive SHA-256> version=<version> installed=<alias>:dsh-rc-<version>\dsh.exe exe-sha256=<dsh.exe SHA-256>`, the row's Archive, SHA-256 and Version below. A failed `clean-vm` preflight records `fail (preflight: clean-vm)` and the VM is not contacted; a failed copy, hash or version records `fail (preflight: release-candidate)` and the `dsh-rc-<version>` directory this run made is removed (`rmdir /s /q`). Each command over SSH has the runner's 30 s timeout.

| Machine | Lane | Tag | Archive | SHA-256 | Version | Result |
| --- | --- | --- | --- | --- | --- | --- |
| dev workstation | win | | | | | fail (preflight: release-candidate): no 46.4 release exists |
| Ubuntu under WSL | wsl | | | | | fail (preflight: release-candidate): no 46.4 release exists |
| clean Windows VM (from the Windows host, `rc-preflight --lane win`) | win | | | | | not run (no `DSH_CLEAN_VM_WIN` machine provisioned, no 46.4 release) |
| macOS | - | | | | | not run (macos-return-stage) |

`gh release list` shows only `v0.1.4` and `v0.1.3` (cordis-sample and NuGet assets, no `dsh_checksums.txt`): step 46.4 is not ticked in DH-S-46.md and its live release is parked for the operator (answer `live-release-steps`).

### Stage 9.6 candidate (zone data source)

The candidate the 10.1 install and the 48.1 (`DH-E-UTIL-3`) and 48.8 (`DH-E-JOBS-6`) rows use must be cut from the commit that lands implementation-plan Stage 9.6 or a later one: only such a build reports its zone data source (`zone data: <source>` under each live host in `dsh status`, `zoneData` in `dsh status --json`; 23.17, 30.1). A candidate cut earlier cannot pass those rows. It is cut through the 46.4 pipeline (`release.yml`, a `vX.Y.Z[-suffix]` tag pushed on the landed commit) and recorded here, then installed by `rc-preflight` as above. On the clean Windows VM (no Go, `ZONEINFO` unset), its host started on an empty home must print `zone data: embedded`.

| Tag | Commit | Archive | SHA-256 | `dsh --version` | Cut by | Result |
| --- | --- | --- | --- | --- | --- | --- |
| | | | | | | not cut: Stage 9.6 has not landed on main, and the 46.4 live release is parked for the operator (`live-release-steps`) |

| Test scenario | Proof | Environment | Commit | Result |
| --- | --- | --- | --- | --- |
| The new candidate reports embedded zone data | `service:clean-vm` | clean Windows VM, from the provided Windows host | | not run (no Stage 9.6 candidate, no `DSH_CLEAN_VM_WIN` VM) |

## Stage 10.1 bootstrap checklist

The pre-test bootstrap of implementation-plan Stage 10.1. These are not impl.md steps: impl.md's 48.1 to 48.15 are the scenario steps that Stages 10.2 to 10.5 tick in `## Steps`, and nothing here ticks one of them. Local test runs are recorded here, not in `## Scenarios`, which only takes DH-E rows from a provided machine.

| Bootstrap task | State | Code | Tests | Waits for |
| --- | --- | --- | --- | --- |
| Entry confirmation (DH-S-40..DH-S-47 built, guarded 42.8, 43.9, 46.7 passed, DH-S-39 closed, DH-S-22 closed for a scored run) | check written; refuses today (above) | `closure.M4StageEntries["DH-S-48"]`, `harness-gate entry` | `TestDHS48EntryRefusesUnbuiltStage`, `TestDHS48EntryNeedsEachOfDHS40To47`, `TestDHS48Entry` (`tools/harness-gate/closure`) | DH-S-40..DH-S-47 built, DH-S-39 closed, DH-S-22 closed (22.12) |
| Preflights (`chromium`, `firefox`, `windows-host`, `linux-wsl`, `clean-vm`; Safari and macOS pre-filled) | probes written; run on the dev workstation (above) | `acceptance.S48Preflights`, `S48Probe`, `RunS48Preflights` | `TestS48MacOSRowsPrefilled`, `TestRunS48Preflights`, `TestS48FirefoxProbe`, `TestS48CleanWindowsVMProbe` (`tools/harness-gate/acceptance`) | `DSH_BROWSER`, `DSH_FIREFOX`, `DSH_CLEAN_VM_WIN` on the provided machines |
| Candidate installed on each machine with its version and SHA-256 | install written (the clean Windows VM's over SSH from the win lane); no candidate to install | `publish.InstallCandidate`, `harness-gate rc-preflight`, `installRCOnCleanVM` | `TestInstallCandidateChecksumMatches`, `TestInstallCandidateRefuses` (`tools/harness-gate/publish`); `TestRCPreflight`, `TestRCPreflightRunsInstalledCandidate`, `TestRCPreflightTempDirCleanup`, `TestRCPreflightCleanVM` (`tools/harness-gate`) | the 46.4 release (parked, `live-release-steps`); `DSH_CLEAN_VM_WIN` |

### Bootstrap test results

The two test scenarios of Stage 10.1. Neither is a DH-E scenario row.

| Test scenario | Proof | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- |
| Entry refuses an unbuilt stage | in-process (fixture records) | dev workstation, go1.27.4 windows/amd64 | 9cc274ff | passed | `TestDHS48EntryRefusesUnbuiltStage` |
| Candidate checksum matches | `service:windows-host` | provided Windows host | | not run (no 46.4 release: `DSH_RELEASE_TAG` has no candidate) | the logic is covered with fixture archives by `TestInstallCandidateChecksumMatches` (linux/amd64 tar.gz, windows/amd64 zip) |
| Candidate checksum matches | `service:linux-wsl` | provided WSL2 machine | | not run (no 46.4 release) | |
| Candidate checksum matches | `service:clean-vm` | clean Windows VM, from the provided Windows host | | not run (no 46.4 release, no `DSH_CLEAN_VM_WIN` VM) | the scp, `certutil` hash, `--version` and cleanup logic is covered with a fake ssh and scp by `TestRCPreflightCleanVM` |

### Bootstrap checks

| Check | Seen | Operator | Commit |
| --- | --- | --- | --- |
| `gh release list` for a dsh candidate | only `v0.1.4` and `v0.1.3`, neither with `dsh_checksums.txt` | engineer, Stage 10.1 | 9cc274ff |

## Stage 10.4 rows (steps 48.11 to 48.15)

Implementation-plan Stage 10.4 runs these 16 scenarios (30 rows) with
`harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run $DSH_ACCEPTANCE_RUN`
(`acceptance.SelectS48`; `--step` keeps one step's rows and refuses a `--scenario` of another). The run is one evidence record of gates `entry` (the scored DH-S-48 entry above), `preflight` and `scenarios`, as for DH-S-32 and DH-S-39. Every row's preflight is its host, its credential's route (one tiny completion), `chromium` pinned by `DSH_BROWSER`, and `release-candidate`: `DSH_BIN` must be the installed candidate — its SHA-256 equal to the `exe-sha256` that `harness-gate rc-preflight` recorded in the `dsh-rc.manifest` beside it for the version of `DSH_RELEASE_TAG` (a tree build stamped with the same version has another digest and fails), and only then its `--version` printing `dsh <version> (`. The record keeps the candidate's `sha256=`, its archive and `archive-sha256=` (the `sha256=` of the rc-preflight install line, so the row traces to that install) and version line, the path and version of the Chrome for Testing that passed the `chromium` preflight (every DH-S-48 row is a Chromium row, so each record names its browser build) and, on 48.15, the reference runner's label (`DSH_REFERENCE_RUNNER`), CPU model and governor (the active power scheme on Windows), each taken from the check that passed that preflight (`S48Probe.CheckIdentify`), never from a second probe. A failed preflight, an unreadable identity included, records `fail (preflight: <service>)` and the row does not run.

| Step | Scenario | Lanes | Credential | Preflights beyond host, route, chromium and release-candidate | Scenario test |
| --- | --- | --- | --- | --- | --- |
| 48.11 | DH-E-UISIDE-2 | wsl, win | none | libreoffice (E4) | not authored yet |
| 48.11 | DH-E-UISIDE-5 | wsl, win | none | - | not authored yet |
| 48.11 | DH-E-API-4 | wsl, win | none | - | not authored yet |
| 48.12 | DH-E-UISIDE-3 | wsl, win | none | - | not authored yet |
| 48.12 | DH-E-API-3 | wsl, win | none | - | not authored yet |
| 48.12 | DH-E-EXEC-9 | wsl, win | none | - | not authored yet |
| 48.12 | DH-E-API-5 | wsl, win | none (no-model, authored DH-S-16) | - | `TestDisablingFeatureRemovesRoutes` (authored DH-S-16) |
| 48.13 | DH-E-UISET-6 | wsl, win | claude-session | - | not authored yet |
| 48.13 | DH-E-HOST-6 | wsl, win | none | - | not authored yet |
| 48.14 | DH-E-UIWORK-1 | wsl, win | claude-session | - | not authored yet |
| 48.14 | DH-E-UIWORK-3 | wsl, win | none | - | not authored yet |
| 48.14 | DH-E-UIWORK-4 | wsl, win | claude-session | - | not authored yet |
| 48.14 | DH-E-UIWORK-5 | wsl, win | claude-session | - | not authored yet |
| 48.14 | DH-E-FS-6 | wsl, win | claude-session | - | not authored yet |
| 48.15 | DH-E-WEBAPP-6 | win (reference runner) | claude-session | reference-runner | not authored yet |
| 48.15 | DH-E-UICONV-7 | win (reference runner) | none | reference-runner | not authored yet |

Checked against the code at e3da6b93, unchanged at the branch head 19b664c8: `acceptance.S48Scenarios` holds these 16 scenarios as 30 rows (14 wsl, 16 win) after the 9 Stage 10.2 scenarios (20 rows: 9 wsl, 11 win), 23 wsl and 27 win rows in all (`TestS48RowsMatchIndexImplAndPhase16`, `TestSelectS48AndServices`); of the 16, only DH-E-API-5 has a `//dsh:scenario` test (`api_feature_routes_scenario_test.go`); `S48Probe.CheckIdentify` is in `acceptance/dhs48rows.go` and `PreflightAt` in `acceptance/scenarios.go`.

The speed budgets of 48.15 run on the reference runner alone, the Windows lab machine labelled `DSH_REFERENCE_RUNNER`: a WSL2 guest has no CPU governor of its own, so a Linux half there could not record one. The label is trusted, not verified: the `reference-runner` preflight checks only that it is a one-line label, so any machine with it set passes, and the CPU model and governor are recorded for review, never compared with a committed descriptor. Binding the label to that identity (failing on a mismatch with the budget file's recorded CPU and governor) is open until the 48.15 scenarios and their per-runner budget file are authored; until then no 48.15 row can run, calibrate or be judged. A scenario not authored yet is refused by the `scenarios` gate's preflight (`PreflightAt`), never skipped. DH-E-API-5 requires DH-S-48 itself, and built-through reaches DH-S-48 only when Stage 10.5 closes the stage on these rows. So the runner, which runs only behind the entry gate, admits that requirement for a row indexed under DH-S-48 and names it in the record (`scenarios: DH-E-API-5 requires DH-S-48, the stage this run accepts: admitted (built through DH-S-<n>)`). It still checks every other requirement (DH-S-21 and DH-S-26 for API-5), and a run of any other stage admits nothing (`TestPreflightAtAdmitsOnlyTheExecutingStage`, `TestS48RunnerAdmitsItsOwnStageRequirement`). No row has run: the entry is refused (above), so no Stage 10.4 run may start.

## Steps

No impl.md step of DH-S-48 is ticked: 48.1 to 48.15 are run by Stages 10.2 to 10.5 once the entry is met.

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |

## Scenarios

No DH-S-48 scenario has run: none may start before the entry is met. Stage 10.2's rows (steps 48.1 to 48.5) are listed with the half each runs on: `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run $DSH_ACCEPTANCE_RUN` runs a step's rows of one lane (`acceptance.S48Scenarios`). Each row's preflight checks its host, its credential, `release-candidate` (`DSH_BIN`'s SHA-256 equal to the `exe-sha256` that `harness-gate rc-preflight` recorded in the `dsh-rc.manifest` beside it for the `DSH_RELEASE_TAG` version, then its `--version` printing that version, as for the Stage 10.4 rows above), `chromium` (the pinned `DSH_BROWSER`) for a browser row and `clean-vm` for UTIL-3 and JOBS-6, which run on the clean Windows VM only. JOBS-6 is in 48.1 as impl.md lists it.

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-ELECTRONBUILDER-1 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-BUNDLE-4 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-BUNDLE-4 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-UTIL-3 | Windows | acceptance | required | E7 clean Windows VM; none | | not run (entry refused) | |
| DH-E-JOBS-6 | Windows | acceptance | required | E7 clean Windows VM; none | | not run (entry refused) | |
| DH-E-WEBAPP-1 | Linux (WSL) | acceptance | required | E1, E2, E5; claude-session | | not run (entry refused) | |
| DH-E-WEBAPP-1 | Windows | acceptance | required | E1, E2, E5; claude-session | | not run (entry refused) | |
| DH-E-WEBAPP-2 | Linux (WSL) | acceptance | required | E1, E2, E5; claude-session | | not run (entry refused) | |
| DH-E-WEBAPP-2 | Windows | acceptance | required | E1, E2, E5; claude-session | | not run (entry refused) | |
| DH-E-WEBAPP-4 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-WEBAPP-4 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-GOUISTACK-4 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-GOUISTACK-4 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UICONV-2 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UICONV-2 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-GOUISTACK-3 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-GOUISTACK-3 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UICORE-4 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UICORE-4 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UIKIT-3 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UIKIT-3 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |

## Browser checklist (Firefox and Safari)

The Chromium rows of 48.2 to 48.5 walked by hand in the Firefox `DSH_FIREFOX` pins, on the same Linux and Windows machines, from the scenario's "then" in e2e-scenarios.md Phase 16. A walked row reads `pass` or `fail` with its tester and ISO date; a row not walked reads `not run (<reason>)`. Safari rows read only `not run (macos-return-stage)` (D-2). impl.md DH-S-48 counts no manual check toward the stage, so this table sits beside `## Scenarios` and closes no step; `closure.S48Checklist` checks it.

| Step | Scenario | Browser | Platform | Result | Tester | Date |
| --- | --- | --- | --- | --- | --- | --- |
| 48.2 | DH-E-WEBAPP-1 | Firefox | linux | not run (entry refused) | | |
| 48.2 | DH-E-WEBAPP-1 | Firefox | windows | not run (entry refused) | | |
| 48.2 | DH-E-WEBAPP-1 | Safari | macos | not run (macos-return-stage) | | |
| 48.2 | DH-E-WEBAPP-2 | Firefox | linux | not run (entry refused) | | |
| 48.2 | DH-E-WEBAPP-2 | Firefox | windows | not run (entry refused) | | |
| 48.2 | DH-E-WEBAPP-2 | Safari | macos | not run (macos-return-stage) | | |
| 48.3 | DH-E-WEBAPP-4 | Firefox | linux | not run (entry refused) | | |
| 48.3 | DH-E-WEBAPP-4 | Firefox | windows | not run (entry refused) | | |
| 48.3 | DH-E-WEBAPP-4 | Safari | macos | not run (macos-return-stage) | | |
| 48.3 | DH-E-GOUISTACK-4 | Firefox | linux | not run (entry refused) | | |
| 48.3 | DH-E-GOUISTACK-4 | Firefox | windows | not run (entry refused) | | |
| 48.3 | DH-E-GOUISTACK-4 | Safari | macos | not run (macos-return-stage) | | |
| 48.4 | DH-E-UICONV-2 | Firefox | linux | not run (entry refused) | | |
| 48.4 | DH-E-UICONV-2 | Firefox | windows | not run (entry refused) | | |
| 48.4 | DH-E-UICONV-2 | Safari | macos | not run (macos-return-stage) | | |
| 48.4 | DH-E-GOUISTACK-3 | Firefox | linux | not run (entry refused) | | |
| 48.4 | DH-E-GOUISTACK-3 | Firefox | windows | not run (entry refused) | | |
| 48.4 | DH-E-GOUISTACK-3 | Safari | macos | not run (macos-return-stage) | | |
| 48.5 | DH-E-UICORE-4 | Firefox | linux | not run (entry refused) | | |
| 48.5 | DH-E-UICORE-4 | Firefox | windows | not run (entry refused) | | |
| 48.5 | DH-E-UICORE-4 | Safari | macos | not run (macos-return-stage) | | |
| 48.5 | DH-E-UIKIT-3 | Firefox | linux | not run (entry refused) | | |
| 48.5 | DH-E-UIKIT-3 | Firefox | windows | not run (entry refused) | | |
| 48.5 | DH-E-UIKIT-3 | Safari | macos | not run (macos-return-stage) | | |

## Owner defaults (M4-C-10)

DH-S-48 has no impl.md sec. 9.1 default (README, "Owner defaults to answer before a stage starts").

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7). None yet: the bootstrap's `gh release list` check is under "Bootstrap checks" above.

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Three sets of checks are recorded, each at its own commit: the Stage 10.1 bootstrap at 9cc274ff (this subsection, "Exact tests and commands" and "Results"), Stage 10.2 at e3da6b93, rerun at the committed branch head 19b664c8 with the same source ("Stage 10.2 at the committed branch head" under "Exact tests and commands"), and the Stage 10.4 runner at f9db8db6 ("Stage 10.4 runner validation" below). A result is never carried from one to another.

Stage 10.2: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-release-candidate-shell-and-page-policy-scenarios` at e3da6b933f7327ed2bc3c0977d0dd8ee59ee032e, a clean tree (`git status --short` empty). It is the merge of main 06bd4b14 (7e5b8dab) plus two review fixes (1886b029, e3da6b93). The commit that adds this record's revision changes only this file, so its source is e3da6b93's. The Stage 10.2 commands were rerun at ea1e5387, whose diff from e3da6b93 is this file only, and gave the same results (table below). They were rerun again at the committed branch head 19b664c8bbd3ed574b23ebb1578dc64a1224f624 (clean tree), on 2026-12-07; `git diff --stat e3da6b93 19b664c8` touches only this file and `tools/harness-gate/README.md`, so no Go source differs from e3da6b93, and the results were the same (table below). The commit that adds this sentence changes only this file. The 7e5b8dab merge on its own is not evidence: the test results here come from e3da6b93 and later commits, after the two review fixes repaired that merge.

Stage 10.1 bootstrap: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-release-candidate-acceptance-preflight` at 9cc274ff (unmerged; main is 78cb9770). Every command and result below ran at 9cc274ff. `harness-gate` built with Go 1.27.4 (`go -C tools/harness-gate build`; the WSL copy cross-compiled with `GOOS=linux CGO_ENABLED=0`). No dsh candidate exists, so no candidate build identity is recorded.

### Environment and fixture
Windows NT 10.0.28000 (dev workstation, go1.27.4 windows/amd64) and Ubuntu under WSL on it. No browser is pinned (`DSH_BROWSER`, `DSH_FIREFOX` unset), no clean Windows VM is provisioned (`DSH_CLEAN_VM_WIN` unset). The unit tests use in-process entry states and fixture archives in temporary directories.

### Exact tests and commands
Stage 10.1 bootstrap, all run at 9cc274ff on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`):

| Command | Result |
| --- | --- |
| `pwsh -NoProfile -Command "$env:GOWORK='off'; go -C tools/harness-gate run . --root ../.. --through vet"` (the required build gate) | exit 0 in 1m43s: `PASS gofmt` (2661 files), `PASS vet` (vet baseline 0 new, 189 known), `PASSED all 2 gates` |
| `go -C tools/harness-gate test ./closure/ ./acceptance/ ./publish/` | ok (all three packages) |
| `go -C tools/harness-gate test . -run 'TestRCPreflight\|Entry\|M4' -timeout 30m` | ok (`TestRCPreflight`, `TestRCPreflightRunsInstalledCandidate`, `TestRCPreflightTempDirCleanup` and the root package's entry and M4 tests) |
| Review fix (clean VM install), on top of 728f58be: `go -C tools/harness-gate test . -run TestRCPreflight -count=1` and `go -C tools/harness-gate run . --root ../.. --through vet` | ok (adds `TestRCPreflightCleanVM`); vet gate exit 0, `PASSED all 2 gates`, vet baseline 0 new. Local tests only: no clean VM was contacted |

- `harness-gate entry --story harness:DSH-M4 --stage DH-S-48 --scored --root .` (exit 1, above)
- `harness-gate rc-preflight --lane win` (exit 1) and, under WSL, `harness-gate rc-preflight --lane wsl` (exit 1)

Stage 10.2 at the committed branch head: every command below ran at e3da6b93 (clean tree) on 2026-12-06, on the dev workstation (Windows NT 10.0.28000, go1.27.4 windows/amd64, `GOWORK=off`, `-count=1`), except the rows that name their own commit (ea1e5387, and the branch head 19b664c8). These are the Stage 10.2 results; the pre-merge table after it is history only.

| Command | What it covers | Result |
| --- | --- | --- |
| `go -C tools/harness-gate vet ./acceptance/ ./closure/ .` | the packages compile, tests included (`acceptance/dhs48_test.go`'s `S48Probe.CheckIdentify` and `BaseIdentify` resolve to `dhs48rows.go` and `dhs39probe.go`) | exit 0 |
| `go -C tools/harness-gate test ./acceptance/ ./closure/` | unit: rows, selection, probes, checklist, entry | ok (both packages). DH-S-48 tests that PASS: `TestS48MacOSRowsPrefilled`, `TestRunS48Preflights`, `TestS48FirefoxProbe`, `TestS48ChromiumProbe`, `TestS48ChromiumIdentity`, `TestS48CleanWindowsVMProbe`, `TestS48RowsMatchIndexImplAndPhase16`, `TestS48ShellRowsMatchIndex`, `TestSelectS48ShellRows`, `TestSelectS48AndServices`, `TestS48ReleaseCandidateProbe`, `TestS48ReferenceRunnerProbe`, `TestPreflightAtAdmitsOnlyTheExecutingStage`, `TestS48Checklist` (both packages), `TestDHS48EntryRefusesUnbuiltStage`, `TestDHS48EntryNeedsEachOfDHS40To47`, `TestDHS48Entry` |
| `go -C tools/harness-gate test -short -run 'S48\|S39\|S32\|RC\|Preflight\|Acceptance' .` | runner integration: the `acceptance` command, its entry, preflight and scenarios gates, and `rc-preflight` | FAIL (exit 1) on 2 baseline tests only. `TestS48RunnerAdmitsItsOwnStageRequirement` SKIPs here (`-short`: it runs `go test` on a scratch module) and is proved by the next row, not this one. Every other DH-S-48 and rc-preflight test passes: `TestS48AcceptanceCommandSelectsStep`, `TestS48RunnerRecordsCandidateAndReferenceRunner`, `TestS48IdentityComesFromThePassingCheck`, `TestS48RunnerRecordsPreflightFailure`, `TestS48RecordShellRowsAndChecklist`, `TestS48RowResult`, `TestRCPreflight`, `TestRCPreflightRunsInstalledCandidate`, `TestRCPreflightTempDirCleanup`, `TestRCPreflightCleanVM`. The failures: `TestGuardedBatch279PreflightAndACL` (this host's `DSH_SCENARIO_SANDBOX4_ROOTS` names 3 directories, batch 27.9 wants 2) and `TestPreflightSubcommand` (subtests `unknown_required_scenario`, `empty_required_list`, `required_list`: `harness-gate preflight` exits 2 on repo-wide `*_scenario_test.go` files without a `//dsh:scenario` directive, none of them this branch's). The same two tests and three subtests fail on unmodified main 06bd4b14 (`git archive 06bd4b14` exported to a temporary directory and tested there), so they are baseline failures and are not counted |
| At ea1e5387 (source identical to e3da6b93; it changes only this file): `go -C tools/harness-gate test -count=1 -v -run 'TestS48RunnerAdmitsItsOwnStageRequirement$' .` (no `-short`) | a DH-S-48 run admits DH-E-API-5's requirement on DH-S-48 itself, end to end through the runner | ok: `TestS48RunnerAdmitsItsOwnStageRequirement` PASS (18.09s) |
| At ea1e5387, rerun of rows 2, 3 and the build gate above (same commands) | that the recorded results hold at the committed head | same results: acceptance and closure ok; the `-short` root subset fails only on `TestGuardedBatch279PreflightAndACL` and `TestPreflightSubcommand`, with `TestS48RunnerAdmitsItsOwnStageRequirement` skipped; `--through vet` exit 0 in 3m12s, `PASSED all 2 gates`, vet baseline 0 new, 181 known |
| At 19b664c8, the committed branch head (no Go source change since e3da6b93; clean tree before and after; 2026-12-07; `GOWORK=off`, `-count=1`): rows 1, 2, 3 and 4, the scenario vet and the build gate (same commands) | that the recorded results hold at the branch head under review | same results. `vet ./acceptance/ ./closure/ .` exit 0. `test ./acceptance/ ./closure/` ok (acceptance 30.7s, closure 20.8s). The `-short` root subset FAILs (exit 1) only on `TestGuardedBatch279PreflightAndACL` and `TestPreflightSubcommand` (subtests `unknown_required_scenario`, `empty_required_list`, `required_list`), the baseline failures above. `TestS48RunnerAdmitsItsOwnStageRequirement` (no `-short`) PASS (15.25s). `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` exit 0. `--through vet` exit 0 in 4m27s: `PASS vet`, `PASSED all 2 gates`, vet baseline 0 new, 181 known, 13 fixed and removable. The `-race` `^TestRC` row was not rerun here: its source (`src/harness`) is the same as at e3da6b93 |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | the nine `rc_*_scenario_test.go` scenarios compile | exit 0 |
| `go -C src/harness test -race -tags scenario -run '^TestRC' ./internal/testkit/scenarios/` | the scenarios' local logic: clean-VM transport and cleanup, seq checks, crash target, zone reference | first run FAIL (`launcher: stopping the surviving tree of ...scenarios.test.exe`), while the vet gate below ran at the same time on this workstation; then two runs alone, both ok: `TestRCCrashKillsTheCandidateNotItsTerminal`, `TestRCSeqsCatchOmissions`, `TestRCZoneScenariosRunOnTheCleanVM`, `TestRCCleanVMRemovesItsDirectoryAfterCancellation`, `TestRCCleanVMRemovalIsAwaitedByTheScenario`, `TestRCZoneReference` PASS. The failed concurrent run is recorded, not discarded: under load the crash test's process-tree stop can fail |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | gofmt and vet of every module | exit 0 in 12m02s: `PASS vet`, `PASSED all 2 gates`, vet baseline 0 new, 181 known, 13 fixed and removable |

No live row ran at e3da6b93: the entry is refused, no 46.4 candidate exists and no provided machine is pinned (above).

Stage 10.2 history, not evidence for this branch: these runs were on pre-merge trees (main a478eafb plus an uncommitted working tree, then the iterations before the merge with main 06bd4b14). Several tests they name were renamed or replaced in the merge (`TestS48RowsMatchIndex`, `TestSelectS48`, `TestRowsOfStep`, `TestPreflightForAdmitsItsOwnStage`, `TestS48AcceptanceCommandSelectsRows`, `TestS48RunsItsOwnStageScenarios`, with `RowsOfStep` and `PreflightFor` replaced by main's `selectStep` and `PreflightAt`). They are kept only to show what each iteration changed; the table above is the result.

| Command (pre-merge) | Result then |
| --- | --- |
| `go -C tools/harness-gate test ./acceptance/ ./closure/` | ok (adds `TestS48RowsMatchIndex`, `TestSelectS48`, `TestRowsOfStep`, `TestS48ReleaseCandidateProbe`, `TestS48Checklist` in both packages) |
| `go -C tools/harness-gate test . -run 'S48\|S39\|RCPreflight'` | ok (`TestS48AcceptanceCommandSelectsRows`, `TestS48RunnerRecordsPreflightFailure`, `TestS48RecordShellRowsAndChecklist`) |
| Iteration 2: `go -C tools/harness-gate test ./acceptance/ ./closure/` | ok (adds `TestPreflightForAdmitsItsOwnStage`: a stage's run admits scenarios that require that stage; every other caller still refuses them) |
| Iteration 2: `go -C tools/harness-gate test . -run 'S48\|S39\|S32\|RCPreflight'` | ok (adds `TestS48RowResult`, `TestS48RunsItsOwnStageScenarios`: BUNDLE-4, requiring DH-S-48, runs in the DH-S-48 runner with the index built through DH-S-47 and is refused by DH-S-39's) |
| Iteration 2: `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` and `go -C src/harness test -tags scenario -run TestRCZoneReference ./internal/testkit/scenarios/` | ok (the nine `rc_*_scenario_test.go` scenarios compile; the zone reference passes) |
| Iteration 2: `go -C tools/harness-gate run . --root ../.. --through vet` | PASSED all 2 gates (vet baseline: 0 new) |
| Iteration 2, local check only (not evidence): UTIL-3 and JOBS-6 against a `dsh` built from this tree, Go removed from PATH, `ZONEINFO` unset | fail on one assertion each: no diagnostic names the embedded zone data as the source. Preview, accept, spring gap, autumn overlap, next run and delete matched the reference |
| Iteration 3: `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` and `go -C src/harness test -race -tags scenario -run TestRC ./internal/testkit/scenarios/` | ok (adds `TestRCZoneScenariosRunOnTheCleanVM`: from the controller only ssh/scp to the VM alias, candidate and test binary hash-checked there, run.cmd runs the one test, directory removed; `TestRCSeqsCatchOmissions`: missing prefix, gap, missing suffix, duplicate, reorder, unpersisted and empty are refused; `TestRCCrashKillsTheCandidateNotItsTerminal`: the crash kills the runtime record's pid, not the terminal host's) |
| Iteration 3: UTIL-3 and JOBS-6 on this controller, `DSH_CLEAN_VM_WIN` unset | skipped (`DSH_CLEAN_VM_WIN is not set`): neither runs on the controller any more |
| Iteration 4: `go -C src/harness test -race -tags scenario -run TestRC ./internal/testkit/scenarios/` | ok (`TestRCSeqsCatchOmissions` adds a page drawn up to seq 4: the rest streamed passes; a missing start or end, a drawn seq streamed again and a cursor past the log fail) |
| Iteration 5: the same `-run TestRC` command on Linux (WSL Ubuntu 24.04, go1.27.4, `-race`) | ok; `TestRCCrashKillsTheCandidateNotItsTerminal` passes there too: the pty terminal host (tty_unix_test.go) is not the pid killed, and it exits once the candidate it started is killed |
| Iteration 5: `go -C src/harness test -race -tags scenario -run 'TestRC\|TestDshOpensSystemBrowser' ./internal/testkit/scenarios/` | ok; GOUISTACK-4 skips (`DSH_BIN`, `DSH_BROWSER`, `DSH_SCENARIO_GOUISTACK4_UI` unset). Its notify step now also requires the notification to carry the session title the tab shows (driver `title`) and the approval, as WEBAPP-4 does |
| Iteration 6: `go -C src/harness test -race -tags scenario -run '^TestRC' ./internal/testkit/scenarios/` | ok; `TestRCCleanVMRemovesItsDirectoryAfterCancellation` cancels the scenario's context after mkdir, once during the transfer and once while run.cmd runs. It checks that the VM directory is still removed by an ssh on a live context bounded by `rcVMCleanup` (2 minutes), and that the error keeps the cancellation and any failed removal. Sending the removal on the scenario's context fails all three cases |
| Iteration 7: `go -C src/harness test -race -tags scenario -run '^TestRC' ./internal/testkit/scenarios/` | ok; `TestRCCleanVMRemovalIsAwaitedByTheScenario` runs the zone scenario's controller side under `scenario.Run` in a re-exec of the test binary with its own report, in three cases: the run passes, the deadline is reached while run.cmd runs, and the removal fails. The report's order is: the body ended, then the directory was removed (on a live, bounded context), then the row was written, failed in the last two cases. With the removal moved back into the body, all three cases fail. |

The runner of 48.1 to 48.5 (`harness-gate acceptance --stage DH-S-48 --step 48.<n>`) refuses to start from a dirty tree and, at its entry gate, while DH-S-48's entry is refused, so no run record of these rows exists yet.

`DSH_REQUIRE_SCENARIOS` is not set: no scenario runs before the entry is met.

### Run identifiers
Local runs only; no CI run, session or provider request. Credential kind: `none` (no model is called by the entry check, the preflights or the install).

### Results
Stage 10.1 bootstrap, at 9cc274ff: entry refused (10 blockers). Preflights: `windows-host` and `linux-wsl` pass; `chromium`, `firefox` and `clean-vm` fail as listed; Safari and macOS `not run (macos-return-stage)`. Candidate: `fail (preflight: release-candidate)` on both lanes. Build gate `--through vet` passed; the closure, acceptance, publish and rc-preflight tests pass (table above).

Stage 10.2, at e3da6b93 (rerun at ea1e5387 and at the committed branch head 19b664c8, same Go source): the packages compile and the build gate `--through vet` passed. Every DH-S-48, rc-preflight and `TestRC*` test passes, `TestS48RunnerAdmitsItsOwnStageRequirement` in its own run without `-short` (the one `TestRC*` run concurrent with the vet gate failed and is recorded above). The root-package subset fails only on `TestGuardedBatch279PreflightAndACL` and `TestPreflightSubcommand`, which fail the same way on main 06bd4b14. No DH-S-48 row ran (entry refused), so no row reads `pass`.

### Stage 10.4 runner validation (f9db8db6)
Source: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-files-terminals-settings-and-work-view-scenarios` at f9db8db6c9f4b1ed3c429cae0a106d9a4d6e44be, with a clean tree. Its base is main at a478eafb. This commit holds all the Stage 10.4 runner code: rows, `--step`, `CheckIdentify` and `PreflightAt`. The commit after it changes only this record. Every check ran on the dev workstation: Windows NT 10.0.28000, go1.27.4 windows/amd64, `GOWORK=off`, on 2026-12-06. `harness-gate` was built from source by `go -C tools/harness-gate`. No dsh candidate exists, so the record has no candidate build identity.

Local checks at f9db8db6. The wider root-package sweep ran at 5871a3c8, which changes only this record, so the source is the same. Every check that covers this stage's code passes. The rows marked FAIL list only baseline failures that also fail at a478eafb, and the full root-package row was not run:

| Command | What it covers | Result |
| --- | --- | --- |
| `go -C tools/harness-gate build ./...` | build | exit 0 |
| `go -C tools/harness-gate vet . ./acceptance/` | vet of the changed packages | exit 0 |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | gofmt and vet of every module | exit 0 in 2m33s: `PASS vet`, `PASSED all 2 gates`, vet baseline 0 new, 189 known |
| `go -C tools/harness-gate test ./acceptance/ -v -run 'S48\|PreflightAt'` | unit: the rows match index, impl.md and Phase 16; selection; candidate and reference-runner probes with `CheckIdentify` (identity and error from one check); the executing-stage admission and its refusals | ok: `TestS48RowsMatchIndexImplAndPhase16`, `TestSelectS48AndServices`, `TestS48ReleaseCandidateProbe`, `TestS48ReferenceRunnerProbe`, `TestPreflightAtAdmitsOnlyTheExecutingStage` and the Stage 10.1 S48 probe tests all PASS |
| `go -C tools/harness-gate test . -v -run 'S48\|S39Acceptance\|S39Runner\|S32Scenarios\|RCPreflight'` | runner integration: the `acceptance` command and the entry, preflight and scenarios gates; `TestS48RunnerAdmitsItsOwnStageRequirement` runs `go test -tags scenario` on a scratch module | ok: `TestS48AcceptanceCommandSelectsStep`, `TestS48RunnerRecordsCandidateAndReferenceRunner`, `TestS48IdentityComesFromThePassingCheck`, `TestS48RunnerAdmitsItsOwnStageRequirement`, `TestS32ScenariosRunTheSelectedRoute`, `TestS39AcceptanceCommandSelectsRows`, `TestS39RunnerRecordsPreflightFailure` and the four `TestRCPreflight*` tests all PASS |
| `go -C tools/harness-gate test` of every package but the root | no regression in the sibling packages | ok: acceptance, analyzers, candidate, closure, inputs, modcheck, publish, sandboxstatus. `guarded` (`TestBatchACLRoots`) and `variants` (`TestWorkflowBindsEveryVariantInput`, `TestVariantInputsPinned`, `TestInputsCoverTheTestBodies`) FAIL. They fail the same way at a478eafb (`git archive a478eafb` exported and tested), so these are baseline failures this stage does not touch. `TestBatchACLRoots` is parked with batch 27.9 (DH-S-46.md) |
| `go -C tools/harness-gate test . -run 'S48\|S39\|S32\|Preflight\|Scenario\|Acceptance\|Entry' -timeout 8m` | wider root-package regression sweep over the acceptance, preflight, scenario and entry tests | FAIL in 86s, with 3 tests failing: `TestGuardedBatch279PreflightAndACL` (this host's `DSH_SCENARIO_SANDBOX4_ROOTS` names 3 directories, batch 27.9 wants 2), `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` (repo-wide `*_scenario_test.go` files under `src/harness/internal/ui/...` carry no `//dsh:scenario` directive, and the DSH-M3 e2e file is built with tag `e2e`), and `TestPreflightSubcommand` (3 subtests: `harness-gate preflight` exits 2 on those same repo-wide files). The same subset at base a478eafb (`git archive a478eafb` exported and tested) fails exactly these 3 tests and subtests, so they are baseline failures in files this stage does not touch. Every other test in the subset passes, including all `TestS48*`, `TestS39*`, `TestS32*` and `TestRCPreflight*` tests |
| `go -C tools/harness-gate test . -timeout 60m` (the whole root package) | full root-package sweep | not run to completion and not claimed: three attempts were interrupted, because the run exceeds Go's 10m default timeout and the per-turn budget. The root-package tests that cover this change (the two rows above) were run, and their results are recorded there |
| `go -C tools/harness-gate run . entry --story harness:DSH-M4 --stage DH-S-48 --scored --root ../..` | the live entry, read-only | exit 1: the scored run of DH-S-48 is refused with 10 blockers, the same 10 as at 9cc274ff (DH-S-40..DH-S-47 not built, DH-S-39 open, DH-S-22 has no closed ClosureRecord) |

Externally blocked, not run, and not claimed: every live row of 48.11 to 48.15 on both lanes. Each waits on four things:
- the entry above;
- the signed 46.4 release candidate (`gh release list` still shows only `v0.1.3` and `v0.1.4`);
- a pinned `DSH_BROWSER` and, for 48.15, the labelled `DSH_REFERENCE_RUNNER` (set only on the reference runner: the label is trusted, not verified);
- the 15 scenario tests not authored yet (table under "Stage 10.4 rows").

No scenario ran, so this record has no `pass`.

### Manual checks
None against an impl.md step. The bootstrap's one check (`gh release list`) is under "Bootstrap checks".

### Cleanup evidence
`rc-preflight` without a candidate writes nothing. With a candidate and no `--dir`, it removes its temporary install directory when the checksum, extraction or version check fails (`TestRCPreflightTempDirCleanup`). The temporary `harness-gate` binaries (`%TEMP%\hg48.exe`, `/tmp/hg48` under WSL) were removed after the runs. The `git archive 06bd4b14` export used for the Stage 10.2 baseline comparison (`%TEMP%\dhs48-main-06bd4b14`) was removed after it was tested.

### Open items
- Entry: waits for DH-S-40..DH-S-47 built (with the guarded rows of 42.8, 43.9, 46.7), DH-S-39 closed and DH-S-22 closed (22.12).
- Preflights: wait for `DSH_BROWSER`, `DSH_FIREFOX` and `DSH_CLEAN_VM_WIN` on the provided machines.
- Candidate install: waits for the 46.4 release (parked, `live-release-steps`); then each machine records its tag, archive, SHA-256 and version under "Release candidate" (the clean Windows VM's row from `rc-preflight --lane win` on the Windows host, once `DSH_CLEAN_VM_WIN` names a provisioned VM).
- Steps 48.1 to 48.5 (Stage 10.2): rows and Firefox checklist above read `not run (entry refused)`; after the entry and the 46.4 candidate, `harness-gate acceptance --stage DH-S-48 --step 48.<n>` runs each lane's rows in Chromium (`DSH_BROWSER`) and a tester walks the Firefox checklist. The scenario tests of UTIL-3, JOBS-6, WEBAPP-1, WEBAPP-2, WEBAPP-4, GOUISTACK-4, GOUISTACK-3, UICORE-4 and UIKIT-3 are in `src/harness/internal/testkit/scenarios/rc_*_scenario_test.go`; each browser row's walk is the operator's driver `DSH_SCENARIO_<ID>_UI` (and `_SEED` where a replayed session is needed), which the provided machines must supply. GOUISTACK-4's Edge run has no preflight; only its Chromium row is recorded. Operator decision (2026-12-06): this stage's runner, scenarios and checklist merge now with these rows recorded as not run; the live Chromium runs and the Firefox walk happen once the entry, the 46.4 candidate and the provided machines are ready. The PR review approved the own-stage admission exemption (now main's `PreflightAt`, which also admits BUNDLE-4 and UICONV-2) and the clean-VM ssh/scp transport as they are.
- Clean VM (UTIL-3, JOBS-6): run from the Windows controller, each scenario ships `DSH_BIN` and its own test binary to the VM named by `DSH_CLEAN_VM_WIN` (scp, certutil SHA-256 checked), runs itself there with `DSH_BIN` the VM's copy, and reports the VM's `--- PASS` (`rc_cleanvm_test.go`); the no-Go/no-`ZONEINFO` guard and every assertion run on the VM. The VM's directory is removed even after the scenario's context ends (a timeout or cancellation). The removal is one of the scenario's cleanups (`S.Cleanup`, registered by `rcOnCleanVMVia`), which `scenario.Run` waits for after the body has ended, including a body ended by its deadline, and before it writes the row. The removal runs on its own context, bounded by `rcVMCleanup`; the step's error keeps the cancellation, and a failed removal fails the row.
- Stream completeness (WEBAPP-2 resume, GOUISTACK-4 cuts): the seqs a tab's stream delivered are compared with the session's persisted log past the `#stream-cursor data-after` the tab was drawn with (`rcSeqs`), the page's real resume point (host/stream `Resume`): no missing start, gap, repeat, unpersisted seq or (when the turn closed) missing end. The drivers report that `after`; GOUISTACK-4's driver also reports its `session` and writes the cuts once the last cut's turn closed. WEBAPP-2's crash kills the candidate's pid from its runtime record, not the terminal host (`rcCrash`).
- Zone source (UTIL-3, JOBS-6): the candidate surfaces no diagnostic naming the embedded zone data (`caltime.ZoneDataSource`); both rows fail on that assertion until the product prints it. Operator decision (2026-12-06): wait until a product workstream wires it in; the assertion stays as it is.
- Steps 48.6 to 48.10 (Stage 10.3) and their scenario rows, the live runs of the Stage 10.4 rows (48.11 to 48.15, listed above, not run), and closure (Stage 10.5): after the entry is met.
