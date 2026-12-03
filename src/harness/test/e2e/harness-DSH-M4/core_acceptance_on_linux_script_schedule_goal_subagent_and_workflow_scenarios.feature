@story-harness:DSH-M4 @phase-core-acceptance-on-linux @stage-script-schedule-goal-subagent-and-workflow-scenarios @setup-inline
Feature: Script, schedule, goal, subagent and workflow scenarios (DH-S-32 steps 32.5 to 32.11, Stage 5.3)
  The Stage 5.3 rows run their runners in internal/testkit/scenarios. With a
  signed-in route provided (DSH_SCENARIO_ROUTES set on the Linux lane) the
  runners themselves run as required scenarios and their go test results are
  the row records. Without one, the route is an in-process scripted model route
  (the testkit route of a testhook dsh) and each row records the result of its
  stand-in: the row resolves to its //dsh:scenario runner listed under DH-S-32,
  the stage's runner oracles pass, and the real dsh delegates to a child and
  hands the root the child's report. A failed preflight records
  "fail (preflight: <service>)", never a skip.

  # [proof: service:model-route-copilot; deps: operator's signed-in Copilot (or Claude Code) route, preflight one tiny completion, WSL lane; else the scripted in-process route on a testhook dsh]
  Scenario: Delegation and workflow scenarios pass
    Given the Linux lane with a signed-in route
    When steps 32.5, 32.7, 32.8, 32.9 and 32.11 run
    Then the rows "DH-E-PTC-5, DH-E-JOBS-3, DH-E-JOBS-4, DH-E-SUBAGENT-1, DH-E-SUBAGENT-2, DH-E-SUBAGENT-6, DH-E-PTC-1" record "pass"

  # [proof: service:chromium; deps: browser.Require preflight; DSH_BROWSER, else the machine's Chrome]
  Scenario: Browser rows pass in Chromium
    Given a pinned Chrome for Testing in DSH_BROWSER
    When steps 32.6 and 32.10 run
    Then the rows "DH-E-UICONV-5, DH-E-SUBAGENT-3" record "pass"
    And with DSH_BROWSER naming a missing binary the rows "DH-E-UICONV-5, DH-E-SUBAGENT-3" record "fail (preflight: chromium)"

  # [proof: service:dsh-process; deps: real dsh (testhook build) on a scratch home, scripted in-process route, process listing before and after]
  # The ledger stop of a run a dead host left open is "interrupted" with the
  # host-exit diagnostic (subagent-team.md, DH-E-SUBAGENT-2; operator answer subagent6-label).
  Scenario: Host kill with children leaves a settled tree
    Given a dsh host on a scratch home whose root runs two children "c1" and "c2"
    When the host is killed with the two children running
    Then the process listing shows no process of the killed host's tree
    And the root's ledger shows 2 started runs and no settlement
    When a new dsh host restarts on the home and resumes the root
    Then the root's ledger shows both children ended "interrupted" by the host exit
    And no child run was continued after the restart
    And no orphan process of either host remains
