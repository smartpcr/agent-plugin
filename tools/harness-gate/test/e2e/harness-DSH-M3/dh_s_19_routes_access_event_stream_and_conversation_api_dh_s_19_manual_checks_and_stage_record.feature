@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-dh-s-19-manual-checks-and-stage-record @setup-compose
Feature: DH-S-19 manual checks and stage record
  DH-S-19 (Stage 2.12) closes as a build stage by the two-step protocol: while
  docs/stories/harness-DSH-M3/evidence/DH-S-19.md reads "Closure status: open",
  "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" must exit 0
  and "close" must refuse not-yet-closed; only the closing commit's status line
  "Closure status: closed at <sha>" lets close exit 0. The two TC-26m walks (SSE
  reconnect, forgery) are performed by the operator on a lane machine with the
  Chrome named by DSH_BROWSER and recorded `manual` in the register.

  # The manual walks and the live built check are state-relative (proof: the
  # committed live record is input and oracle). Each runs on every host and never
  # skips: while the record or a row is absent, the scenario asserts that ready
  # names it as a blocker (open, never a pass); once recorded, it asserts the row's
  # content. Each also proves its check is live over the committed ready_open
  # fixture, so the absence of a live record does not make it vacuous.
  #
  # Record format the walks are read in (the 19.3 and 19.2 rows of
  # "## Manual checks register", "Seen" cell):
  #   19.3: one or more "before cut: <sid>:<seq> ...; after cut: <sid>:<seq> ..."
  #         pairs, optionally labelled per client ("curl", "Chromium").
  #   19.2: two rows (no form token; a foreign Origin), each "403 web/forgery".

  # proof: golden (committed fixture tree and expected.golden)
  Scenario: Close refuses a record still open
    Given the fixture tree "testdata/closure/m3/ready_open" entered over the closed M2 tree
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" runs on the tree
    And "harness-gate close --story harness:DSH-M3 --stage DH-S-19 --built" runs on the tree
    Then ready exits 0 and close exits 1 with "REFUSED not-yet-closed"
    And both stdouts equal their "ready_open" sections of "testdata/closure/m3/expected.golden"
    When the tree's DH-S-19 status line alone is changed to "Closure status: closed at 0123abcd"
    And "harness-gate close --story harness:DSH-M3 --stage DH-S-19 --built" runs on the tree
    Then close exits 0 reporting "closed at 0123abcd"
    And the committed fixture tree is unchanged

  # TC-26m; proof: service:chromium (provided on the lane machine through
  # DSH_BROWSER; preflight fails the run when absent)
  Scenario: Reconnect walk recorded
    Given the S19 walk host: browser.Preflight passes with DSH_BROWSER on a lane machine and fails, never skips, without it
    And the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When the operator's manual check 1 is read from the live record
    Then while it is unrecorded, ready --built names the 19.3 manual check as a blocker
    And once recorded, the 19.3 row is labelled manual and its event ids before and after the cut are contiguous and without repeats
    And the reconnect check is live: over ready_open a contiguous row passes, a gap or a repeat is refused, and a missing row is a ready blocker

  # TC-26m; proof: service:chromium (as above)
  Scenario: Forgery walk recorded
    Given the S19 walk host: browser.Preflight passes with DSH_BROWSER on a lane machine and fails, never skips, without it
    And the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When the operator's manual check 2 is read from the live record
    Then while it is unrecorded, ready --built names the 19.2 manual check as a blocker
    And once recorded, the record holds two 19.2 manual rows each showing status 403 and code "web/forgery"
    And the forgery check is live: over ready_open two refusal rows pass, one row or a row without the code is refused, and a missing row is a ready blocker

  # proof: golden (committed live record and index are input and oracle; state-relative)
  Scenario: Built check over the live record
    Given the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md" and the acceptance index
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" runs on the repository
    Then it exits 0 if and only if the stage oracle finds every condition met, and otherwise names each blocker
    And when it exits 0 the record states coverage and its owner-defaults section cites "m3-unconfirmed-defaults"
    And the built check is live over ready_open: each broken condition is named by a blocker
