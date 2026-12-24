@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-connections-page-and-run-node-job-closures @setup-inline
Feature: Connections page and run node (harness:DSH-M5 Stage 5.9, M5-TC-22)
  The settings connections section draws, through ui/connectionspage, each MCP
  account's phase with its link, re-link and unlink (DH-D-UISET-7, C199), and
  the run node of a background workflow names its job (DH-D-UIWORK-6, C200).
  Each scenario runs the test of the package that owns the page, uncached; a
  missing Chrome fails the last one, it is never skipped. H-16, H-17 and H-18
  close with the counted run of 52.14, not here.

  @M5-TC-22 @proof:golden @venue:gate
  Scenario: The connections page renders reasons
    Given one linked and one unlinked OAuth MCP server and a web provider without a credential, drawn by "TestConnectionsPage" of "internal/ui/connectionspage"
    When the owning package's test runs
    Then it passes against "connections.golden", which holds:
      | id="account-tickets" data-phase="linked" |
      | id="account-wiki" data-phase="unlinked"  |
      | no credential                            |

  @M5-TC-22 @proof:golden @venue:gate
  Scenario: The run node shows the job
    Given a recorded session with a background workflow, drawn by "TestRecordedBackgroundRunNode" of "internal/ui/work/run"
    When the owning package's test runs
    Then it passes against "run_node_job.golden", which holds:
      | class="wr-job" data-job="workflow- |
      | <a href="/sessions/                |

  @M5-TC-22 @proof:service:chromium @venue:browser-lane
  Scenario: The pages work in Chrome
    Given the browser lane with DSH_BROWSER and "TestLaneConnectionsAndRunNode" of "internal/testkit/web"
    When the owning package's test runs
    Then it passes in Chrome
