@story-harness:DSH-M5 @phase-hooks-review-webhooks-loops-oar-and-agent-terminals @stage-hook-runner-and-hook-file-dialects @setup-inline
Feature: Hook Runner and Hook File Dialects
  Each scenario mounts the x.hooks component over the real tool pipeline, agent
  driver and session log, with a scripted model. The hooks come from Claude Code
  hook files and every one is a real stubhook process (testkit/stubhook).

  @M5-TC-31 @proof:service:stub-children @venue:gate
  Scenario: Ordinary exit codes mapped
    Given stubhook at PreToolUse exiting 0 with JSON, 2 and 7
    And no onFailure is set
    When a tool call fires each
    Then the exit-0 call proceeds with the parsed reply
    And the exit-2 call is blocked
    And the exit-7 call is logged as "do not block" and proceeds

  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Scenario: Hook that could not answer denies at PreToolUse
    Given three PreToolUse hooks: one whose command path does not exist, one killed by a signal mid-run, and one writing more than the output bound
    And no onFailure is set
    When a tool call fires each
    Then the "missing" hook's call is denied with "hooks/start-failed" naming the hook
    And the "killed" hook's call is denied with "hooks/killed" naming the hook
    And the "flooding" hook's call is denied with "hooks/output-bound" naming the hook
    And the tool never starts

  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Scenario: Hung hook at PreToolUse denies by default
    Given stubhook in hang mode with a sleeping child at "PreToolUse" with a 2 s limit
    And no onFailure is set
    When a tool call fires each
    Then the "hung" hook's call is denied with "hooks/timeout" naming the hook
    And the tool never starts
    And neither the hook process nor its child is running afterwards

  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Scenario: Hung UserPromptSubmit hook denies the prompt
    Given stubhook in hang mode with a sleeping child at "UserPromptSubmit" with a 2 s limit
    And no onFailure is set
    When the user submits a prompt
    Then the prompt is refused with "hooks/timeout"
    And no model request is sent
    And neither the hook process nor its child is running afterwards

  @M5-TC-31 @proof:service:stub-children @venue:gate
  Scenario: Explicit onFailure proceed overrides the default
    Given stubhook in hang mode with a sleeping child at "PreToolUse" with a 2 s limit
    And the hooks are configured with onFailure "proceed"
    When a tool call fires each
    Then after the 2 s limit the call proceeds and "hooks/timeout" is logged
    And neither the hook process nor its child is running afterwards

  # The write denial runs on each lane's own backend: bwrap on the wsl lane, the
  # restricted token on Windows. The unconfined report is asserted on every lane.
  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Scenario: Confined by default on Linux
    Given this host's own sandbox backend confines
    And a hook that writes outside the workspace, declared without confine: none
    And the same hook from a source declared with confine: none
    When one tool call fires both
    Then the confined hook's write fails and is audited
    And the confine: none hook's write lands and is reported unconfined
    And the bwrap argv of a workspace-write session binds only the workspace writable:
      """
      <BWRAP> --die-with-parent --unshare-pid --unshare-net --ro-bind / / --dev /dev --proc /proc --tmpfs /tmp --tmpfs <RUNTIME> --bind <WORKSPACE> <WORKSPACE> --ro-bind <CANARY> <CANARY> --ro-bind <DSH> <DSH> --
      """
    And a host with no sandbox backend reports unconfined and refuses the confined hook with "hooks/start-failed"

  @M5-TC-31 @proof:golden @venue:gate
  Scenario: Claude Code hook file fires at nine points
    Given the fixture .claude/settings.json declaring one hook per point
    When a scripted session with a child agent runs
    Then the recorded stdin events equal testdata/nine_points.golden
