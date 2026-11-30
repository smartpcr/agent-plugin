@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-profile-egress-limited-to-model-requests @setup-inline
@TC-24s @proof:service:linux-scratch-home @proof:service:chromium
Feature: Profile egress limited to model requests (implementation-plan Stage 5.10)
  DH-E-BUNDLE-3 through the bridge (bridge_test.go): TestProfilesSendOnlyModelRequests
  runs a real-model session with one shell tool call on the signed-in Claude Code
  route under the web profile in Chromium, then under headless and the SDK, every
  dsh process and the claude child behind a recording proxy. The suite provides
  what the operator does not: a -tags testhook dsh (the shell tool), the recorder
  (testdata/egress/recorder, which also keeps the suite's own copy of its log),
  the layer (testdata/egress/layer.yml), the model route's allowed hosts
  (api.anthropic.com) and the model (sonnet); a provided input always wins. The
  scratch home is the scenario's own, on the signed-in host. Nothing skips: a
  missing sign-in or browser fails the row. When the DH-S-22 entry holds the row
  is the story's evidence; before it holds the row goes to a scratch tree.
  The proxy sees only what is sent through it, so the suite also samples the
  system's TCP table through the run (s510_capture_test.go): every off-loopback
  connection of the run's process tree must be the recorder's. Chromium runs
  with DSH_BROWSER_LOOPBACK_ONLY, a refusing proxy for all but loopback, so its
  own calls home stay on the machine while every page request is still logged.
  Sampling can miss a short-lived connection and sees no UDP, so the route out
  is also enforced (s510_jail_test.go, testdata/egress/jail): a Linux user and
  network namespace with only loopback, whose one way out is a gateway that
  dials only the allowed hosts. Two claims, kept apart: the jail's negative
  controls run on the host's Linux (WSL from Windows), proving the mechanism (a
  short-lived direct TCP connection, UDP and DNS fail inside, though the same
  connection succeeds outside, and the recorder's route reaches the model host
  while another host is refused); and the model run itself went through it,
  which only a run on Linux can show. A run that went unjailed (on Windows, or
  before the operator's signed-in WSL scratch home exists) fails that step: the
  controls do not stand in for confining this session. The bridge holds the
  DH-E-BUNDLE-3 row pending; only when every step of both scenarios passed is
  it recorded passed, else not run (an unjailed run) or failed, naming the step.

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the rows are recorded

  Scenario: Only model traffic leaves
    Given a scratch home under an egress recorder
    When a real-model session with one tool call runs in Chromium
    Then the bridged DH-E-BUNDLE-3 test passed, its row held pending
    And the recorded destinations are a subset of the model route's allowed hosts
    And no process of the run's tree connected off loopback but the recorder, to those hosts
    And the egress jail's negative controls hold on this host's Linux
    And the model run itself went through the jail, its gateway dialing only those hosts

  Scenario: Asset fetches stay local
    Given the same run
    When the page's resource log is read
    Then every asset URL is loopback
