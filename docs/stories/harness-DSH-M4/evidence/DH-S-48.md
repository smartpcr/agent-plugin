# DH-S-48 evidence

Closure status: open

Evidence record of impl.md DH-S-48 for story `harness:DSH-M4`. It covers implementation-plan Stage 10.1 (release candidate acceptance preflight), Stage 10.2 (the shell and page-policy rows of steps 48.1 to 48.5, with their Firefox checklist), Stage 10.3 (composer, chat and conversation scenarios: steps 48.6 to 48.10, and DH-E-JOBS-6 of step 48.1) and Stage 10.4 (the rows of steps 48.11 to 48.15, under "Stage 10.4 rows", merged from main in #570; none has run). Stage 10.5 (closure) adds the `## ClosureRecord` below; it reads open.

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

## Stage 10.3: composer, chat and conversation (48.6 .. 48.10)

The runner of these rows is `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run $DSH_ACCEPTANCE_RUN` (`acceptance.SelectS48`, `selectStep` and `s48Host` in `tools/harness-gate/s32run.go`). Its gates are those of DH-S-32: the entry (refused today, above), then the preflight of every selected row, then the scenarios. Each row's preflight checks its lane's host, its credential's model route (a one-turn `claude -p` request for `claude-session`), the pinned Chromium (`DSH_BROWSER`; a Chrome on PATH is never used, `S48Probe`), the release candidate (`release-candidate`, below) and its own services (`clean-vm` for DH-E-JOBS-6, `logging-proxy` for DH-E-LLM-5). A failed preflight records `fail (preflight: <service>)`, never a skip. `--step` keeps the step's rows; a `--scenario` of another step, or a step with no row on the lane, is refused with exit 2. The Safari half of a row is recorded `not run (macos-return-stage)` and never run (D-2, M4-C-3).

Every DH-S-48 scenario runs the release candidate (impl.md DH-S-48: "every other step runs it"). Each Stage 10.3 row carries the same `release-candidate` preflight as the Stage 10.4 rows (`acceptance.ServiceReleaseCandidate`, `S48Probe`): `DSH_BIN`'s SHA-256 must equal the `exe-sha256` that `rc-preflight` recorded in the `dsh-rc.manifest` beside it, for the version of `DSH_RELEASE_TAG`, and `"$DSH_BIN" --version` must print `dsh <version> (`. The preflight gate records the passing check's identity (`preflight: release-candidate: ...`); any mismatch (an unrelated or development binary with no manifest, another version, another binary) fails the row `fail (preflight: release-candidate)` and it does not run (`TestS48ChatRowsRunOnlyTheReleaseCandidate`, `TestS48ChatRowServicesAndRefusals`).

DH-E-JOBS-6 is listed in impl.md under step 48.1 (beside DH-E-UTIL-3) and in implementation-plan Stage 10.3 under 48.8; its row keeps impl.md's step and is run by this stage on the clean Windows VM (E7). Credentials follow `test/harness/acceptance-index.yaml` (`TestS48ScenariosAreUniqueAndIndexed`).

| Scenario | Step | Halves | Credential | Preflight beyond the host | Test | Operator inputs |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-UICHAT-1 | 48.6 | Linux, Windows, Safari | none | chromium, release-candidate | `TestComposerIslandInRealBrowser` (`ui_chat_composer_scenario_test.go`) | `DSH_SCENARIO_UICHAT1_UI` over {origin}, {signin} (an owner-only file holding the launch link), {workspace}, {file}, {token}, {browser}, {keep}, {out}; optionally `DSH_SCENARIO_COMPOSER_LAYER` over {workspace}, the model route of page-created sessions (without one the host admits no prompt) |
| DH-E-LEXICAL-1 | 48.6 | Linux, Windows, Safari | none | chromium, release-candidate | `TestLexicalComposerInRealBrowser` (`ui_chat_composer_scenario_test.go`) | `DSH_SCENARIO_LEXICAL1_UI`, the same variables; optionally `DSH_SCENARIO_COMPOSER_LAYER` |
| DH-E-UICHAT-2 | 48.7 | Linux, Windows, Safari | none | chromium, release-candidate | `TestSendQueueStopResend` (`ui_chat_send_scenario_test.go`) | `DSH_SCENARIO_UICHAT2_LAYER` (replay layer over {home}); `DSH_SCENARIO_UICHAT2_UI` over {origin}, {workspace}, {session}, {phase}, {browser}, {keep}, {out} |
| DH-E-UICHAT-3 | 48.7 | Linux, Windows | none | chromium, release-candidate | `TestAttachmentChips` (`ui_chat_send_scenario_test.go`) | `DSH_SCENARIO_UICHAT3_UI` over {origin}, {workspace}, {session}, {files}, {phase}, {browser}, {keep}, {out} |
| DH-E-UICHAT-4 | 48.7 | Linux, Windows | none | chromium, release-candidate | `TestCredentialMaskedEverywhere` (`ui_chat_send_scenario_test.go`) | `DSH_SCENARIO_UICHAT4_UI` over {origin}, {workspace}, {message}, {browser}, {keep}, {out} |
| DH-E-UICONV-3 | 48.8 | Linux, Windows | none | chromium, release-candidate | `TestRemoteImageOnlyOnClick` (`ui_conv_plan_scenario_test.go`) | `DSH_SCENARIO_UICONV3_ADDR` (a non-loopback address of the machine); `DSH_SCENARIO_UICONV3_METADATA` (a link-local metadata address, such as 169.254.169.254, aliased onto loopback so a contact is recorded); `DSH_SCENARIO_UICONV3_LAYER` over {home}, {allow}, {image}, {loopback}, {redirect}; `DSH_SCENARIO_UICONV3_UI` over {origin}, {workspace}, {browser}, {keep}, {out} |
| DH-E-UICONV-6 | 48.8 | Linux, Windows | claude-session | model-route-claude-code, chromium, release-candidate | `TestQuestionPlanGoalFromPage` (`ui_conv_plan_scenario_test.go`) | `DSH_SCENARIO_UICONV6_LAYER` over {workspace}, {route}, {model}; `DSH_SCENARIO_CLAUDE_CODE_MODEL`; `DSH_SCENARIO_UICONV6_UI` over {origin}, {workspace}, {file}, {prompt}, {route}, {model}, {session}, {phase}, {browser}, {keep}, {out} |
| DH-E-JOBS-5 | 48.8 | Linux, Windows | claude-session | model-route-claude-code, chromium, release-candidate | `TestPlanModeStopsWrites` (`ui_conv_plan_scenario_test.go`) | `DSH_SCENARIO_JOBS5_LAYER`, `DSH_SCENARIO_CLAUDE_CODE_MODEL`, `DSH_SCENARIO_JOBS5_UI`, the variables of DH-E-UICONV-6 plus {signin} (the browser signs in with the launch link, as DH-E-UICHAT-1) |
| DH-E-JOBS-6 | 48.1 | Windows (clean VM) | none | release-candidate, clean-vm | `TestZonedScheduleOnCleanWindows` (`jobs_view_llm_scenario_test.go`) | `DSH_CLEAN_VM_WIN`; `DSH_SCENARIO_JOBS6_RUN` over {vm}, {zone}, {at}, {out} |
| DH-E-BUNDLE-1 | 48.9 | Linux, Windows | claude-session | model-route-claude-code, chromium, release-candidate | `bundle_preset_scenario_test.go` (DH-S-16) | as authored |
| DH-E-BUNDLE-2 | 48.9 | Linux, Windows | claude-session | model-route-claude-code, chromium, release-candidate | `bundle_preset_scenario_test.go` (DH-S-16) | as authored |
| DH-E-VIEW-6 | 48.10 | Linux, Windows | none | chromium, release-candidate | `TestSearchExportCopy` (`jobs_view_llm_scenario_test.go`) | `DSH_SCENARIO_VIEW6_LAYER` over {home} (a replay with one subagent); `DSH_SCENARIO_VIEW6_UI` over {origin}, {workspace}, {image}, {english}, {chinese}, {session}, {phase}, {browser}, {keep}, {out} |
| DH-E-LLM-5 | 48.10 | Linux, Windows | claude-session | model-route-claude-code, chromium, release-candidate, logging-proxy | `TestOnlyModelRequestLeaves` (`jobs_view_llm_scenario_test.go`) | `DSH_SCENARIO_LLM5_PROXY` over {log}, `DSH_SCENARIO_LLM5_PROXY_URL`; `DSH_SCENARIO_LLM5_LAYER` over {home}, {route}, {model}; `DSH_SCENARIO_CLAUDE_CODE_MODEL`; `DSH_SCENARIO_LLM5_LISTING`, `_ITEMS`, `_NEWER`; `DSH_SCENARIO_LLM5_UI` over {origin}, {workspace}, {route}, {model}, {browser}, {keep}, {out} |

### Firefox checklist (Stage 10.3)

Firefox (`DSH_FIREFOX`, E5) is walked by hand on each provided machine; impl.md DH-S-48 counts no manual check, so these items close no step and are not rows of `## Scenarios` or the manual checks register. None has been walked: the entry is not met.

| Scenario | Machine | What is walked | Seen |
| --- | --- | --- | --- |
| DH-E-UICHAT-1 | Linux (WSL), Windows | the composer island steps (1) to (8), (10) and (11): every module from the host, zero policy violations, one chip with the caret after it, removed whole and restored, plain paste in one undo step | not run (entry refused) |
| DH-E-LEXICAL-1 | Linux (WSL), Windows | a word composed with an input method (IME, e.g. Pinyin) and confirmed with Enter lands once in the draft and sends nothing; zero policy violations | not run (entry refused) |
| DH-E-UICHAT-2 | Linux (WSL), Windows | step (5): the model picker opens by its control and by `/model`, searches and chooses another model, without an engine crash | not run (entry refused) |

### What each Stage 10.3 row still needs (gate host, Windows)

Until the DH-S-48 entry is met, every row of 48.6 to 48.10 stays `not run` (implementation-plan Stage 10.3, operator decision). The suite's two acceptance scenarios run the real runner in process: with the entry unmet, each step on lanes win and wsl is refused before any row starts; with the entry met but every input withheld, each row records `fail (preflight: <service>)` naming its missing input and DH-S-48 stays open; with the pinned Chrome and an answering model route provided and only `DSH_BIN` unset, every row passes the host, route and chromium checks and fails `fail (preflight: release-candidate)`, its reason naming `DSH_BIN`, with no scenario started. The live scenarios below run only when `DSH_E2E_S103_VENUE` names their venue (`chromium`, `firefox`).

The godog suite `tools/harness-gate/test/e2e/harness-DSH-M4/ui_and_release_candidate_acceptance_composer_chat_and_conversation_scenarios_test.go` runs every row against the release candidate (the operator's `DSH_BIN` and `DSH_RELEASE_TAG` when both are set, else the rc-preflight stand-in, either checked by `S48Probe.CheckIdentify`). A row records `pass` only when its report says `passed` and its `go test` exits 0. No live run of this suite is recorded: this file keeps no commit, command, date, run ID or report for any Stage 10.3 scenario, so no row of 48.6 to 48.10 has a pass, and every row stays `not run (entry refused)` in `## Scenarios` below. The caret check compares the caret with the visible viewport's edges in layout units (1/60 CSS px, Firefox's own grid), with no pixel allowance: a caret one layout unit outside the viewport fails.

Beyond the unmet entry, each row has its own blocker, of one of three kinds. A **product gap** is missing or different behavior in dsh itself; only a product change removes it, and changing the test to accept it would weaken the scenario. An **operator-machine gap** is a missing machine, address or service that the operator provides; no code change removes it. A **test/driver gap** is test-side work in this suite not yet written (a browser driver mode, or a scenario test that does not pass a needed variable such as `{signin}`); a change to the suite removes it, and some of these rows also need an operator input beside it. DH-E-LEXICAL-1 and DH-E-JOBS-5 have their driver modes written and no known product, machine or test gap; they wait only for the entry and the operator's inputs, and have no recorded run.

| Scenario | Blocker kind | Evidence |
| --- | --- | --- |
| DH-E-UICHAT-1 | product gap (41.1) | `composerMisses` wants the first Backspace to select the chip; `ui/composer/composer.js` chips are Lexical token text that one Backspace removes whole; no island self-test table is served |
| DH-E-UICHAT-3 | product gap (41.4, DH-ADR-21) | `assets/files/upload.js` lists a chip only after its upload finishes (no chip with progress at the caret), and a failed upload leaves the queue, so Send is enabled after a failure (`SendBlockedFail`) |
| DH-E-UICHAT-4 | product gap (41.3) | no `usertext.reveal` route (`GET /sessions/{sid}/messages/{mid}/secrets/{i}`, ui-chat.md) exists under `src/harness/internal`, so the reveal cannot show the key |
| DH-E-UICONV-3 | operator-machine gap | `DSH_SCENARIO_UICONV3_METADATA` must be a link-local address bound on this machine; the host's 169.254 addresses are tentative and refuse a bind, and aliasing one needs an administrator |
| DH-E-JOBS-6 | operator-machine gap | needs the clean Windows VM `DSH_CLEAN_VM_WIN` (E7); none is provided (see "Bootstrap test results" above) |
| DH-E-UICONV-6 | product gap (41.8, 21.7, 41.9) | the driver mode is written (`uiconv6`) but no run of it is recorded. The product source lacks what the row checks: `planReportMisses` wants the plan control to read "enforced", but `ui/docks` renders only "On: the agent plans and changes no files." (no Enforcement label, DH-D-UICONV-7); the question card's answer field has no `data-draft`, so a reload loses the half-typed answer (DH-D-UICONV-6); "Clear goal" is a `hx-delete` form, and the bundled htmx 2.0.11 sends a DELETE's fields in the URL (`methodsThatUseUrlParams`), so `goal.clear` answers `422 /revision: is required` and the goal is never cleared from the page |
| DH-E-UICHAT-2, DH-E-VIEW-6, DH-E-LLM-5 | test/driver gap, plus operator inputs | test side: each needs its own browser driver mode in `testdata/ccsdriver`, not yet written; UICHAT-2's scenario test also passes no `{signin}`, so it needs a scenario-test change (or another sign-in path) before a driver can sign in. Operator side: a recorded replay (UICHAT-2; VIEW-6's replay with one subagent) or a logging proxy (LLM-5) |
| DH-E-BUNDLE-1, DH-E-BUNDLE-2 | test/driver gap | BUNDLE-1 needs a signed-out web setup command and a browser select command, not yet written; BUNDLE-2's scenario test passes only {origin}, with no `{signin}`, so a driver cannot sign in without a scenario-test change |

The suite drives these rows itself (`ccsDriven`): DH-E-LEXICAL-1 with `testdata/ccsdriver` (`lexical1`) over `testdata/composer-layer.yml`; DH-E-JOBS-5 with `testdata/ccsdriver` (`jobs5`, a plan phase and an approve phase, each signed in with the launch link) over `testdata/jobs5-layer.yml` (the signed-in route, the file tools, the persistent shell and `sandbox.policy` `defaultMode: workspace-write`, which plan mode clamps to read-only); DH-E-UICONV-6 with `testdata/ccsdriver` (`uiconv6`: the same plan and approve phases, then a rest phase on the approve phase's cookie that answers a timed question late and twice, and drives the goal dock from two tabs, including a stale edit) over `testdata/uiconv6-layer.yml` (the JOBS-5 layer plus `tool.ask-user`). DH-E-LEXICAL-1 in Firefox runs the same `lexical1` mode with `-engine firefox` (WebDriver over Marionette; the input method is driven through `nsITextInputProcessor`, Firefox's own IME composition API) in the pinned Firefox 140.0.2 that the suite downloads when `DSH_FIREFOX` is unset (`ccsFirefox`), so it needs no operator machine. The suite's pinned browsers (Firefox 140.0.2 and Chrome for Testing 158.0.8127.88) are checked against SHA-256 digests committed in the suite (`ccsFirefoxSHA256` from Mozilla's `SHA256SUMS`, `ccsCfTSHA256`) before they are cached, and again from the cache on every run; a mismatch is downloaded again or refused, never unpacked or run, and each run unpacks the verified bytes into its own temp dir. `nsITextInputProcessor` (`beginInputTransactionForTests`) is Gecko's test-only synthetic input method: a pass of that walk, once recorded, would prove only that the composer handles Gecko's composition events, not an operating-system input method. The DH-E-LEXICAL-1 item of the Firefox checklist above, walked by hand with an OS input method such as Pinyin, stays the OS-IME proof; the automated walk does not replace it.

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

No impl.md step of DH-S-48 is ticked: 48.1 to 48.15 are run by Stages 10.2 to 10.5 once the entry is met. Stage 10.3's runner and the scenario test of every Stage 10.3 row are written (table above): steps 48.6 and 48.7, 48.8 (`TestRemoteImageOnlyOnClick`, `TestQuestionPlanGoalFromPage`, `TestPlanModeStopsWrites`), 48.10 (`TestSearchExportCopy`, `TestOnlyModelRequestLeaves`) and DH-E-JOBS-6 of step 48.1 (`TestZonedScheduleOnCleanWindows`); the 48.9 rows reuse the DH-S-16 tests of `bundle_preset_scenario_test.go`. Written is not run: none of these rows has run (`## Scenarios`), and no step is ticked before its rows pass.

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |

## Scenarios

No DH-S-48 scenario has run: none may start before the entry is met. Stage 10.2's rows (steps 48.1 to 48.5) and Stage 10.3's rows (DH-E-JOBS-6 of 48.1, then 48.6 to 48.10) are listed in step order with the half each runs on: `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run $DSH_ACCEPTANCE_RUN` runs a step's rows of one lane (`acceptance.S48Scenarios`). Each Stage 10.2 row's preflight checks its host, its credential, `release-candidate` (`DSH_BIN`'s SHA-256 equal to the `exe-sha256` that `harness-gate rc-preflight` recorded in the `dsh-rc.manifest` beside it for the `DSH_RELEASE_TAG` version, then its `--version` printing that version, as for the Stage 10.4 rows above), `chromium` (the pinned `DSH_BROWSER`) for a browser row and `clean-vm` for UTIL-3, which runs on the clean Windows VM only. JOBS-6 is in 48.1 as impl.md lists it; it is Stage 10.3's row (`s48ChatScenarios`), with the preflight of the Stage 10.3 table above (`release-candidate`, `clean-vm`), and runs on the clean Windows VM only. Every Linux and Windows row reads `not run (entry refused)`; ELECTRONBUILDER-1's macOS row and the Safari halves of Stage 10.3 read `not run (macos-return-stage)` (D-2).

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-ELECTRONBUILDER-1 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-BUNDLE-4 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-BUNDLE-4 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-UTIL-3 | Windows | acceptance | required | E7 clean Windows VM; none | | not run (entry refused) | |
| DH-E-JOBS-6 | Windows | acceptance | required | E1, E7 clean Windows VM; none | | not run (entry refused) | |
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
| DH-E-UICHAT-1 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-1 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-1 | Safari | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-LEXICAL-1 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-LEXICAL-1 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-LEXICAL-1 | Safari | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-UICHAT-2 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-2 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-2 | Safari | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-UICHAT-3 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-3 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-4 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-UICHAT-4 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-UICONV-3 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-UICONV-3 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-UICONV-6 | Linux (WSL) | acceptance | required | E2, E5; claude-session | | not run (entry refused) | |
| DH-E-UICONV-6 | Windows | acceptance | required | E1, E5; claude-session | | not run (entry refused) | |
| DH-E-JOBS-5 | Linux (WSL) | acceptance | required | E2, E5; claude-session | | not run (entry refused) | |
| DH-E-JOBS-5 | Windows | acceptance | required | E1, E5; claude-session | | not run (entry refused) | |
| DH-E-BUNDLE-1 | Linux (WSL) | acceptance | required | E2, E5; claude-session | | not run (entry refused) | |
| DH-E-BUNDLE-1 | Windows | acceptance | required | E1, E5; claude-session | | not run (entry refused) | |
| DH-E-BUNDLE-2 | Linux (WSL) | acceptance | required | E2, E5; claude-session | | not run (entry refused) | |
| DH-E-BUNDLE-2 | Windows | acceptance | required | E1, E5; claude-session | | not run (entry refused) | |
| DH-E-VIEW-6 | Linux (WSL) | acceptance | required | E2, E5; none | | not run (entry refused) | |
| DH-E-VIEW-6 | Windows | acceptance | required | E1, E5; none | | not run (entry refused) | |
| DH-E-LLM-5 | Linux (WSL) | acceptance | required | E2, E5; claude-session | | not run (entry refused) | |
| DH-E-LLM-5 | Windows | acceptance | required | E1, E5; claude-session | | not run (entry refused) | |

## ClosureRecord

Stage 10.5 (M4-DOD-3, M4-SL-3). One row per `acceptance.S48Rows` row (the Linux half on the WSL lane, the
Windows half on the Windows lane): 74 required rows. Four rows are excluded (D-2, M4-C-3): the macOS row of
DH-E-ELECTRONBUILDER-1 and the Safari halves of DH-E-UICHAT-1, DH-E-LEXICAL-1 and DH-E-UICHAT-2 (OS
`macOS (Safari)`), which read only `not run (macos-return-stage)`. `closure.S48Ready` reads this table:
DH-S-48 is `closed` only when all 74 required rows read `pass` from a real run with its run id and commit; a
failed, preflight-failed (`fail (preflight: <service>)`) or unrun row keeps it open, and a real-model row
whose run id names an `llm/replay` run, or that records credential `none`, is rejected as a replay pass
(M4-C-20). The Firefox checklist below closes no row. `closure.ReadStageStates` counts DH-S-48 closed only
when this table holds, whatever the status line says; until then M4-SL-3 and the M4 milestone stay open and
`built-through` is not raised to DH-S-48.

No row has passed: every scored run is refused at gate `entry` (see "Entry confirmation"), so each of the 74
required rows reads `not run (entry refused)` and DH-S-48 stays open. `TestDHS48ClosureNeedsEveryRequiredRow`
(`tools/harness-gate/closure`) holds the golden fixture `testdata/dhs48_closure/closed/DH-S-48.md` (every
required row `pass`) closed, a copy of it in `t.TempDir()` with one Chromium row `fail` open, and this
committed record open. `harness-gate ready|close --story harness:DSH-M4 --stage DH-S-48 --root <repo>` runs
the same check from the command line; `TestCloseCommandDHS48` (`tools/harness-gate`) shows the golden fixture
closing (exit 0), the copy with a failed row refused (exit 1, `closed-but-not-ready`), and this record refused
(exit 1, `not-yet-closed`). The commands run and their results are under "Stage 10.5 closure validation".

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-ELECTRONBUILDER-1 | 48.1 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-BUNDLE-4 | 48.1 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-BUNDLE-4 | 48.1 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UTIL-3 | 48.1 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-JOBS-6 | 48.1 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-1 | 48.2 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-1 | 48.2 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-2 | 48.2 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-2 | 48.2 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-4 | 48.3 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-4 | 48.3 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-GOUISTACK-4 | 48.3 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-GOUISTACK-4 | 48.3 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICONV-2 | 48.4 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICONV-2 | 48.4 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-GOUISTACK-3 | 48.4 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-GOUISTACK-3 | 48.4 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICORE-4 | 48.5 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICORE-4 | 48.5 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UIKIT-3 | 48.5 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UIKIT-3 | 48.5 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-1 | 48.6 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-1 | 48.6 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-1 | 48.6 | macOS (Safari) | -- | -- | -- | not run (macos-return-stage) |
| DH-E-LEXICAL-1 | 48.6 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-LEXICAL-1 | 48.6 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-LEXICAL-1 | 48.6 | macOS (Safari) | -- | -- | -- | not run (macos-return-stage) |
| DH-E-UICHAT-2 | 48.7 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-2 | 48.7 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-2 | 48.7 | macOS (Safari) | -- | -- | -- | not run (macos-return-stage) |
| DH-E-UICHAT-3 | 48.7 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-3 | 48.7 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-4 | 48.7 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICHAT-4 | 48.7 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICONV-3 | 48.8 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UICONV-3 | 48.8 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UICONV-6 | 48.8 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-UICONV-6 | 48.8 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-JOBS-5 | 48.8 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-JOBS-5 | 48.8 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-BUNDLE-1 | 48.9 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-BUNDLE-1 | 48.9 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-BUNDLE-2 | 48.9 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-BUNDLE-2 | 48.9 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-VIEW-6 | 48.10 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-VIEW-6 | 48.10 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-LLM-5 | 48.10 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-LLM-5 | 48.10 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-UISIDE-2 | 48.11 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UISIDE-2 | 48.11 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UISIDE-5 | 48.11 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UISIDE-5 | 48.11 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-API-4 | 48.11 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-API-4 | 48.11 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UISIDE-3 | 48.12 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UISIDE-3 | 48.12 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-API-3 | 48.12 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-API-3 | 48.12 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-EXEC-9 | 48.12 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-EXEC-9 | 48.12 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-API-5 | 48.12 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-API-5 | 48.12 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UISET-6 | 48.13 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-UISET-6 | 48.13 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-HOST-6 | 48.13 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-HOST-6 | 48.13 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UIWORK-1 | 48.14 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-UIWORK-1 | 48.14 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-UIWORK-3 | 48.14 | Linux (WSL) | none | -- | -- | not run (entry refused) |
| DH-E-UIWORK-3 | 48.14 | Windows | none | -- | -- | not run (entry refused) |
| DH-E-UIWORK-4 | 48.14 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-UIWORK-4 | 48.14 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-UIWORK-5 | 48.14 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-UIWORK-5 | 48.14 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-FS-6 | 48.14 | Linux (WSL) | claude-session | -- | -- | not run (entry refused) |
| DH-E-FS-6 | 48.14 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-WEBAPP-6 | 48.15 | Windows | claude-session | -- | -- | not run (entry refused) |
| DH-E-UICONV-7 | 48.15 | Windows | none | -- | -- | not run (entry refused) |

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
Three sets of checks are recorded, each at its own commit: the Stage 10.1 bootstrap at 9cc274ff (this subsection, "Exact tests and commands" and "Results"), Stage 10.2 at e3da6b93, rerun at the committed branch head 19b664c8 with the same source ("Stage 10.2 at the committed branch head" under "Exact tests and commands"), and the Stage 10.4 runner at f9db8db6 ("Stage 10.4 runner validation" below). A result is never carried from one to another. Stage 10.5 (closure and enabling table) has its own source, commands and results, recorded under "Stage 10.5 closure validation" below.

Stage 10.2: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-release-candidate-shell-and-page-policy-scenarios` at e3da6b933f7327ed2bc3c0977d0dd8ee59ee032e, a clean tree (`git status --short` empty). It is the merge of main 06bd4b14 (7e5b8dab) plus two review fixes (1886b029, e3da6b93). The commit that adds this record's revision changes only this file, so its source is e3da6b93's. The Stage 10.2 commands were rerun at ea1e5387, whose diff from e3da6b93 is this file only, and gave the same results (table below). They were rerun again at the committed branch head 19b664c8bbd3ed574b23ebb1578dc64a1224f624 (clean tree), on 2026-12-07; `git diff --stat e3da6b93 19b664c8` touches only this file and `tools/harness-gate/README.md`, so no Go source differs from e3da6b93, and the results were the same (table below). The commit that adds this sentence changes only this file. The 7e5b8dab merge on its own is not evidence: the test results here come from e3da6b93 and later commits, after the two review fixes repaired that merge.

Stage 10.1 bootstrap: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-release-candidate-acceptance-preflight` at 9cc274ff (unmerged; main is 78cb9770). Every command and result below ran at 9cc274ff. `harness-gate` built with Go 1.27.4 (`go -C tools/harness-gate build`; the WSL copy cross-compiled with `GOOS=linux CGO_ENABLED=0`). No dsh candidate exists, so no candidate build identity is recorded.

Stage 10.3 iteration 1 (runner rows, 48.6 scenario tests): branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-composer-chat-and-conversation-scenarios` on main a478eafb, committed as b08c11a7. Stage 10.3 iteration 2 (release-candidate binding, 48.7 scenario tests, stricter 48.6 checks): the same branch at b08c11a7 plus its working tree, before its commit; its commands are under "Stage 10.3 commands" below, apart from the 9cc274ff table. Stage 10.3 iteration 3 (the 48.8, 48.10 and DH-E-JOBS-6 scenario tests; the host-kill, host-order, storage and CSP checks of 48.7): the same branch at 8055e9b8 plus its working tree, committed as c6b66f97; its commands are under "Stage 10.3 iteration 3 commands". Stage 10.3 iteration 4 (the DH-E-JOBS-5 log check against the product's tool names and shell results): the same branch at c6b66f97 plus its working tree, before its commit; its commands are under "Stage 10.3 iteration 4 commands". Stage 10.3 iteration 5 (prompt and question-answer sources, suffixed shell results, a required JOBS-5 shell attempt, staged-file cleanup, redirect-target egress, archive entries and the copied transcript): the same branch plus its working tree, before its commit; its commands are under "Stage 10.3 iteration 5 commands". Stage 10.3 iteration 6 (the exact DH-E-VIEW-6 transcript and the command's export envelope): the same branch at 5ff4d647 plus its working tree, before its commit; its commands are under "Stage 10.3 iteration 6 commands".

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

#### Stage 10.3 commands
Run on b08c11a7 plus the iteration-2 working tree, on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`). These are unit tests of the runner and of the scenarios' checks; no scenario ran (each skips, naming `DSH_BIN`, `DSH_BROWSER` and its operator inputs as unset).

| Command | Result |
| --- | --- |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | exit 0 in 7m11s: `PASS gofmt`, `PASS vet` (vet baseline 0 new, 189 known), `PASSED all 2 gates` |
| `go -C tools/harness-gate test ./acceptance/ ./publish/` | ok (both packages) |
| `go -C tools/harness-gate test . -run 'S48\|S39Acceptance\|S39Runner\|S39Record\|RCPreflight'` | ok (historical: this iteration's own candidate binding and its test were removed at the merge repair below; the Stage 10.3 rows now use only main's `release-candidate` preflight, `DSH_RELEASE_TAG` and the `dsh-rc.manifest` of `rc-preflight`, proved by `TestS48ChatRowsRunOnlyTheReleaseCandidate`) |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | exit 0 |
| `go -C src/harness test -tags scenario -run 'TestComposerMisses\|TestPromptsHolding\|TestUichat\|TestSentAttachments' ./internal/testkit/scenarios/` | ok (the 48.6 and 48.7 checks, with their negative cases) |
| `go -C src/harness test -tags scenario -run 'TestSendQueueStopResend\|TestAttachmentChips\|TestCredentialMaskedEverywhere' -v ./internal/testkit/scenarios/` | ok; the three scenarios record `skipped` (inputs unset), as expected before the entry |

#### Stage 10.3 iteration 3 commands
Run on 8055e9b8 plus the iteration-3 working tree, on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`). Unit tests of the scenarios' checks only; no scenario ran.

| Command | Result |
| --- | --- |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | exit 0 in 2m13s: `PASS gofmt`, `PASS vet` (vet baseline 0 new, 189 known), `PASSED all 2 gates`; its first run caught one QG-5 finding (an image-server listener without its own `t.Cleanup`), fixed before this run |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | exit 0 |
| `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run 'TestUiconv\|TestPlan\|TestJobs6\|TestView6\|TestLlm5\|TestUichat\|TestSentAttachments\|TestStoredBlobs\|TestComposerMisses\|TestPromptsHolding'` | ok (the 48.6 to 48.10 and DH-E-JOBS-6 checks with their negative cases: a request before any click, a cookie, a contacted loopback, an unrefused write, a successful shell write, a missing review, a goal change out of order, a half-hour-wrong occurrence, a hit on the wrong event, a second omission, an idle listing, an identifying header, an item after the off-switch, a CSP violation, a host-order mismatch, a refused upload that left an object, a leaked removed reference) |
| `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -v -run 'TestRemoteImageOnlyOnClick\|TestPlanModeStopsWrites\|TestQuestionPlanGoalFromPage\|TestZonedScheduleOnCleanWindows\|TestSearchExportCopy\|TestOnlyModelRequestLeaves'` | ok; the six scenarios record `skipped` (inputs unset), as expected before the entry |
| `go -C tools/harness-gate test ./acceptance/ ./publish/ . -run 'S48\|SelectS48\|SelectStep\|S39AcceptanceCommandSelectsRows\|InstallCandidate\|Scenario\|Directive\|Index'` | `acceptance`, `publish` ok; root package FAIL in `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` only, on 20 files this branch does not touch (`s19_walks_scenario_test.go`, `ui/composer/composer_scenario_test.go`, ...); the same 20 at 8055e9b8 with no working-tree change, so it predates this stage; none of the Stage 10.3 files is listed |

#### Stage 10.3 iteration 4 commands
Run on c6b66f97 plus the iteration-4 working tree, on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`). Unit tests of the scenarios' checks only; no scenario ran. The DH-E-JOBS-5 and DH-E-UICONV-6 log check now sorts calls by the product's tool names (`write`, `edit`, `apply_patch`; `bash`, `pwsh`) and reads a shell call's structured result: a write the read-only sandbox stops exits non-zero without an error result (as `world/shellexec/tools` `plan_linux_test.go` and `plan_windows_test.go` show), which the iteration-3 check would have reported as a successful write.

