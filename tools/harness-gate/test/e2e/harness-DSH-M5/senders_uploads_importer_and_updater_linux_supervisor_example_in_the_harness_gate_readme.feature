@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-linux-supervisor-example-in-the-harness-gate-readme @setup-inline
Feature: Linux supervisor example in the harness-gate README
  Stage 3.18 (P-117 (5)) replaces the README's "go -C tools/harness-gate run . lanerun"
  example of the Linux supervisor, whose relative wsl.sh path is not found under go -C
  and whose go run hides the supervisor's exit, with a prebuilt binary started with exec
  from the absolute worktree <wdir> on the absolute wsl.sh path. The stage changes only
  the README; its WSL scenario runs the README's own commands, taken from the PR head.

  Scenario: The README shows the prebuilt supervisor on the absolute wsl.sh path
    Given this stage's PR head with "origin/main" fetched
    When "git diff --name-only $(git merge-base origin/main HEAD) HEAD" is listed with Forge's clean merges of main excluded
    And "git grep -n -F 'go -C tools/harness-gate run . lanerun' HEAD -- tools/harness-gate/README.md" runs
    And the "Linux supervisor" paragraph of tools/harness-gate/README.md is read
    Then the list is exactly "tools/harness-gate/README.md"
    And the grep prints nothing
    And the paragraph's example holds "go -C tools/harness-gate build -o <wdir>/../harness-gate-<sha7> ."
    And the paragraph's example holds "exec <wdir>/../harness-gate-<sha7> lanerun --hold 235m --end-on-stdin-eof" ending "-- bash <wdir>/tools/harness-gate/lanes/wsl.sh"
    And the paragraph has a sentence citing "P-117"

  Scenario: The README's supervisor command starts wsl.sh and passes its exit through
    Given a fresh "git clone --shared" of the PR head at an absolute path <wdir> in the lane machine's WSL distribution
    And a private --tree-state file under /tmp and no --lock
    When the README's build command runs
    And "go version -m" reads the binary
    And "C:\Windows\System32\wsl.exe -e bash -lc 'cd <wdir> && exec <wdir>/../harness-gate-<sha7> lanerun --hold 2m --end-on-stdin-eof --tree-state <file> --log <log> -- bash <wdir>/tools/harness-gate/lanes/wsl.sh --bogus'" runs from Windows with its standard input held open
    Then the build exits 0
    And the binary shows the head's vcs.revision and vcs.modified=false
    And "git -C <wdir> status --porcelain --untracked-files=all" prints nothing
    And wsl.exe exits 2
    And the log holds "lanerun: command bash <wdir>/tools/harness-gate/lanes/wsl.sh", "lanerun: exit 2" and no "lanerun: set-up error:" line
