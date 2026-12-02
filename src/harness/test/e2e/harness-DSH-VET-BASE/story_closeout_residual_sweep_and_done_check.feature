@story-harness:DSH-VET-BASE @phase-story-closeout @stage-residual-sweep-and-done-check @setup-inline
Feature: Residual sweep and done check
  Stage 4.1 of harness:DSH-VET-BASE sweeps up any finding no earlier slice
  matched and then runs the story's Done-when check on the branch as Forge
  prepared it (operator pin 1): the 18 vet runs exit 0, the harness gate passes
  gofmt and vet, the exception ledger grew only by the reasoned unsafe
  directives and, under operator pin 4, by Stage 3.4's scenarioimport directives
  on the 12 R3 files, the touched packages pass under -race, and the story never
  touched the gate or an evidence record. The gate is run with --through vet
  only (gates 1 and 2), never the full gate or a lane.

  Scenario: all 18 runs exit 0 on the final commit
    Given the story's final commit as Forge prepared the branch, carrying every stage's implementation commit
    And hg.exe built from that commit's tools/harness-gate
    When the gate's 18 vet runs execute from src/go, src/sdk and src/harness
    Then the runs are exactly the 3 modules times the 3 tag sets, each with and without the vettool
    And all 18 exit 0 and report no finding

  Scenario: full gate reaches gate 2 and passes it
    Given the story's final commit as Forge prepared the branch, carrying every stage's implementation commit
    When the harness gate runs its gofmt and vet gates with --through vet
    Then gofmt -l over src/go, src/sdk and src/harness prints no file and gate 1 passes
    And gate 2 passes, the gate exits 0 and prints its exceptions: line

  Scenario: final exception total within the allowance
    Given the baseline exceptions: 101 line of architecture.md A-8 from the committed golden
    And the //lint:ignore directives added and removed in Go files between 8caba586 and the final commit
    When the final commit's exceptions: line is compared with the baseline
    Then no directive was removed and every added directive is a reasoned typeassert directive on an unsafe import or a Stage 3.4 scenarioimport directive in one of the 12 R3 files
    And the scenarioimport directives added are exactly the 60 of the Stage 3.4 census
    And the line equals the baseline with typeassert grown by the unsafe directives, scenarioimport grown by the R3 directives, and no other bucket changed

  Scenario: touched packages pass under race
    Given the union of packages the story's implementation commits touched, by module
    When go test -race runs over that set on the final commit from each module, with the tag-only e2e packages compiled under -tags=e2e
    Then every run exits 0 with no data race
    And every touched package reports ok or has no test files

  Scenario: gate and evidence untouched across the story
    Given commit 8caba586 and the final commit
    When git diff --quiet 8caba586 -- tools/harness-gate and git diff --name-only 8caba586 run
    Then the gate is byte-identical to 8caba586, or every commit that changed it since is outside the story and the gate equals the last of them
    And no evidence record, closure.md, built-through marker or impl.md in the diff was changed by a story commit
    And no story commit adds a baseline or exemption file or a //lint:file-ignore line
