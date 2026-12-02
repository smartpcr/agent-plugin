@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-terminal-and-windows-sandbox-guarded-batches @setup-inline
Feature: Terminal and Windows sandbox guarded batches
  Implementation-plan Stage 3.5 (impl.md DH-S-27 steps 27.8 and 27.9) adds two
  guarded batches to `harness-gate guarded --batch`: 27.8 runs DH-E-FS-4,
  DH-E-CLI-1, DH-E-CLI-2 and DH-E-VIEW-2 in a scratch home and scratch Git
  repository on the Linux (WSL) and Windows lanes, and 27.9 runs DH-E-SANDBOX-4
  on a scratch Windows account whose two user directories' access lists are
  listed before and after the run. The macOS rows of 27.8 are excluded by D-2.

  The guarded record itself is the operator-triggered lane run (real model,
  scratch account), run once per commit outside this suite. The acceptance
  scenario for 27.8 runs the real `harness-gate guarded --batch 27.8` on both
  lanes of the batch, end to end through its six gates, on a scratch commit of
  HEAD (a worktree; the user's repository is never edited) on which the DH-S-27
  entry line admits 27.8: the index built through DH-S-26, the files the
  scenario scan refuses on HEAD renamed out of it, and skipping stubs for indexed
  IDs without a test. The batch's four scenario tests are left UNCHANGED, so
  their own bodies run, each guarded by guardRepository (a sha256 listing of
  every file of the scratch repository's .git, its work tree with ignored files,
  and the home, before and after). They need the operator's lane inputs
  (TW_GUARDED_INPUTS_WSL, TW_GUARDED_INPUTS_WINDOWS: the file each lane's
  --inputs takes) and a signed-in route; without them the runner fails at its
  inputs gate and the scenario fails, naming what is missing.
  A separate runner integration scenario (not acceptance) replaces the four
  bodies with a bounded body under the same IDs and test names: the package's
  scratchRepo and guardRepository over a repository with an ignored file, and
  dsh status on the fresh home. It asserts the runner's dispatch, rows, scratch
  listings, per-test hash evidence and evidence record; a body that changes
  .git/config and an ignored file, asserting nothing itself, must be failed by
  the hash check alone and fail the batch. On HEAD itself the runner must stop
  at entry, starting no scenario. A development probe drives each scenario's
  claims keyless on the release dsh, on every lane the batch
  names, each on its own scratch home and scratch Git repository, over the
  replay route with real tool calls:
  DH-E-FS-4 edits, patches and writes with core.splitIndex on; DH-E-CLI-1 starts
  dsh web, sees it live in dsh status, kills it and reads the unclean stop;
  DH-E-CLI-2 is refused a write outside the workspace, parses every --json line
  and resumes with --session; DH-E-VIEW-2 kills a run mid-turn and reopens the
  session. For 27.9, a testhook dsh runs the real bash tool (Git for Windows'
  bash, as dsh resolves it) and the write tool under the restricted token over
  the granted roots, on a clean acceptance host (operator answer: acceptance and
  E2E runs of bash need a clean host). Bash must write both roots and be denied
  outside them. A separate development probe runs the same grant, run and
  cleanup with a native program in bash's place that checks its own token is
  restricted; it is evidence about the token, not acceptance. Windows runs
  natively; Linux (WSL) runs natively on Linux or through WSL from Windows. A
  lane this host cannot reach fails; nothing is skipped.

  # proof: service:linux-wsl, service:windows-host; deps: harness-gate built from tools/harness-gate per lane (natively, or in WSL from a git archive of the scratch commit), dsh built by its build gate, real git and git-lfs, the operator's lane inputs files (TW_GUARDED_INPUTS_WSL, TW_GUARDED_INPUTS_WINDOWS) and signed-in route, scratch homes and repositories made by the runner; operator triggers the batch
  Scenario: Guarded 27.8 leaves the user's repository untouched
    Given a scratch commit on which the DH-S-27 entry line admits step 27.8 with the batch's four scenario tests unchanged, over a scratch home and scratch Git repository per lane
    When `harness-gate guarded --batch 27.8` runs its four scenarios on each of Linux (WSL) and Windows
    Then each lane records a "passed" row per scenario with a before-and-after scratch listing whose only differences are the run's own files, and the user's repository is untouched
    And each lane's rows name the batch's environment "scratch home and repository"

  # proof: service:linux-wsl, service:windows-host (runner integration, not acceptance); deps: harness-gate built per lane, dsh built by its build gate, real git, scratch homes and repositories made by the runner
  @runner-integration
  Scenario: Runner integration: guarded 27.8 dispatches, records and fails bounded bodies
    Given a scratch commit on which the DH-S-27 entry line admits step 27.8 and each of the batch's four scenario tests is a bounded body over a scratch home and scratch Git repository
    When `harness-gate guarded --batch 27.8` runs its four scenarios on each of Linux (WSL) and Windows
    Then each lane records a "passed" row per scenario with a before-and-after scratch listing whose only differences are the run's own files, and the user's repository is untouched
    And each lane's rows name the batch's environment "scratch home and repository"
    And a bounded body of DH-E-VIEW-2 that changes its repository's .git/config and an ignored file, asserting nothing itself, records a "failed" row and fails the batch
    And on HEAD `harness-gate guarded --batch 27.8` on each lane stops at entry, starting no scenario, as the DH-S-27 entry line refuses

  # proof: service:linux-wsl, service:windows-host (development probe, not acceptance); deps: release dsh from ./cmd/dsh per lane, real git, scratch homes and repositories made by the suite
  @development-probe
  Scenario: Development probe: keyless drivers exercise each 27.8 claim on the release dsh
    Given a scratch home and scratch Git repository on each of Linux (WSL) and Windows
    When the keyless drivers exercise the claims of the batch's four scenarios
    Then each driver check records "pass" with a before-and-after listing whose only differences are the run's own files

  # proof: service:windows-host; deps: dsh from ./cmd/dsh built with -tags testhook (the bash tool), Git for Windows bash, icacls, a non-elevated token (whoami /groups); DSH_SCENARIO_SANDBOX4_ROOTS when the operator provides the scratch account, else two fresh directories of this account
  Scenario: Guarded 27.9 cleans every ACL entry
    Given a scratch Windows account with two user directories
    And the preflight finds the token not elevated
    And the host is a clean acceptance host for Git for Windows' bash
    When DH-E-SANDBOX-4 grants roots, runs a confined command and `dsh sandbox cleanup` runs
    Then the grant changed both directories' ACL listings
    And the confined command wrote inside both roots under the restricted token and was refused outside them
    And cleanup undid both grants and left nothing
    And the after-ACL listing equals the before-ACL listing
    And the grant journal is empty

  # proof: service:windows-host (development probe, not acceptance); deps: dsh -tags testhook, a native writer built by the suite and resolved as bash, icacls
  @development-probe
  Scenario: Development probe: a command under the restricted token writes only its roots
    Given a scratch Windows account with two user directories
    And the preflight finds the token not elevated
    When a development probe grants roots, runs the native confinement probe as bash and `dsh sandbox cleanup` runs
    Then the grant changed both directories' ACL listings
    And the confined command wrote inside both roots under the restricted token and was refused outside them
    And cleanup undid both grants and left nothing
    And the after-ACL listing equals the before-ACL listing
    And the grant journal is empty

  # proof: golden; deps: committed docs/stories/harness-DSH-M4/evidence/DH-S-27.md parsed by tools/harness-gate/closure
  Scenario: macOS rows excluded, not skipped
    Given the 27.8 closure record
    When the closure check reads it
    Then the macOS rows carry "not run (macos-return-stage)"
    And no closure blocker names a macOS row
    And DH-S-27 may be built with only Linux and Windows "pass" rows
    And a macOS row relabelled "skip" is a blocker
