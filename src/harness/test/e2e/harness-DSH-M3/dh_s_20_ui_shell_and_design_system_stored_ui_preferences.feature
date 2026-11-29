@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-stored-ui-preferences @setup-compose
Feature: Stored UI preferences
  Stage 3.7 of DH-S-20: the per-principal preference store of ui.prefs (C70,
  DH-D-UICORE-5). Values are kept as JSON in the ui-prefs kv namespace of the home
  database; a typed handle Pref[T] reads its default for a missing or invalid row
  and refuses a form value that is not a T. The store is modernc.org/sqlite on a
  file under a testkit/temphome home, closed and reopened in-test. No docker.

  # TC-13s [proof: service:sqlite-embedded; deps: ephemeral store via testkit/temphome]
  Scenario: Preferences survive a restart
    Given a preference store on a sqlite file in a temporary home
    When "pane.nav.width" is set to 280 and the store is closed and reopened
    Then "pane.nav.width" reads 280
    And another principal reads the default 240
    When the stored row of "pane.nav.width" is replaced by the string "wide"
    Then "pane.nav.width" reads the default 240
    And the bad row is reported once

  # TC-09a [proof: in-process; deps: none -- in-memory store]
  Scenario: Typed handles reject wrong types
    Given an in-memory store with a Pref[bool] "nav.collapsed" stored as true
    When it is decoded from the form value "yes"
    Then it returns a validation error
    And setting it from the form value "yes" returns a validation error
    And the stored value is unchanged
