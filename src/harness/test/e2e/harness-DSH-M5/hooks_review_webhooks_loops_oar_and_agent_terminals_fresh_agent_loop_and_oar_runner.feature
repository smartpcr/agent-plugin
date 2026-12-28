@story-harness:DSH-M5 @phase-hooks-review-webhooks-loops-oar-and-agent-terminals @stage-fresh-agent-loop-and-oar-runner @setup-inline
Feature: Fresh Agent Loop and OAR Runner (Stage 8.4)
  The shipped x.ralph bundle gives the model the ralph tool, which works toward one
  objective with a new child agent each round. x.oar runs a delegated child through the
  OAR bridge, outside the sandbox and for at most one hour. Both scenarios boot dsh web
  with a scripted model that calls the tool as a person asked. The loop's children are a
  scripted runner's; the OAR child is oarstub, a real process in place of Node and OAR.

  @proof:in-process @venue:gate
  Scenario: Loop stops at the round budget
    Given a dsh web host with the x.ralph bundle turned on, a budget of 3 rounds and a scripted child that never reports complete
    When a person asks for a ralph run and the model calls ralph
    Then exactly 3 children ran, each with a session of its own that resumes nothing
    And no child was given the conversation, only the objective, its round and the report of the round before
    And ralph answers "budget-limited" at its bound "rounds" after 3 rounds, with the last round's report
    And the session's ledger has those 3 runs and no other, each settled for that call

  @proof:service:stub-children @venue:gate
  Scenario: OAR child reported unconfined and capped
    Given a dsh web host on a fake clock, with an OAR runner that sets no limit of its own and a delegation tool for it
    And the model delegated a task to it, whose child oarstub hangs in its turn with a native agent of its own
    When the 1 h cap elapses on the fake clock, and not a second before
    Then the child and its native agent are stopped
    And the outcome is failed{timeout}: the run ends in "error" with "timeout after 1h0m0s"
    And the run is reported "outside the sandbox" and confined only "by-product", to the model and in the session's ledger
