@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-dh-s-19-manual-checks-and-stage-record @setup-compose
Feature: DH-S-19 manual checks and stage record
  DH-S-19 (Stage 2.12) closes as a build stage by the two-step protocol: while
  docs/stories/harness-DSH-M3/evidence/DH-S-19.md reads "Closure status: open",
  "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" must exit 0
  and "close" must refuse not-yet-closed; only the closing commit's status line
  "Closure status: closed at <sha>" lets close exit 0. The two TC-26m walks (SSE
  reconnect, forgery) are walked against the real dsh web in a real Chromium and
  recorded `manual` in the register.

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

  # TC-26m; proof: service:chromium (DSH_BROWSER on a lane machine, else the
  # installed Chrome; browser.Require fails the run when absent). The walk is real:
  # TestS19ManualWalks (src/harness, tag scenario) boots the dsh web binary, signs in
  # from its launch link, and drives the event stream and the forged requests.
  Scenario: Reconnect walk recorded
    Given the S19 walk host: a real Chromium found by browser.Require (DSH_BROWSER or the installed Chrome) and the real dsh web signed in on a scratch home; no browser fails the run, never skips
    And the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When manual check 1 is walked: the session event stream is cut and resumed with Last-Event-ID over HTTP and inside Chromium
    Then the walk's 19.3 manual row, written into the record, holds the event ids before and after each cut, contiguous and without repeats, and ready --built accepts it
    And the live record's 19.3 row passes the same verdict when present, and while absent ready --built names it as a blocker
    And the reconnect check is live: over ready_open a contiguous row passes, a gap or a repeat is refused, and a missing row is a ready blocker

  # TC-26m; proof: service:chromium (as above)
  Scenario: Forgery walk recorded
    Given the S19 walk host: a real Chromium found by browser.Require (DSH_BROWSER or the installed Chrome) and the real dsh web signed in on a scratch home; no browser fails the run, never skips
    And the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When manual check 2 is walked: a prompt POST from Chromium without the form token and one with a foreign Origin
    Then the walk's two 19.2 manual rows, written into the record, each show status 403 and code "web/forgery", and ready --built accepts them
    And the live record's 19.2 row passes the same verdict when present, and while absent ready --built names it as a blocker
    And the forgery check is live: over ready_open two refusal rows pass, one row or a row without the code is refused, and a missing row is a ready blocker

  # proof: golden (committed live record and index are input and oracle; state-relative).
  # The gate does not read coverage or the m3-unconfirmed-defaults citation, so the
  # stage oracle owns those two conditions and names each as a blocker.
  Scenario: Built check over the live record
    Given the committed live record "docs/stories/harness-DSH-M3/evidence/DH-S-19.md" and the acceptance index
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" runs on the repository
    Then ready exits 0 if and only if the stage oracle finds every gate condition met, and otherwise names each blocker
    And the stage is accepted only if ready exits 0 and the record also states coverage and its owner-defaults row cites "m3-unconfirmed-defaults"
    And the built check is live over ready_open: intact it is refused for coverage and the citation, completed it is accepted, and each condition broken alone is named by a blocker
