@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-dh-s-21-stage-record-and-m3-open-list @setup-compose
Feature: DH-S-21 stage record and M3 open list
  DH-S-21 (Stage 4.15) closes as a build stage: "harness-gate ready --story
  harness:DSH-M3 --stage DH-S-21 --built" exits 0 only when steps 21.1..21.13 each
  carry a commit, the two impl.md manual checks (21.7 against the real model, 21.1 a
  script tag pasted as a prompt) have rows, the 21.13 guarded rows DH-E-HUMAN-2 and
  DH-E-BOOT-2 read passed with real-model and no-model evidence respectively,
  coverage is at least 85%, DH-S-20 is built, and the "## Open list" names each
  impl.md sec. 10.3 held-open item once, open, with its closing step. A manual check
  is never a commit: a step whose only proof is one stays open (M3-C-7).

  # Both scenarios run the built gate binary on every host; no service, no browser,
  # no model key, never skipped. The live built check is state-relative: the
  # committed record and index are input and oracle. While the record is absent the
  # scenario asserts ready names it as a blocker (open, never a pass); it also proves
  # its oracle is live over the committed ready_s21 fixture, so the absence of a live
  # record does not make it vacuous.

  # proof: golden (committed live record and index; state-relative)
  Scenario: Built check over the live record
    Given the committed DH-S-21 live record "docs/stories/harness-DSH-M3/evidence/DH-S-21.md" and the acceptance index
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built" runs on the repository
    Then ready exits 0 only when 21.1..21.13 carry commits, both manual checks have rows, DH-E-HUMAN-2 and DH-E-BOOT-2 read passed with real-model and no-model evidence, and the open list names a closing step for each item; otherwise it names each blocker
    And when it exits 0 the live record also holds the authored-not-run rows, the 21.13 cleanup evidence and the TC-11g corpus
    And the S21 built check is live over ready_s21: intact it exits 0, and with each condition broken alone ready exits 1 with one blocker naming it
    And over the fixture tree "ready_open" its stdout equals the "ready_open" DH-S-21 section of "testdata/closure/m3/expected.golden"
    And the committed S21 fixture trees are unchanged

  # proof: golden (committed fixture tree and expected.golden)
  Scenario: Manual check never closes a step
    Given the S21 fixture tree "testdata/closure/m3/manual_row" entered over the closed M2 tree
    And in its DH-S-21 record step 21.1's only proof is the manual Chromium check
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built --root <tree>" runs
    Then ready exits 1 with one blocker for step 21.1 naming "M3-C-7"
    And its stdout equals the "manual_row" DH-S-21 section of "testdata/closure/m3/expected.golden"
    When step 21.1's commit alone is changed to "0a1b2c3"
    And "harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built --root <tree>" runs
    Then ready exits 0
    And the committed S21 fixture trees are unchanged
