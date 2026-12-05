@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-work-views @setup-inline
Feature: Work views -- Subagents, Shared tasks, Background jobs, Schedules and the workflow-run node
  Stage 8.9 (DH-S-44) draws the work a session delegates beside the
  conversation: each view model is a pure map of its fold, the workflow-run
  node carries no background-run job id while H-18 is held open, and the
  person can stop a running job and a running workflow from the browser.

  # TC-33 gate half: in-process, no service.
  Scenario: Folds map to view models
    Given an in-memory delegation ledger, teamBoard fold, job registry views and schedule list
    When the work view models are built
    Then the Subagents tree equals the expected struct
    And the Shared tasks board equals the expected struct
    And the Background jobs list equals the expected struct
    And the Schedules list equals the expected struct
    And empty folds build an empty tree, an empty board, an absent jobs section and no schedule row

  # H-18 held open: golden committed by the stage under internal/ui/work/run/testdata.
  Scenario: Workflow node has no background-run id
    Given a finished workflow run folded from its workflow events
    When the workflow-run node renders in "en" and "zh"
    Then each rendered node equals its committed golden in "internal/ui/work/run/testdata"
    And no rendered node contains a job id field or a job control
    And the node view model has no field naming a job

  # TC-33 browser half: Chrome from DSH_BROWSER; a failed preflight fails, never skips.
  Scenario: Cancel a job and a workflow in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And the built dsh web replays a session whose model starts a background job and then a long foreground workflow
    When the user stops the running job from its row and the running workflow from its node
    Then the job's row showed running with a Stop before the stop
    And the job's row ends killed, cancelled by the user, with no Stop
    And no job is left running in the Background jobs section
    And the workflow's node showed running with a Stop before the stop
    And the workflow's node ends cancelled with no Stop, as the only workflow node
    And neither stop reloaded the page
    And the host fired no tripwire
