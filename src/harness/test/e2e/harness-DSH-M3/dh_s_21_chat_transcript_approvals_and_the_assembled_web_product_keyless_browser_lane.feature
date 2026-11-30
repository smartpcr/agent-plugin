@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-keyless-browser-lane @setup-compose
Feature: Keyless browser lane (Stage 4.13, impl.md 21.12, DH-D-WEBAPP-6, TC-15s, TC-16s)
  internal/testkit/web runs the built `dsh web --port 0 --no-open` on a temp
  home with the replay layer in place of the provider and hands the test the
  origin, the sign-in link and a headless Chromium; when the test ends its
  tripwires (a console error, an unused recording, a stream reset) fail it.
  The committed harness-browser-lane.yml runs that lane keyless on both hosted
  OS runners, with three control builds that must fail it.
  Proof: service:dsh-process (stub dsh and stub page built from test sources),
  service:chromium (DSH_BROWSER, else the runner's Chrome; browser.Require
  fails, never skips, when absent) and golden (browser-lane.golden).
  No docker, no secret, no model key.

  Scenario: Harness over stubs
    Given a stub dsh binary and the stub browser built by testkit/dshbin
    And a replay recording of 2 replies of which the stub answers 1
    When web.Start runs over the stubs and the run is stopped
    Then Start returned the loopback origin and the sign-in link "/?token=stubtoken"
    And the reset recorder was installed on the page and the page was closed
    And the UnusedRecordings tripwire holds exactly "reply 2 of 2"
    And no ConsoleErrors or Resets tripwire fired
    And the test failed on the UnusedRecordings tripwire and on nothing else
    And Start never skipped the test
    And the run's evidence was saved with the launch token redacted
    And the stub dsh no longer answers its sign-in link

  Scenario: Keyless chat round trip
    Given the testhook dsh web started by web.Start with the replay model and Chromium from DSH_BROWSER
    When the test sends "What does the note say?", approves the tool call once and reloads
    Then the answer "The note says lane hello." was shown on the live tail
    And the tool card for "call_lane_1" was shown
    And the transcript after the reload equals the one before, every node once
    And no tripwire fired
    And the lane test passed and was not skipped

  Scenario: Lane carries no secret
    Given the committed workflow ".github/workflows/harness-browser-lane.yml"
    When the workflow test reads it
    Then no step references "secrets."
    And no job names an environment and the permissions are contents read only
    And both OS runners "ubuntu-latest" and "windows-latest" are listed
    And every job runs the lane run contract "-run '^TestLane' ./internal/testkit/web/..."
    And every job expects the control builds "lanecontrol_drop_event lanecontrol_script_error lanecontrol_unused_recording" to fail a TestLane test
    And each control build tag has its control file under internal/testkit/web
    And the parsed job list equals the committed "browser-lane.golden"
