# DH-S-27 evidence

Closure status: open

Evidence record of impl.md DH-S-27 for story `harness:DSH-M4`. Implementation-plan Stage 3.5 adds
the guarded batches of steps 27.8 and 27.9 to `harness-gate guarded` (`--batch 27.8`, `--batch 27.9`)
and to the lane scripts (`wsl.sh --guarded --batch 27.8`, `win.ps1 -Guarded -Batch 27.8|27.9`). DH-S-27
is **not** `built`. Neither batch has run on the evidence commit. Step 27.7 is open. The scenario tests of
all five batch scenarios are authored: `DH-E-FS-4`, `DH-E-VIEW-2` and `DH-E-SANDBOX-4` in Stage 3.5, and
`DH-E-CLI-1` and `DH-E-CLI-2` from DH-S-16, now run in a guarded scratch repository. `DH-E-VIEW-2` checks
`dsh store rebuild --verify` and the list row's view state. The CLI has neither yet (DH-D-STORE-6,
DH-ADR-VIEW-2), so the scenario fails at those steps, naming what is missing, until they land.

**Kind.** Build, P1. Entry: impl.md DH-S-27 entry line (DH-S-26 and DH-S-13 built; for step 27.8 also
DH-S-21 and DH-S-24).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 27.1 | DH-D-EXEC-5 pseudo-terminals | `0adc076a` | Stage 3.3 (#416); E2E suite `97fe972b` (#418) |
| 27.2 | DH-D-EXEC-6 host-side screen | `0adc076a` | Stage 3.3 |
| 27.3 | DH-D-EXEC-7 terminal sessions | `0adc076a` | Stage 3.3 |
| 27.4 | DH-D-EXEC-10 persistent `bash` and `pwsh` tools | `0adc076a` | Stage 3.3 |
| 27.5 | DH-D-SANDBOX-5 macOS Seatbelt backend | `8863393e` | Stage 3.4 (#430); E2E `246f8dbc` (#431) |
| 27.6 | DH-D-SANDBOX-6 Windows restricted token, journalled grants, consent, cleanup | `8863393e` | Stage 3.4 |
| 27.7 | DH-D-SANDBOX-7 network denial, home protection, tool endpoint per backend | | open |
| 27.8 | Guarded batch: `DH-E-FS-4`, `DH-E-CLI-1`, `DH-E-CLI-2`, `DH-E-VIEW-2` on Linux (WSL) and Windows | | runner support in Stage 3.5; not run |
| 27.9 | Guarded batch: `DH-E-SANDBOX-4` on a scratch Windows account | | runner support in Stage 3.5; not run |

## Scenarios

The guarded runner writes one row per scenario and lane into its run record. Batch 27.8 also writes the
macOS rows as `not run (macos-return-stage)`: D-2 excludes them, so they do not hold the stage open.

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-FS-4 | Linux (WSL) | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-FS-4 | Windows | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-FS-4 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-CLI-1 | Linux (WSL) | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-CLI-1 | Windows | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-CLI-1 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-CLI-2 | Linux (WSL) | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-CLI-2 | Windows | guarded | required | | | not run (batch 27.8 not run on the evidence commit) | |
| DH-E-CLI-2 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-VIEW-2 | Linux (WSL) | guarded | required | | | not run (batch 27.8 not run on the evidence commit; `dsh store rebuild` not in the CLI yet) | |
| DH-E-VIEW-2 | Windows | guarded | required | | | not run (batch 27.8 not run on the evidence commit; `dsh store rebuild` not in the CLI yet) | |
| DH-E-VIEW-2 | macOS | guarded | required | | | not run (macos-return-stage) | |
| DH-E-SANDBOX-4 | Windows | guarded | required | | | not run (scratch Windows account not provided) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| Jobs and terminals end with the host; no supervisor process | core sec. 6.3, host sec. 5.3 | as in impl.md sec. 9.1 | confirmed as is | owner (operator answer `dhs27-owner-default`: "Confirmed as written") | |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 27.9 | On Windows, list the ACL entries of a scratch workspace before preparation, after it, after a simulated crash and after `dsh sandbox cleanup` | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Not recorded yet. The guarded run record gives the source commit, and its build gate gives the `dsh`
build. Both are copied here when the batches run.

### Environment and fixture
- Batch 27.8: Linux (WSL) with the bubblewrap preflight of `wsl.sh`, and Windows (`win.ps1`). The runner
  gives each run a scratch temporary tree (TMPDIR, TMP, TEMP). Under it, each scenario makes its own
  scratch home and its scratch Git repositories (`scratchRepo` in
  `src/harness/internal/testkit/scenarios/scratch_repo_test.go`): the workspace of `DH-E-CLI-1`,
  `DH-E-CLI-2` and `DH-E-VIEW-2`, and the plain, `core.splitIndex` and git-lfs repositories of `DH-E-FS-4`,
  plus its non-repository directory (environment `scratch home and repository`). `DH-E-CLI-1` and
  `DH-E-CLI-2` start dsh on their terminal in that workspace (`startDshOnInteractiveTerminalIn`;
  `TestInteractiveTerminalRunsInItsDirectory` checks that the working directory reaches the binary through
  the console and terminal hosts).
- Batch 27.9: a scratch Windows account provided by the operator, in a non-elevated shell. The preflight
  runs `whoami /groups` and refuses a High or System integrity token. The two user directories are named
  in `DSH_SCENARIO_SANDBOX4_ROOTS` (environment `scratch Windows account`).

### Exact tests and commands
- `wsl.sh --guarded --batch 27.8 [--inputs FILE]`, which runs
  `harness-gate guarded --root ../.. --lane wsl --batch 27.8 --evidence <run record>`.
- `pwsh -File tools/harness-gate/lanes/win.ps1 -Guarded -Batch 27.8 [-Inputs FILE]`.
- `pwsh -File tools/harness-gate/lanes/win.ps1 -Guarded -Batch 27.9 -Inputs FILE`.
- Run records: `docs/stories/harness-DSH-M4/evidence/runs/DH-S-27-guarded-<step>-<lane>-<sha7>-<stamp>.txt`.
- `DSH_REQUIRE_SCENARIOS`: set by the runner to the IDs the batch plans on the lane.

### Run identifiers
None yet. Credential kind: `claude-session` for the real-model scenarios of both batches.

### Results
None yet. Every row above is `not run`, and the macOS rows are excluded (`not run (macos-return-stage)`).

### Manual checks
None yet (see the register).

### Cleanup evidence
How the comparisons are made. No batch has run yet, so this section has no results.
- Batch 27.8: `guardRepository` takes three hash listings when a scenario starts: the scratch repository's
  `.git`, its work tree and the scratch home. A scenario cleanup takes them again before `scenario.Run`
  removes the scratch directories, and logs both as `evidence:` lines, which the runner copies into the
  run record. The scenario fails if `.git` differs at all, or if a work-tree file that existed at the
  start changed or disappeared without being one the task changes (`README.md` in `DH-E-FS-4`). Added
  work-tree files and every scratch-home difference are listed as the run's own files. When `DH-E-VIEW-2`
  fails, `keepDatabase` copies the home's database files (`*.db*`, `*.sqlite*`) before the home is
  removed and logs their kept path as an `evidence:` line. `view2Fixture` registers it before the
  repository guard, so the copy runs after the guard's checks and a failure the guard finds also keeps
  the database. A copy that fails is a cleanup failure (`TestKeepDatabaseSurvivesAFailingScenario`, with
  a failing body and a failing guard).
- Batch 27.9: `DH-E-SANDBOX-4` compares `icacls` of W and X after `dsh sandbox cleanup` with the listing it
  took before step (1), and logs both. Step (5) first reads the file system of `DSH_SCENARIO_SANDBOX4_FAT`
  (an NTFS or ReFS fixture fails the scenario). It then requires the refusal diagnostic naming that file
  system, and an unchanged grant journal. Step (3) accepts from `pwsh` only the known .NET start failure
  (exit `0xE0434352` or a BCrypt error) or a FullLanguage run, under the restricted token. The runner also
  lists the ACL of each root in
  `DSH_SCENARIO_SANDBOX4_ROOTS` (`icacls <dir>`) before and after the scenario, and any difference fails
  the batch with `the ACL after the run differs from before`. The listing after a simulated crash is the
  manual check above (step (4) is pinned by `TestSandboxCleanupAfterKilledPreparer`).

### Open items
- `DH-E-VIEW-2` passes only once dsh has `dsh store rebuild --session <id> --verify` (DH-D-STORE-6;
  `sqlite.Store.Rebuild` has no command yet) and `session/list` rows carry their view state and `asOfSeq`
  (DH-ADR-VIEW-2). The scenario is authored and fails at those steps until then.
- `DH-E-SANDBOX-4` step (7), the run as an account without the right to change W's ACL, needs a second
  scratch account.
- Step 27.7 (DH-D-SANDBOX-7).
- Run batch 27.8 on the WSL and Windows lanes, and batch 27.9 on the scratch Windows account, on the
  evidence commit. The operator provides the account and triggers the lanes (operator answer
  `dhs27-lane-runs`).
- DH-S-27 stays `pending` in [enabling-table.md](enabling-table.md) until these are closed.
