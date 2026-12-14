@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-background-workflow-jobs @setup-inline
Feature: Background workflow jobs (harness:DSH-M5 Stage 5.8)
  The workflow tool's job form (DH-D-PTC-6, C196, DH-ADR-29, INV-M5-8): with
  run_in_background a workflow call returns its job id at once and the run goes
  on as a registered job that owns the call's tool token until it settles or is
  stopped. Only workflow declares the job form. A nested call of the job keeps
  the hosting call id as parent and the run names its job by workflow/run-start
  jobId (P-21); a call with the token of a stopped or settled job is refused
  tools/token-rejected (P-22). Stage 5.8 merged as cf710b3c (#709) without
  main's persisted.notes lines and without a two-lane proof; Stage 5.11 "Background
  Workflow Jobs Lane Proof" gives that proof (P-59).

  # proof: service:repo-files; deps: full-history checkout (fetch-depth: 0) of origin/main holding Stage 5.11's squash, its committed lane records under docs/stories/harness-DSH-M1/evidence/runs/, and its PR description read with gh pr view
  Scenario: Integrated notes pass the inventory on both lanes
    Given the merged PR of Stage 5.11 "Background Workflow Jobs Lane Proof" and its final evidence commit
    And the final evidence commit holds "cf710b3c" and "4894a60b"
    And the committed P-1 lane records naming that commit
    When persisted.notes is read at that commit
    And each lane's latest complete run is read
    Then after "schedule/seen 0->1" the file holds main's five lines in order with the text they have at "4894a60b", followed by "workflow/run-start 1->1"
    And each lane's latest complete run names that commit with gate "exit: 0" and "tree: clean", or is accepted under P-33 or P-45 as the PR names
    And TestInventory passed in the "test" gate of both lanes

  # proof: in-process; deps: none
  Scenario: Only workflow declares the job form
    Given the composed tool catalogue
    When the catalogue test lists tools declaring the job form
    Then the list is exactly "[workflow]"

  # proof: service:sqlite-embedded; deps: temp home store for workflow.runs
  Scenario: Stopped job's token refused
    Given a background workflow job holding token T
    When the job is stopped
    And a tool call presents T
    Then the call is refused "tools/token-rejected"
    And the job outcome is "killed"
    And workflow.runs read back from the temp home store holds the run settled "cancelled" under its job

  # proof: service:dsh-process; deps: dshbin, launcher
  Scenario: Host kill settles the job
    Given a temporary dsh home
    And the dsh binary is built with tags "testhook"
    And a running background job in dsh headless
    When dsh is killed
    And dsh is restarted on the same session
    Then the job is recorded "failed"
    And its token is refused "tools/token-rejected"

  # proof: service:sqlite-embedded; deps: temp home SQLite store read back by the test
  Scenario: Background nested call keeps the hosting call as parent (P-21)
    Given a background workflow run started by workflow call "C" and registered as job J
    When its script makes a nested call after "C" has returned
    Then the persisted "tool/nested-call" and "tool/nested-result" carry parent "C", not J
    And the run's "workflow/run-start" carries jobId J