| Command | Result |
| --- | --- |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | exit 0 |
| `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run 'TestUiconv\|TestPlan\|TestJobs6\|TestView6\|TestLlm5\|TestUichat\|TestSentAttachments\|TestStoredBlobs\|TestComposerMisses\|TestPromptsHolding'` | ok; `TestPlanLogMisses` adds a bash write stopped with exit 1 (passes), a bash write exiting 0, a shell result with no outcome, a persistent `pwsh` exiting 0 and an unrefused `apply_patch` (each caught), a plan/read-only denial of the shell (passes), and a `write_file` call that is no product write tool (no write attempted) |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | exit 0 in 3m41s: `PASS gofmt`, `PASS vet` (vet baseline 0 new, 189 known), `PASSED all 2 gates`; its first run flagged three `scenarioimport` findings (the scenario file imported `delegate/plan`, `world/fs/tools` and `world/shellexec/tools`; DH-D-UTIL-8), fixed by copying the names as literals before this run |

#### Stage 10.3 iteration 5 commands
Run on the iteration-4 commit plus the iteration-5 working tree, on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`). Unit tests of the scenarios' checks only; no scenario ran.

The checks changed in this iteration:
- Prompts are messages with source `user`; a question reply is matched by its `question/answered` message id and source `question-answer`.
- A shell result is read from the leading JSON of `Result.ModelText`, which is followed by its confinement, owner and limits lines.
- DH-E-JOBS-5 requires a shell write that was attempted in plan mode and failed.
- DH-E-UICHAT-3 hashes staged files and fails on any staged file still present once the host stops.
- DH-E-UICONV-3 records the redirect target on `DSH_SCENARIO_UICONV3_METADATA`.
- DH-E-VIEW-6 opens each manifest session's archive entry and checks it as a whole export (header, event count and sha256 in the trailer). It also compares the copied transcript with the session's messages below the stated cut.

| Command | Result |
| --- | --- |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` | exit 0 |
| `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run 'TestUiconv\|TestPlan\|TestJobs6\|TestView6\|TestLlm5\|TestUichat\|TestSentAttachments\|TestStoredBlobs\|TestComposerMisses\|TestPromptsHolding'` | ok. New negative cases, each caught:<br>- context, goal, answer and sourceless messages counted as prompts<br>- an answer sent as a prompt, or held by another reply<br>- no shell write attempted, or one that names another file<br>- a small refused upload left staged<br>- the redirect never followed<br>- the metadata address contacted and then refused<br>- a missing, truncated or altered child entry<br>- an arbitrary, wrong-session, lossy or over-cut transcript<br><br>Passing cases: a suffixed exit-1 shell result and a truncated-output notice |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | exit 0: `PASS gofmt`, `PASS vet` in 4m17s (vet baseline 0 new, 189 known), `PASSED all 2 gates` (2 of 14 gates; not a full gate pass) |

