@story-harness:DSH-VET-BASE @phase-scenario-file-repair @stage-scenario-kit-facade-and-r1-r2-files @setup-inline
Feature: Scenario kit facade and R1 R2 files
  Stage 3.1 of harness:DSH-VET-BASE adds the C6 facade to
  internal/testkit/scenario (Until, Poll, Browser, OpenBrowser, Eval), moves the
  R1/R2 scenario files onto it, gives the scenario driver a human2-classify verb
  so the HUMAN-2 rig imports no driver package, and replaces the sleeps and
  unreleased starts in the non-R3 scenario files. It adds no
  //lint:ignore scenarioimport. The vet runs below are gates 1 and 2 of the
  harness gate only (--through vet), never the full gate or a lane.

  Scenario: S6 slice vet-clean
    Given the stage branch rebased on current main and hg.exe built from the tree
    When the 18 vet runs execute from src/go, src/sdk and src/harness
    Then all 9 standard runs exit 0
    And no vettool run reports a QG-4, QG-5 or DH-D-UTIL-8 finding in the S6 slice, including human_grant_rig_test.go
    And no vettool finding is added outside the S6 slice in any package the stage changed

  Scenario: Until succeeds when the fact holds
    Given a fact that becomes true on its third poll
    When scenario.Until(t, within, fact) runs
    Then it returns without failing t
    And the fact was polled exactly 3 times

  Scenario: Until fails fatally when the fact never holds
    Given a fact that is always false and a recorder whose Fatal ends only its own goroutine
    When scenario.Until(rec, within, fact) runs in a goroutine that closes finished and then sets returned
    Then finished closes within within plus a margin
    And rec.Failed() is true and the recorded message carries the procwait timeout error
    And returned is still false

  Scenario: OpenBrowser registers its release
    Given the stub Chromium built from internal/testkit/browser/testdata/stubbrowser serving a DevTools page
    When scenario.OpenBrowser(t, t.TempDir()) opens a browser in a sub-test that evaluates a page expression
    Then the browser process runs while the sub-test runs
    And after the sub-test ends its t.Cleanup has closed the browser without an error
    And every stub browser process has exited

  Scenario: human2-classify verdicts match the contract table
    Given the dsh-scenario-driver built with -tags=testhook,e2e and answer bodies written under a temp dir
    When the human2-classify verb runs with --status and --body-file on each body
    Then the printed JSON status, code and detail are ClassifyHuman2Answer's and lang is en
    And a missing body file exits 2 with a message on stderr only
    And the in-package contract table test passes under -tags=testhook,e2e -race

  Scenario: scenario-tagged files compile and link
    Given the converted R1, R1* and R2 files and the facade
    When go test -race -tags=replay,scenario,bench -run '^$' runs on internal/testkit/scenarios, internal/ui/nav and internal/ui/assets
    Then every package builds and links with no import cycle

  Scenario: no scenarioimport directive added
    Given exceptionsBefore with scenarioimport 41: the stage base equals the committed golden, and the main Forge merged in is probed without the stage's diff
    When the gate prints exceptions: on the stage head
    Then the whole line is identical to exceptionsBefore
    And the gate's own exceptions: line on the branch head keeps scenarioimport 41 and matches the C2 probe
