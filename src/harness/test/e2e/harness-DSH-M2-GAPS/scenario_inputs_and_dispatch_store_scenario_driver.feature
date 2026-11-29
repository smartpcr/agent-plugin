@story-harness:DSH-M2-GAPS @phase-scenario-inputs-and-dispatch @stage-store-scenario-driver @setup-inline
Feature: STORE scenario driver and the guarded DH-S-16 inputs
  The guarded run reads its DH-E-STORE-1, STORE-2, STORE-6 and DH-E-FS-3 command
  templates from the committed tools/harness-gate/inputs/guarded-dh-s-16.env; every
  STORE template runs the test-only dsh-scenario-driver (-tags testhook,e2e), which
  drives a real dsh and the real SQLite store of a temp home. The tools-module code
  (inputs.Load, guarded.Inputs) runs in a probe compiled into that module through a
  go build overlay, so nothing is written to the tree.

  Scenario: every STORE and FS-3 input has a driver template
    Given the scenario sources of DH-E-STORE-1, STORE-2, STORE-6 and DH-E-FS-3 and the committed "guarded-dh-s-16.env"
    When guarded.Inputs derives the needed names and inputs.Load decodes the file
    Then guarded.Inputs derives 20 STORE names and DSH_SCENARIO_FS3_EDITOR
    And every derived STORE name and DSH_SCENARIO_FS3_EDITOR has exactly one entry
    And the derived FS-3 profile settings owned by the G6 filesystem-profile workstream have no entry
    And no entry is unneeded
    And each STORE value's first word is "dsh-scenario-driver" and names no machine path
    And DSH_SCENARIO_FS3_EDITOR is "dsh-fs3-editor", a committed editor script for sh and cmd that runs "dsh-scenario-driver fs3-edit"

  Scenario: inputs grammar refuses ambiguous lines
    Given these inputs files:
      | case          | content                                          | line | reason                                                 |
      | export        | export DSH_SCENARIO_X='v'                        | 1    | export prefix not allowed                              |
      | spaced        | DSH_SCENARIO_X = 'v'                             | 1    | space around '=' not allowed                           |
      | unquoted      | DSH_SCENARIO_X=v                                 | 1    | value must be single-quoted                            |
      | double-quoted | DSH_SCENARIO_X="v"                               | 1    | value must be single-quoted                            |
      | comment       | DSH_SCENARIO_X='v' # c                           | 1    | text after closing quote                               |
      | duplicate     | DSH_SCENARIO_X='a'\nDSH_SCENARIO_X='b'           | 2    | duplicate name DSH_SCENARIO_X (first at line 1)        |
      | model-key     | DSH_SCENARIO_OPENAI_KEY='v'                      | 1    | references model key name DSH_SCENARIO_OPENAI_KEY      |
    When inputs.Load decodes each
    Then each is refused with "inputs: <file>:<line>: <reason>" and no decoded file
    And the well-formed line "DSH_SCENARIO_X='dsh-scenario-driver pid --home "{home}" $HOME; && # x'" decodes to the bytes between the quotes

  Scenario: one encoding decodes identically everywhere
    Given the committed "guarded-dh-s-16.env" and the hostile-value fixture "testdata/hostile.env"
    When TestInputsEncodingRoundTrips decodes them with inputs.Load, sh and the inputs.ps1 loop
    Then the grammar half passes for both files
    And every decoder on the gate host yields identical name/value bytes for both files
    And the gate host's own shell decoder ran
    And any decoder absent from the gate host is reported skipped by name

  Scenario: driver verbs work against a real dsh
    Given dsh built with "-tags testhook" and the driver built with "-tags testhook,e2e" into a temp dir
    And a temp home
    When the driver runs "serve" on proc "p1" over an llm.replay script of 16 replies
    Then "pid" prints "pid=<the dsh pid>" and exits 0
    And "create" prints "session=", "finish=" and "reply=" and exits 0
    And "resume" of the session prints "session=" and exits 0
    And "delete" of the session before "close" exits 1 with "session/owned"
    And "close" of the session exits 0
    And "delete" of the session prints "deleted=<id>" and exits 0
    And the session's rows are gone from dsh.db
    And "create --seed" prints "session=" and exits 0
    And "images" of the seeded session prints 2 "image=" lines and exits 0
    And "fork" of the seeded session prints "fork=<id>" and "session=<id>" and exits 0
    And "large" prints "session=" and exits 0
    And "kill" prints "killed=<the dsh pid>", exits 0 and the serve exits

  Scenario: STORE-6 seeding writes real store artefacts
    Given dsh built with "-tags testhook" and the driver built with "-tags testhook,e2e" into a temp dir
    And a temp home
    When the driver runs "serve" on proc "host" over an llm.replay script of 64 replies
    And the driver's STORE-6 "create --seed" completes
    Then "blobs/v1/names/" holds 2 image blobs
    And the session's "spill/" directory holds 1 file
    And dsh.db holds 2 image-part events and 1 spilled tool-result event for the session
    And "images" lists both image blobs as distinct absolute paths that exist

  Scenario: interrupted chunked delete
    Given dsh built with "-tags testhook" and the driver built with "-tags testhook,e2e" into a temp dir
    And a temp home
    And a session written by "large"
    When "delete-begin" of that session prints "chunk=1" and "worker=<pid>"
    And "kill" terminates the worker
    Then the worker is gone
    And dsh.db, read without recovery, opens cleanly and still holds the tombstoned session's remaining rows
    When a following "delete" of that session runs
    Then it removes the remaining rows from dsh.db and leaves no spill files
    And it reports "session/not-found" for the already tombstoned session

  Scenario: templates run through the gate host's shell
    Given dsh built with "-tags testhook" and the driver built with "-tags testhook,e2e" into a temp dir
    And the claude stand-in built with "-tags e2e" installed as "claude" in a stub directory
    And a temp home whose path holds a space and shell metacharacters
    When each START/verb template of "guarded-dh-s-16.env" is run, placeholders expanded, through the gate host's shell with the driver directory first on PATH
    Then the driver is found without a path and every verb exits 0 with its documented line
    And every STORE template of "guarded-dh-s-16.env" was run

  Scenario: driver absent from release builds
    Given "cmd/dsh"
    When go list -deps runs without tags
    Then the dsh session store is listed
    And no "internal/testkit/scenariodriver" package is listed
    And go list -deps of the driver command with "-tags testhook,e2e" does list it