#### Stage 10.3 iteration 6 commands
Run on 5ff4d647 plus the iteration-6 working tree, on the dev workstation (go1.27.4 windows/amd64, `GOWORK=off`). Unit tests of the scenarios' checks only; no scenario ran.

What changed in DH-E-VIEW-6:
- **The copied transcript must be exact.** The scenario re-renders the session's committed events below the stated cut with `renderLog`. This follows `session/transcript`'s `logEvent` and `writeMessage`: every entry in seq order, including turns, tool calls, tool use and results in their fences, reasoning, images and the open-turn note. The copied section after its `Scope: log` line must match line by line. The first differing line is reported with its entry.
- **The command's export file must be a whole export of the session** (`exportValid`) before its events are compared with the download's.

| Command | Result |
| --- | --- |
| `go -C src/harness test -race -tags scenario ./internal/testkit/scenarios/ -run 'TestComposerMisses\|TestPromptsHolding\|TestUichat\|TestSentAttachments\|TestStoredBlobs\|TestUiconv\|TestPlan\|TestJobs6\|TestView6\|TestLlm5\|TestExportValid\|TestTranscriptMisses\|TestAnswer' -timeout 5m` | ok. `TestView6Misses` catches:<br>- swapped message bodies<br>- entries out of order<br>- omitted tool-result content<br>- a dropped tool-call entry<br>- changed tool-use arguments<br>- a missing open-turn note<br>- another scope<br>- a cut below what the transcript holds<br>- a command file without its trailer, with a wrong digest, or of another session<br><br>It passes an earlier cut with trailing space trimmed, and an origin on the scope line. |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | exit 0. `PASSED all 2 gates` (gofmt, vet); vet baseline: 0 new, 189 known. This is 2 of 14 gates, not a full gate pass. |

