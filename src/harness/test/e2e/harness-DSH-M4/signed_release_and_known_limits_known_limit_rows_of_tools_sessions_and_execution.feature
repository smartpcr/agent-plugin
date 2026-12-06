@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-known-limit-rows-of-tools-sessions-and-execution @setup-inline
Feature: Known limit rows of tools, sessions and execution (Stage 9.3, DH-S-47 47.1..47.8)
  The DH-S-47 publication set is built by `harness-trace limits` from the merged
  ledger, never from one fragment, and its exit-table closure check holds every
  row to an observation on its own platform. Stage 9.3 publishes the hand-written
  pages of areas 47.1..47.8 and the product surfaces that state their limits.
  Counts follow the plan as amended after DH-ADR-41, which resolved one platform
  limit: the stage holds 177 rows (44 platform limits, 133 scope boundaries) and
  the set 177 + 2 = 179 ids; the per-area counts of 47.1..47.8 are unchanged.
  No signed release candidate exists yet (Stage 9.2), so the sandbox scenario
  runs `dsh` built from this checkout on the lane that runs the suite.

  @proof:golden
  Scenario: Publication set equals the ledger
    Given the committed ledger "docs/harness/trace/ledger.jsonl" and its register in a scratch repository
    When the publication-set builder runs
    Then the builder reports no problem
    And the set holds 177 DH-S-47 rows, 44 platform limits and 133 scope boundaries, plus 2 D-7 rows
    And the DH-S-47 rows of the set are exactly the DH-S-47 rows of the committed ledger
    And "UP-DEBT-found.Q3.1" is a member of group "47.7"
    And the counts of 47.1, 47.2, 47.3, 47.4, 47.5, 47.6, 47.7 and 47.8 are "6, 3, 5, 5, 8, 20, 14, 8"
    And each hand-written page of 47.1..47.8 states its counts and lists exactly its rows with their class and platform
    And the set listing equals the committed golden "tools/harness-trace/testdata/limits/set.golden"

  @proof:in-process
  Scenario: Builder reads the merged ledger, not one fragment
    Given an injected ledger slice of the DH-S-47 and D-7 rows in which only "UP-DEBT-found.Q3.1" comes from a fragment other than "K1"
    When the builder runs over the slice
    Then "UP-DEBT-found.Q3.1" is in the set
    And the builder reports no problem
    When the builder runs over the slice with only the "K1" rows of DH-S-47
    Then "UP-DEBT-found.Q3.1" is not in the set
    And the builder fails reporting "DH-S-47: 176 rows, want 177 (1 short)"
    And the builder fails reporting "47.7 Sandbox and SSH: 13 rows, want 14 (1 short)"

  @proof:service:tempfs
  Scenario: Observation platform matches the row
    Given a copy of the exit table of "docs/stories/harness-DSH-M4/evidence/DH-S-47.md" in a temporary directory, every 47.7 row citing a run of its own platform
    And the copy records run "s47-wsl-4" on "linux" and run "s47-win-4" on "windows"
    And in the copy the windows row "UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8" reads "`s47-wsl-4`"
    And in the copy the macos row "UP-DEBT-limit.packages.sandbox.sandbox-local.4" reads "`s47-win-4`"
    When the closure check runs over step 47.7 of the copy
    Then the closure check fails with exactly 2 problems
    And a problem says "UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8: a windows row with no windows run"
    And a problem says "UP-DEBT-limit.packages.sandbox.sandbox-local.4: a macos row reads"
    When in the copy the windows row "UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8" reads "`s47-win-4`"
    And in the copy the macos row "UP-DEBT-limit.packages.sandbox.sandbox-local.4" reads "not run (macos-return-stage)"
    And the closure check runs over step 47.7 of the copy
    Then the closure check passes
    And over the committed record the closure check of 47.1..47.8 names only rows that read "pending (release candidate, M4-C-21)"

  @proof:service:tempfs
  Scenario: Product states the limit
    Given the real tool pipeline on a virtual clock with a 2s grace and the file tools over a workspace in a temporary directory
    And a detached fake tool "stuck" with a 10s deadline that ignores cancellation
    And a Latin-1 file "latin1.txt" in the workspace
    When the call of "stuck" is cancelled and the grace ends
    And read_file opens "latin1.txt"
    Then the result of "stuck" is "tools/outcome-unknown" with cause "cancelled" and contains "outcome unknown"
    And "stuck" is listed as detached
    And the page "docs/harness/limits/tools.md" quotes "outcome unknown" for "core.tool-executor-native.1"
    And the read fails with "is not UTF-8 text; the text tools read and edit UTF-8 only"
    And the page "docs/harness/limits/filesystem.md" quotes "is not UTF-8 text; the text tools read and edit UTF-8 only" for "fs.tool-fs.3"
    And the Latin-1 file is unchanged

  @proof:service:linux-wsl @proof:service:windows-host
  Scenario: Sandbox status shows partial and the unaudited statement
    Given dsh built from this checkout for this host's lane
    And a fresh home that on Linux does not exist yet (as in s47-wsl-2) and on Windows holds only a user layer that sets sandbox.local probeTimeout to 60s (as in s47-win-4)
    When "dsh sandbox status" runs with that home
    Then it exits 0 and reports the state "Partial"
    And it lists one exposure line per effect it names missing or exposed, in the words of the page "docs/harness/limits/sandbox-ssh.md"
    And every exposure it lists is one that page places on this platform, and on Windows every one it places there
    And its last line is the DH-ADR-SANDBOX-11 statement that page quotes
    And "dsh sandbox status --json" carries the same statement
