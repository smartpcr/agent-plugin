@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-fiber-subscriptions-accessors-and-loader-merge @setup-inline
Feature: Fiber subscriptions, tree accessors and loader merge (Stage 2.1, DH-S-49)
  A fiber can subscribe to lifecycle changes as an effect it owns, so the subscription
  ends when the fiber unloads (DH-D-CORDIS-6). A fiber's children and provided services
  are read as copies that notify nobody (DH-D-CORDIS-11). The loader merges a file edit
  and a runtime edit per field, the file winning a same-field conflict (DH-D-LOADER-9),
  and a group entry can mount a file as its children under the key `mount`, never
  `source` (DH-D-LOADER-14, P-12). The change is one change of the src/go module that
  leaves the src/go suite green and the src/harness pin alone (P-9).

  # DH-T-CORDIS-10
  Scenario: Subscription ends with its fiber
    Given a root fiber with a child "B"
    And the effect count of the root is recorded
    And child "A" of the root that registers ctx.OnStatus
    And the status callback of "A" has seen a status change of "B"
    When "A" is disposed
    And the sibling "B" then changes status
    Then the status callback of "A" is not invoked after "A" was disposed
    And the effect count of the root is back to its value before "A" started

  # DH-T-CORDIS-16
  Scenario: Accessors return isolated copies
    Given a root with an OnFiber subscriber
    And a fiber "parent" with two children "x" and "y" that provides the service "svc"
    When Children() of "parent" is called and the returned slice is mutated
    And Provides() of "parent" is called and the returned slice is mutated
    Then a second Children() of "parent" still returns "x" and "y" in creation order
    And a second Provides() of "parent" still returns only "svc"
    And no OnFiber subscriber was notified by the reads

  # DH-T-LOADER-10
  Scenario: Edits to different fields both survive
    Given a writable layer file in a temporary directory whose entry "svc" has config {"a":1,"b":1}
    And the file is edited on disk to set "b" of entry "svc" to 3
    When the runtime sets "a" of entry "svc" to 2 and the three-way merge runs
    Then the running config of entry "svc" is {"a":2,"b":3}
    And the layer file composes entry "svc" with config {"a":2,"b":3}
    And no conflict record is emitted

  # DH-T-LOADER-10 (same field: the file wins)
  Scenario: A same-field conflict keeps the file value and emits one conflict record
    Given a writable layer file in a temporary directory whose entry "svc" has config {"a":1,"b":1}
    And the file is edited on disk to set "a" of entry "svc" to 3
    When the runtime sets "a" of entry "svc" to 2 and the three-way merge runs
    Then the running config of entry "svc" is {"a":3,"b":1}
    And the layer file composes entry "svc" with config {"a":3,"b":1}
    And exactly one conflict record is emitted, for field "config.a" of entry "svc"

  # DH-T-LOADER-16
  Scenario: Mounted group reloads only the changed child
    Given a watched layer file in a temporary directory with a group entry "grp" mounting "children.yml"
    And "children.yml" holds entries "x" and "y"
    And the loader has loaded "x" and "y" as children of "grp"
    When only the bytes of entry "y" change in "children.yml" on disk
    Then the loader reloads "y" with its new config
    And "x" keeps its fiber identity and is not reloaded

  # P-12
  Scenario: source is not a mount key
    Given a layer decoded from memory whose group entry "grp" has "source: children.yml" and no "mount"
    When the entry is decoded and checked by the loader
    Then the loader reports exactly one "unknown key" issue, at the "source" path of that entry
    And the group "grp" has no children

  # M5-TC-01 exit evidence
  Scenario: Existing src/go suite unchanged
    Given the Stage 2.1 change in this checkout and the src/go tests that existed on origin/main
    When "go -C src/go test ./..." runs
    Then every pre-existing src/go test passes

  # P-9. The pin below is the one the Stage 2.1 PR must leave alone; only Stage 2.6,
  # after that PR is on main, re-pins src/harness.
  Scenario: The src/go PR leaves the harness pin alone
    Given this branch's head with origin/main fetched
    When "git diff --name-only origin/main...HEAD" runs
    And "GOWORK=off go -C tools/harness-gate test -count=1 -run TestPinsResolveToCommittedModules ./modcheck" runs
    Then no listed path is under "src/harness/"
    And "src/harness/go.mod" still pins "github.com/smartpcr/agent-plugin/src/go" at "v0.1.5-0.20261203113005-95e86469926c"
    And TestPinsResolveToCommittedModules passes against origin/main