#### Stage 10.3 iteration 7 commands
Re-verification of the committed iteration-6 change at b8999d0e, with a clean working tree. Run on the same workstation with `GOWORK=off`. The scenario code did not change.

| Command | Result |
| --- | --- |
| `go -C src/harness test -race -tags scenario ./internal/testkit/scenarios/ -run '<the iteration-6 selector>' -timeout 5m` | ok (from the cache, valid because the sources are unchanged since the iteration-6 run) |
| `go -C src/harness build ./...` and `go -C tools/harness-gate build ./...` | both exit 0 |
| `git grep -nF 'ok := strings.Contains(sec, heading)'` | no matches. The substring transcript check is gone. |
| `git grep -nF 'exportValid(cli, sid)'` | `jobs_view_llm_scenario_test.go:532`. The command's export file is checked as a whole export. |

#### Stage 10.3 merge repair commands
The merge of main (Stage 10.4, #570) at c40c4044 had kept only this branch's `dhs48rows.go` and its tests, dropping Stage 10.4's rows, the `release-candidate` and `reference-runner` preflights and `CheckIdentify`, so `go vet` failed. The repair restores main's `dhs48rows.go`, keeps its `S48Scenario = S39Scenario` shape, builds `S48Scenarios` from the Stage 10.3 rows (`s48ChatScenarios`, whose Safari halves are `MacOS` and whose Firefox items are `S48Firefox`) followed by the Stage 10.4 rows (`s48WorkViewScenarios`), restores main's Stage 10.4 tests and the "Stage 10.4 rows" section above, and moves the Stage 10.3 step tests onto main's `selectStep`. Run on the same workstation, `GOWORK=off`, over c40c4044 plus that change, before its commit.

| Command | Result |
| --- | --- |
| `go -C tools/harness-gate vet ./...` and `go -C tools/harness-gate vet -tags e2e ./...` | both exit 0 (c40c4044 alone: `acceptance/dhs48.go:130: undefined: ServiceReleaseCandidate`) |
| `go -C tools/harness-gate test ./acceptance/` | ok |
| `go -C tools/harness-gate test . -run 'S48\|S39Acceptance\|S39Runner\|S32Scenarios\|RCPreflight\|S32Util4'` | ok: the Stage 10.4 tests (`TestS48AcceptanceCommandSelectsStep`, `TestS48RunnerRecordsCandidateAndReferenceRunner`, `TestS48IdentityComesFromThePassingCheck`, `TestS48RunnerAdmitsItsOwnStageRequirement`) and the Stage 10.3 tests (`TestS48AcceptanceCommandSelectsChatRows`, `TestS48RunnerRecordsPreflightFailure`, `TestS48RecordHasChatRunnerRows`, `TestS48ChatRowsRunOnlyTheReleaseCandidate`) all PASS |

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

### Stage 10.5 closure validation
Source: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-m4-closure-and-enabling-table`. It was run at 6b070b736900b433ad0e9af9cbd7e11fd192a690 (Stage 10.5 iteration 1, on main 1a830ee4) plus the iteration 2 working tree, before its commit. That tree holds the `ready|close` dispatch for DH-S-48, the shared step check and this subsection. That tree was committed as b821fb8981a86dcaba9b96814d523225b953ef7d. At b821fb89, with a clean tree, the build, the vet of the changed packages, the two `go test` rows below and `harness-trace verify` were rerun on 2026-12-07 with the same results. The tests were served from Go's test cache, which confirms the committed Go source is the tree tested here. The commit that adds this sentence changes only this file. Every check ran on the dev workstation: Windows NT 10.0.28000, go1.27.4 windows/amd64, `GOWORK=off`. No dsh candidate exists, so the record has no candidate build identity, and no scenario row ran.

| Command | What it covers | Result |
| --- | --- | --- |
| `go -C tools/harness-gate build ./...` | build | exit 0 |
| `go -C tools/harness-gate vet . ./closure/ ./acceptance/` and `gofmt -l` on the changed files | vet and format of the changed packages | exit 0; no file listed |
| `go -C tools/harness-gate test ./closure/ ./acceptance/` | unit: `TestDHS48ClosureNeedsEveryRequiredRow` (the golden fixture closed, a `t.TempDir()` copy with one Chromium row `fail` open, this record open), `TestFeatureWithoutPassStaysDisabled`, `TestS48FeaturesCoverEveryScenario` and `TestS48CommittedFeatureRows`, which cover the regenerated enabling rows, a feature passing only on Linux (enabled on Linux, disabled on Windows and macOS), and a passing row at the wrong step (`48.999`) or no step disabling its feature, and the existing S39 closure tests after the step check moved into `stepBlockers` | ok, both packages |
| `go -C tools/harness-gate test . -run '^(TestCloseCommandDHS48\|TestStageClosure\|TestRecords\|TestS48\|TestDHS48\|TestM4)'` | integration through the command: `TestCloseCommandDHS48` (`ready` and `close` exit 0 on the golden fixture, exit 1 `closed-but-not-ready` on the copy with the DH-E-UIKIT-3 Windows row `fail`, exit 1 `not-yet-closed` on this record, exit 2 for `--built` or another stage, exit 1 `record-unreadable` for a missing record) and the existing M2/M3 `ready`/`close` tests | ok |
| `go -C tools/harness-trace run . verify` (M4-DOD-10) | trace fragments and acceptance index | exit 0: `verify: PASS`, units 3677 with a disposition 3677 (100.0%), no orphan or unresolved id. Three tech-debt WARNs (platform-limit 100, scope-boundary 281, unresolved 5) were carried forward from before this stage |
| `harness-gate ready --story harness:DSH-M4 --stage DH-S-48 --root ../..` | this record, read-only | exit 1: `NOT READY, 74 blockers`, one per required row (`not run (entry refused)`) |
| `harness-gate close --story harness:DSH-M4 --stage DH-S-48 --root ../..` | this record, read-only | exit 1: `REFUSED not-yet-closed, 75 blockers` (the 74 rows plus the `open` status line) |
| `harness-gate entry --story harness:DSH-M4 --stage DH-S-48 --scored --root ../..` | the live entry, read-only | exit 1: refused with the same 10 blockers as Stage 10.4 |
| `go -C tools/harness-gate run . --root ../.. --through vet` (the required build gate) | gofmt and vet of every module | exit 0 in 3m56s: `PASS gofmt`, `PASS vet` (vet baseline 0 new, 181 known), `PASSED all 2 gates`, and the tool's own line `--through vet ran 2 of 14 gates; this is not a full gate pass` |

The vet gate is a partial gate: it runs 2 of the 14 gates. Full-gate evidence is outstanding and is not claimed. `go -C tools/harness-gate test . -run '^TestAuthoredScenariosAreIndexedAndCompileButDoNotRun$'` failed on that run because two tests then authored DH-E-JOBS-6: `jobs_view_llm_scenario_test.go` (`TestZonedScheduleOnCleanWindows`) and `rc_zone_scenario_test.go` (`TestZonedScheduleWithoutZoneDatabase`). #593 (merge a8f6f09c) resolved it by removing the directive from `TestZonedScheduleWithoutZoneDatabase`; `TestZonedScheduleOnCleanWindows` is the one author. The test and `harness-gate preflight` pass after it (see "Stage 10.5 JOBS-6 follow-up commands"). `TestGuardedBatch279PreflightAndACL` and `TestPreflightSubcommand` are baseline failures, the same as at Stage 10.4. The whole root package was not run.

Result: the closure check, the command and the enabling generator pass their tests, and the Stage 10.5 godog suite passes on local fixtures (see "Stage 10.5 godog suite (local fixture evidence)"). DH-S-48 stays `open` with 0 of 74 required rows `pass`, so `built-through` is not raised and M4-SL-3 stays open.

#### Stage 10.5 JOBS-6 follow-up commands
Source: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-m4-closure-and-enabling-table-e2e` at 45ae00d2 (a merge of main that contains #593) plus its iteration 2 working tree, which holds the comment and doc changes of the DH-E-JOBS-6 follow-ups (see "Open items"), before its commit. It ran on the same workstation, with `GOWORK=off` for the tools modules. No directive changed. `git grep -n '//dsh:scenario DH-E-JOBS-6' -- src` lists one line: `jobs_view_llm_scenario_test.go:106`.

| Command | What it covers | Result |
| --- | --- | --- |
| `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/` and `gofmt -l` on that directory | the comment-only edits to `rc_cleanvm_test.go`, `rc_shell_test.go`, `rc_shell_check_test.go` and `jobs_view_llm_scenario_test.go` | exit 0; no file listed |
| `go -C src/harness test -tags scenario ./internal/testkit/scenarios/ -run 'TestRCZone\|TestJobs6\|TestRCSeqs\|TestZonedSchedule' -v` | the clean-VM transport, the zone reference and the JOBS-6 checks | ok. `TestJobs6Next`, `TestJobs6Misses`, `TestRCSeqsCatchOmissions`, `TestRCZoneScenariosRunOnTheCleanVM` and `TestRCZoneReference` pass. The two live tests, `TestZonedScheduleOnCleanWindows` and `TestZonedScheduleWithoutZoneDatabase`, skip because `DSH_CLEAN_VM_WIN` is unset (the operator-machine gap above) |
| `go -C tools/harness-gate test . -run '^TestAuthoredScenariosAreIndexedAndCompileButDoNotRun$'` | `scenario-index`: one test per ID | ok |
| `go -C tools/harness-gate run . preflight --root ../..` | the preflight gate | exit 0: `harness-gate preflight: passed; 0 required scenarios` |
| `go -C tools/harness-trace run . verify` | the edited DH-E-JOBS-6 **When** in `jobs-schedule-goal-plan.md` | exit 0: `verify: PASS`, the same three tech-debt WARNs |

#### Stage 10.5 godog suite (local fixture evidence)
This is the run of this stage's E2E deliverable: `tools/harness-gate/test/e2e/harness-DSH-M4/ui_and_release_candidate_acceptance_m4_closure_and_enabling_table.feature` and its `_test.go`. Source: branch `ws/harness-DSH-M4/phase-ui-and-release-candidate-acceptance-stage-m4-closure-and-enabling-table-e2e` at 9c9fb9beb991588d2ee3d1c78a09e2dc84b972ec, with a clean tree. It ran on 2026-12-07 on the same workstation (Windows NT 10.0.28000, go1.27.4 windows/amd64), with `GOWORK=off`. The suite builds `harness-gate` and `harness-trace` from that tree and runs them against the golden DH-S-48 fixture, temporary copies of it, a scratch copy of `docs/harness` and enabling-table inputs. It also reads this record and the trace fragments as committed at 9c9fb9be.

This is local fixture evidence. It is not a live DH-S-48 row run: no release candidate, browser, lab machine or `harness-gate acceptance` run was involved. It fills no row of `## Scenarios`, and DH-S-48 stays `open`.

| Command | What it covers | Result |
| --- | --- | --- |
| `go -C tools/harness-gate test -tags e2e ./test/e2e/harness-DSH-M4/ -run '^TestE2E_ui_and_release_candidate_acceptance_m4_closure_and_enabling_table$' -count=1 -v` | 6 scenarios (3 of them outlines), 11 runs, 71 steps. They prove the 3 acceptance scenarios of Stage 10.5 (below) | ok: `11 scenarios (11 passed)`, `71 steps (71 passed)`, `--- PASS` in 60.2s (61.1s for the package, including the two `go build` runs) |

What each scenario proves:

| Acceptance scenario | Feature scenarios | What passed |
| --- | --- | --- |
| Closure needs every required row (M4-DOD-3, M4-SL-3) | "Closure needs every required row"; "Any one required Chromium row that is not pass keeps DH-S-48 open" (3 runs: Linux `DH-E-UICHAT-1` `fail (preflight: chromium)`, Windows `DH-E-WEBAPP-1` `fail`, Linux `DH-E-UIWORK-3` `not run (entry refused)`); "The committed DH-S-48 record stays open until every required row passes" | The golden fixture (74 required `pass` rows, 4 macOS or Safari rows) is closed, and `harness-gate close` exits 0 with `closed at 0123abcd`. When any one required row is not `pass`, the record is `open` with one blocker that names the row, platform, reason and M4-DOD-3, and `close` exits 1 with `closed-but-not-ready`. This record (78 rows) is open, which agrees with its rows, the acceptance index's stage status and `harness-gate close` |
| Trace verify clean (M4-DOD-10) | "Trace verify clean"; "An orphan or unresolved trace id is reported by harness-trace verify" (2 runs: the orphan unit `UP-PKG-e2e.orphan.48` and the undefined link `DH-D-SESSION-404`) | `harness-trace verify` exits 0 with `verify: PASS` on the committed tree. It reports no failed or open category, every unit has a disposition, and trace-tests reports nothing missing. The DH-S-48 scenarios of the acceptance index equal the ClosureRecord catalogue. On the scratch copy, each defect makes verify exit 1 with `verify: FAIL` and names the bad ID |
| Feature without a pass stays disabled (M4-I-10) | "Feature without a pass stays disabled" (3 runs: the settings pages with Windows `fail (preflight: chromium)`, work views with no Windows rows, chat with `not run (entry refused)`) | Each feature is enabled on Linux. It is disabled on Windows, naming its blocking rows and `DH-S-48 open`, and disabled on macOS for `D-2`. No line outside that feature's rows changes |

Cleanup: every scenario writes its fixture copies and scratch repositories under `os.MkdirTemp` directories (`%TEMP%\dhs48-e2e-*`), and the suite's `After` hook removes them. The two built binaries go under the test's `t.TempDir()`, which Go removes when the test ends. The suite writes nothing in the repository. After the run, `git status --short` was empty and the run left no `dhs48-e2e-*` directory under `%TEMP%`. Two such directories there were dated 11:11, before this run, and were not this run's.

### Manual checks
None against an impl.md step. The bootstrap's one check (`gh release list`) is under "Bootstrap checks".

### Cleanup evidence
`rc-preflight` without a candidate writes nothing. With a candidate and no `--dir`, it removes its temporary install directory when the checksum, extraction or version check fails (`TestRCPreflightTempDirCleanup`). The temporary `harness-gate` binaries (`%TEMP%\hg48.exe`, `/tmp/hg48` under WSL) were removed after the runs. The `git archive 06bd4b14` export used for the Stage 10.2 baseline comparison (`%TEMP%\dhs48-main-06bd4b14`) was removed after it was tested. The Stage 10.5 command check's temporary binary (`%TEMP%\hg105.exe`) was removed after the run; `TestCloseCommandDHS48` writes its fixture copies only under `t.TempDir()`. The Stage 10.5 godog suite removes its `%TEMP%\dhs48-e2e-*` scratch directories in its `After` hook and its built binaries with `t.TempDir()` (see "Stage 10.5 godog suite (local fixture evidence)").

### Open items
- Stage 10.5 (closure and enabling table): the ClosureRecord, the `ready|close` command for DH-S-48 and the enabling generator are in place. DH-S-48 stays `open`, `built-through` stays below DH-S-48 and M4-SL-3 stays open until the live runs fill every required row with `pass`. When that happens: rerun `harness-gate close --story harness:DSH-M4 --stage DH-S-48`, rerun `closure.RegenerateS48Features` on the enabling table, raise `built-through`, and mark M4-SL-3. The DH-E-JOBS-6 double binding is resolved (#593; last item); full-gate evidence is still not claimed. A DSH-M4 `milestone` rule needs M4's closure.md deliverables and held-open tables, which are outside this stage.
- Entry: waits for DH-S-40..DH-S-47 built (with the guarded rows of 42.8, 43.9, 46.7), DH-S-39 closed and DH-S-22 closed (22.12).
- Preflights: wait for `DSH_BROWSER`, `DSH_FIREFOX` and `DSH_CLEAN_VM_WIN` on the provided machines.
- Candidate install: waits for the 46.4 release (parked, `live-release-steps`); then each machine records its tag, archive, SHA-256 and version under "Release candidate" (the clean Windows VM's row from `rc-preflight --lane win` on the Windows host, once `DSH_CLEAN_VM_WIN` names a provisioned VM).
- Steps 48.1 to 48.5 (Stage 10.2): rows and Firefox checklist above read `not run (entry refused)`; after the entry and the 46.4 candidate, `harness-gate acceptance --stage DH-S-48 --step 48.<n>` runs each lane's rows in Chromium (`DSH_BROWSER`) and a tester walks the Firefox checklist. The scenario tests of UTIL-3, WEBAPP-1, WEBAPP-2, WEBAPP-4, GOUISTACK-4, GOUISTACK-3, UICORE-4 and UIKIT-3 are in `src/harness/internal/testkit/scenarios/rc_*_scenario_test.go` (JOBS-6, listed under 48.1, is Stage 10.3's row: `TestZonedScheduleOnCleanWindows`); each browser row's walk is the operator's driver `DSH_SCENARIO_<ID>_UI` (and `_SEED` where a replayed session is needed), which the provided machines must supply. GOUISTACK-4's Edge run has no preflight; only its Chromium row is recorded. Operator decision (2026-12-06): this stage's runner, scenarios and checklist merge now with these rows recorded as not run; the live Chromium runs and the Firefox walk happen once the entry, the 46.4 candidate and the provided machines are ready. The PR review approved the own-stage admission exemption (now main's `PreflightAt`, which also admits BUNDLE-4 and UICONV-2) and the clean-VM ssh/scp transport as they are.
- Clean VM (UTIL-3): run from the Windows controller, the scenario ships `DSH_BIN` and its own test binary to the VM named by `DSH_CLEAN_VM_WIN` (scp, certutil SHA-256 checked), runs itself there with `DSH_BIN` the VM's copy, and reports the VM's `--- PASS` (`rc_cleanvm_test.go`); the no-Go/no-`ZONEINFO` guard and every assertion run on the VM. DH-E-JOBS-6 also runs on that VM, but through its own test `TestZonedScheduleOnCleanWindows` and the operator's `DSH_SCENARIO_JOBS6_RUN`, not `rc_cleanvm_test.go`. The VM's directory is removed even after the scenario's context ends (a timeout or cancellation). The removal is one of the scenario's cleanups (`S.Cleanup`, registered by `rcOnCleanVMVia`), which `scenario.Run` waits for after the body has ended, including a body ended by its deadline, and before it writes the row. The removal runs on its own context, bounded by `rcVMCleanup`; the step's error keeps the cancellation, and a failed removal fails the row.
- Stream completeness (WEBAPP-2 resume, GOUISTACK-4 cuts): the seqs a tab's stream delivered are compared with the session's persisted log past the `#stream-cursor data-after` the tab was drawn with (`rcSeqs`), the page's real resume point (host/stream `Resume`): no missing start, gap, repeat, unpersisted seq or (when the turn closed) missing end. The drivers report that `after`; GOUISTACK-4's driver also reports its `session` and writes the cuts once the last cut's turn closed. WEBAPP-2's crash kills the candidate's pid from its runtime record, not the terminal host (`rcCrash`).
- Zone source (UTIL-3, JOBS-6): the candidate surfaces no diagnostic naming the embedded zone data (`caltime.ZoneDataSource`); both rows fail on that assertion until the product prints it. Operator decision (2026-12-06): wait until a product workstream wires it in; the assertion stays as it is.
- The live runs of the Stage 10.3 rows (48.6 to 48.10 and DH-E-JOBS-6) and of the Stage 10.4 rows (48.11 to 48.15, listed above, not run), and closure (Stage 10.5): after the entry is met.
- Stage 10.3: every scenario row is authored (table above). Every row of `## Scenarios` above runs on the provided machines against the release candidate its `release-candidate` preflight passed (`DSH_BIN`, `DSH_RELEASE_TAG`, the `dsh-rc.manifest` of `rc-preflight`) with the pinned Chromium and the signed-in `claude-code` route, and the Firefox checklist is walked. DH-E-JOBS-6 also needs `caltime.ZoneDataSource` reported by the host status; until it is, the row fails on its zone-data clause.
- Root `harness-gate` test `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` fails at 8055e9b8 on 20 files outside this stage; left to their owners.
- Stage 10.3: the `.github/workflows/harness-scenarios.yml` dispatch has no `stage: DH-S-48` matrix (e2e-scenarios.md Phase 16); this stage does not change CI.
- DH-E-JOBS-6 double author: resolved. The merge of main into Stage 10.2 left two `//dsh:scenario DH-E-JOBS-6` tests, `TestZonedScheduleWithoutZoneDatabase` (`rc_zone_scenario_test.go`, through `rc_cleanvm_test.go`) and `TestZonedScheduleOnCleanWindows` (`jobs_view_llm_scenario_test.go`, through `DSH_SCENARIO_JOBS6_RUN`), which failed the `scenario-index` gate. #593 (merged 2026-12-07, merge a8f6f09c) removed the directive from `TestZonedScheduleWithoutZoneDatabase` and kept its body. `TestZonedScheduleOnCleanWindows` is the one author, because the row is Stage 10.3's (`s48ChatScenarios`, implementation-plan step 48.8). The `rc_*` comments and the spec's DH-E-JOBS-6 **When** (the host's schedule route, `schedule.create`; `dsh` has no schedule command) now say the same. In the same merge, the Stage 10.2 test of 48.1's clean-VM preflight was renamed `TestS48RunnerRecordsCleanVMPreflightFailure`; main's Stage 10.3 test keeps `TestS48RunnerRecordsPreflightFailure`. The Stage 10.2 results above name it by its earlier name, and the merged runner has not been rerun.
- Decision (Stage 10.5 closure, for Stage 10.2, now complete): retain the untagged `TestZonedScheduleWithoutZoneDatabase`; do not delete it. Reasons:
  - It authors nothing. The `scenario-index` gate and the acceptance runner see only `TestZonedScheduleOnCleanWindows`. The runner selects tests by name (`acceptance.Plan.RunPattern`, `^(Test…)$`), so a recorded DH-S-48 run never runs the duplicate or writes its row.
  - It is the only in-repo body that drives the JOBS-6 path end to end on the clean VM: the half-hour Lord_Howe rule through the host's schedule route with no zone database. The scenario's test delegates that to the operator's `DSH_SCENARIO_JOBS6_RUN`. The duplicate is a reference for that command.
  - Its file belongs to #593, which this workstream was told not to edit.

  Cost carried: an unfiltered `go test -tags scenario` run still calls `scenario.Run` with ID DH-E-JOBS-6 in this test, so it writes a second, unrecorded JOBS-6 row (`skipped` without `DSH_CLEAN_VM_WIN`). Delete the test if a later change makes that row matter.
