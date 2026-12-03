@story-harness:DSH-M4 @phase-core-acceptance-on-linux @stage-provider-session-and-context-scenarios @setup-inline
Feature: Provider session and context scenarios (DH-S-32 steps 32.1 to 32.4)
  The DH-S-32 acceptance runner (harness-gate acceptance) runs the entry, the
  per-row preflight and the scenarios of the selected rows, then the secret scan,
  and writes one checksummed evidence record. Each ready row's preflight line names
  its credential kind and account class, never a value; the record's commit line is
  the build identity and its name DH-S-32-<run>.txt the run id.

  Scenario Outline: Real-model provider scenarios pass
    Given the Linux lane and a passing model-route preflight on route "<route>"
    And the owner key and its account class are in the tester's shell
    When steps 32.1 and 32.2 run as run "<run>"
    Then "DH-E-LLM-2", "DH-E-LLM-4" and "DH-E-VIEW-3" each record "pass" with the run id, build identity and credential kind
    And "DH-E-VIEW-3" records the credential "<session>" with account class "<account>"
    And the record never holds the owner key and its secret scan passed
    And with the model-route preflight failing "DH-E-VIEW-3" records "fail (preflight: <service>)" and never runs

    Examples:
      | route       | run          | session         | account                                     | service                 |
      | claude-code | s52-e2e-cc   | claude-session  | operator's signed-in Claude Code account    | model-route-claude-code |
      | copilot     | s52-e2e-cop  | copilot-session | operator's signed-in GitHub Copilot account | model-route-copilot     |

  Scenario: Context scenarios pass on Linux
    Given the Linux lane and a passing model-route preflight on route "claude-code"
    And the owner key and its account class are in the tester's shell
    When steps 32.3 and 32.4 run the context rows as run "s52-e2e-ctx"
    Then "DH-E-CONTEXT-1", "DH-E-CONTEXT-3", "DH-E-CONTEXT-4" and "DH-E-CONTEXT-5" each record "pass" with the run id, build identity and credential kind
    And the record never holds the owner key and its secret scan passed
    And off the WSL lane every context row records "fail (preflight: linux-wsl)" and none runs

  Scenario: OS proxy scenario on Windows
    Given a Windows machine whose proxy is set only in system settings to a provided logging proxy
    And the owner key and its account class are in the tester's shell
    When "DH-E-UTIL-4" runs on the Windows lane as run "s52-e2e-util4"
    Then the preflight read the WinINET setting with reg query
    And "DH-E-UTIL-4" records "pass" on Windows with the run id, build identity and credential kind
    And the macOS row reads "not run (macos-return-stage)"
    And with HTTPS_PROXY also set in the environment "DH-E-UTIL-4" records "fail (preflight: system-proxy)" and the macOS row still reads "not run (macos-return-stage)"
    And with the WinINET proxy disabled "DH-E-UTIL-4" records "fail (preflight: system-proxy)"
