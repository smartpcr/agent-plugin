@story-harness:DSH-M4 @phase-core-acceptance-on-linux @stage-provider-session-and-context-scenarios @setup-inline
Feature: Provider session and context scenarios (DH-S-32 steps 32.1 to 32.4)
  Every step runs real code against real dependencies; nothing is stubbed.
  The first Given finds each row's authored //dsh:scenario test under src: the
  test the runner executes for that row.
  The preflight Given is acceptance.PreflightRows with the runner's own host probes
  (hostServiceProbe), run on the lane host itself (the WSL distribution for the
  wsl lane, this Windows host for the win lane), so it does the one tiny completion
  on the signed-in route, reads the owner key and account class from the lane's
  shell, dials the provided logging proxy and reads WinINET with reg query. A When
  runs the unmodified harness-gate acceptance binary over this checkout on the lane
  host. A Then reads the evidence record that run wrote: a row passes when its
  authored //dsh:scenario test printed "--- PASS" in a record that exits 0, names
  this commit, is checksummed and records the row's credential kind and account class.
  A missing dependency fails the step that needs it and names it.

  Scenario: Real-model provider scenarios pass
    Given each of "DH-E-LLM-2,DH-E-LLM-4,DH-E-VIEW-3" has an authored //dsh:scenario test
    And the Linux lane and a passing model-route preflight for "DH-E-LLM-2,DH-E-LLM-4,DH-E-VIEW-3"
    When steps 32.1 and 32.2 run on the "wsl" lane
    Then "DH-E-LLM-2", "DH-E-LLM-4" and "DH-E-VIEW-3" each record "pass" with run id, build identity and credential kind

  Scenario: Context scenarios pass on Linux
    Given each of "DH-E-CONTEXT-1,DH-E-CONTEXT-3,DH-E-CONTEXT-4,DH-E-CONTEXT-5" has an authored //dsh:scenario test
    And the Linux lane and a passing model-route preflight for "DH-E-CONTEXT-1,DH-E-CONTEXT-3,DH-E-CONTEXT-4,DH-E-CONTEXT-5"
    When steps 32.3 and 32.4 run on the "wsl" lane
    Then "DH-E-CONTEXT-1", "DH-E-CONTEXT-3", "DH-E-CONTEXT-4" and "DH-E-CONTEXT-5" each record "pass" with run id, build identity and credential kind

  Scenario: OS proxy scenario on Windows
    Given each of "DH-E-UTIL-4" has an authored //dsh:scenario test
    And a Windows machine whose proxy is set only in system settings, preflight for "DH-E-UTIL-4"
    When "DH-E-UTIL-4" runs on the "win" lane
    Then "DH-E-UTIL-4" records "pass" on Windows with run id, build identity and credential kind
    And the macOS row reads "not run (macos-return-stage)"
