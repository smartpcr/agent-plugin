@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-assembled-web-product @setup-compose
Feature: Assembled web product (Stage 4.12, C84 ui/product, TC-14g, TC-14a, TC-14s)
  The shipped web profile composes to the web section of the committed
  composed.golden, and the C69 inventory of the booted web host lists exactly
  that composition. The real dsh, built from this checkout by testkit/dshbin
  and started by testkit/launcher as `dsh web --port 0 --no-open` on a
  testkit/temphome home, prints its launch link only once the launch is ready.
  Proof: golden (composed.golden) and service:dsh-process (an ephemeral built
  binary on a temp home, reaped by testkit/procwait). No browser, no docker.

  Scenario: Composition equals inventory
    Given the shipped "web" profile composed from its bundle layers
    When the composition is listed
    Then it equals the "web" section of the committed "composed.golden"
    And the "web" section of "composed.golden" holds at least one enabled component
    When the "web" profile is booted on a temp home with a free port, no launch link and an inventory probe
    Then the host reaches ready
    And every composed component is an active component of the C69 inventory
    And the C69 inventory lists no component the composition does not hold
    And the inventory's plugin part is not available and reads "not available yet" in every language

  Scenario: URL only after readiness
    Given the dsh binary built from this checkout into a temp dir
    And a temp home holding session "wp-held-open" with the user message "list the sources" and the answer "two sources"
    # DH-D-WEBAPP-3: until a model can be called the root route answers 303 to
    # /setup, so the home is one whose first run is done: its "web" profile
    # layer switches model requests on to a loopback endpoint and names a
    # provider there, and the launch environment supplies that key.
    And that home's "web" profile layer holds provider "openai-chat-1" serving model "m-1", its key supplied by the launch environment
    When "dsh web --port 0 --no-open" is started by testkit/launcher on that home
    And the launch link is printed
    Then an immediate GET through the printed link, with no retry, answers 200 at "/"
    And the answer is the shell page with its nav, header and main regions
    And the host log shows the readiness line "dsh: audit: outbound permits:" before the launch link
    And the shell page links the General settings section, H-22 closed at DH-S-43
    And the page of session "wp-held-open" draws "list the sources" as user text with no H-8 held-open notice
    # DH-S-41 step 41.6: the shipped web profile mounts human.feedback, so the
    # answer carries its rating control and a rating is kept in the session log.
    And the answer "two sources" on the page of session "wp-held-open" carries a rating control with no upload, export or send exit
    When that answer is rated "up" through its control on session "wp-held-open"
    Then the page of session "wp-held-open" draws the answer rated "up" at version 1, kept locally
