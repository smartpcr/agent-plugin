@story-harness:DSH-M4 @phase-m4-entry-and-gate-scaffolding @stage-boundary-rules-and-cross-build-matrix @setup-compose
Feature: Boundary rules and the cross-build matrix (harness:DSH-M4 Stage 1.2)
  M4 rule 1 keeps each foreign protocol behind one importer and Hugo out of
  cmd/dsh; the cross-compile gate builds cmd/dsh for six targets with
  CGO_ENABLED=0 and fails on any unreviewed cgo file in its graph.

  # proof: in-process; deps: none -- import graph from committed fixture loaded in memory
  Scenario: Second importer of a foreign protocol rejected
    Given an archtest fixture package graph in "testdata/protocols" where "internal/world/terminal" imports "github.com/creack/pty"
    When the archtest rule set runs over the fixture
    Then exactly one violation names "internal/world/terminal" and rule "one importer"
    And the one-importer rule over the committed harness tree yields no violation

  # proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain
  Scenario: Release targets build without cgo
    Given the repository at HEAD and the cross-compile gate's target matrix
    When the cross-compile gate runs every target
    Then 6 CGO_ENABLED=0 builds of "cmd/dsh" succeed
    And the unreviewed cgo-file listing is empty for every target

  # proof: service:go-toolchain; deps: go-toolchain for go list -deps; filesystem via t.TempDir()
  Scenario: Hugo never linked into dsh
    Given a scratch module in a temp dir whose cmd/dsh main imports the Hugo package "github.com/gohugoio/hugo/hugolib"
    When the Hugo dependency rule runs against the scratch module
    Then it fails naming the Hugo import path "github.com/gohugoio/hugo/hugolib"
    When the Hugo dependency rule runs against "src/harness/cmd/dsh"
    Then it passes
