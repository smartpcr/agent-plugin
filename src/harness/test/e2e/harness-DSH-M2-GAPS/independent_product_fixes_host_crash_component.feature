@story-harness:DSH-M2-GAPS @phase-independent-product-fixes @stage-host-crash-component @setup-inline
Feature: Host crash component (diag.crashtest) drives the HOST-4 crash legs
  The test-only crash component diag.crashtest makes a testhook dsh end in each
  of the host's crash paths; diag.Go turns a goroutine panic into one report
  and a fatal stop; the release build does not carry the component.

  Scenario Outline: diag.Go turns a panic into a report and a stop
    Given diag.Go with a temp diag.Path and a fake fatal stop
    When the goroutine panics with a "<kind>"
    Then one report file under reports holds the source and the goroutine stack
    And the report names the panic value "<value>"
    And stderr names that report
    And the fake stop was called once

    Examples:
      | kind          | value                                                               |
      | string        | hcc-boom                                                            |
      | runtime.Error | runtime error: invalid memory address or nil pointer dereference |

  Scenario Outline: each crash leg exits non-zero with an owner-only report
    Given a testhook dsh and a temp home whose headless profile inserts diag.crashtest with failure "<failure>"
    When the testhook dsh runs headless on that home
    Then it exits non-zero
    And exactly one new report file was written
    And the new report is owner-only
    And stderr prints the new report's path
    And the new report holds the source "diag.crashtest" and the goroutine stacks

    Examples:
      | failure |
      | load    |
      | panic   |
      | fault   |

  Scenario: twelve load failures keep ten reports
    Given a testhook dsh and a temp home whose headless profile inserts diag.crashtest with failure "load"
    When the testhook dsh runs headless on that home 12 times
    Then every run exited non-zero
    And reports holds exactly diag.MaxReports report files
    And the two oldest reports are gone

  Scenario: crash component absent from release builds
    Given cmd/dsh with no build tags
    When go list -deps runs and catalog.golden is read
    Then internal/host/diag/crashtest is not a dependency
    And catalog.golden has no diag.crashtest row

  Scenario: unknown failure refused
    Given crashtest.Config with failure "explode"
    When the item decodes it
    Then decoding fails with a config error naming the allowed values

  Scenario: unknown failure refused by the testhook dsh at boot
    Given a testhook dsh and a temp home whose headless profile inserts diag.crashtest with failure "explode"
    When the testhook dsh runs headless on that home
    Then it exits non-zero
    And boot refuses the entry on stderr naming the allowed values
    And no report file was written
