@story-harness:DSH-M5 @phase-m5-entry-and-gate-scaffolding @stage-m5-architecture-rules-and-default-off-composition @setup-inline
Feature: M5 architecture rules and default-off composition (harness:DSH-M5 Stage 1.3)
  C242 rule 7 allows subprocess.Spec{Detach: true} only in host/launch,
  host/openpath and the two test packages; rule 4 keeps chromedp, zstd and each
  cloud SDK behind its named importers in every build tag's graph; every shipped
  profile composes to its committed entry list with no experimental, cloud or web
  translation entry; and the default dsh build links no cloud SDK.

  # proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain (go run of an overlay probe until archtest.Detaches lands, then in-process) -- tree built in the test
  Scenario: Detach outside the allow-list rejected
    Given an in-memory harness tree where "internal/x/oar" sets "Detach: true" on a subprocess.Spec
    And "internal/host/openpath" sets "Detach: true" on a subprocess.Spec too
    When rule 7 evaluates the tree
    Then exactly one rule 7 violation names "internal/x/oar"
    And no rule 7 violation names "internal/host/openpath"

  # proof: in-process; deps: none
  Scenario: Second chromedp importer rejected
    Given an in-memory package graph where "internal/testkit/browser" and "internal/x/browsercdp" import "github.com/chromedp/chromedp"
    And "internal/media/browser/tools" imports "github.com/chromedp/chromedp" in that graph
    When rule 4 runs over the graph
    Then exactly one violation names "internal/media/browser/tools" and rule "single importer"

  # proof: golden; deps: committed composed-profile goldens
  Scenario: Shipped profiles compose no experimental entry
    Given every shipped profile stacked from the bundles under "internal/boot/profile/bundles"
    When each shipped profile is composed
    Then each profile's entry list equals its committed "testdata/composed/<profile>.golden"
    And no composed profile holds an "x." entry, "llm.bedrock", "llm.vertex", "llm.azure-entra" or a web translation provider

  # proof: service:go-toolchain; deps: the lane's Go 1.27.4 toolchain on win.ps1 and wsl.sh
  Scenario: Default build links no cloud module
    Given the repository at HEAD
    When "go list -deps ./cmd/dsh" runs without build tags
    Then the dependency list contains "cmd/dsh"
    And the dependency list contains no AWS, Google Cloud or Azure SDK path

  # proof: in-process; deps: none -- graphs built in the test
  Scenario: Build-tag rule flags a misplaced cloud import
    Given an in-memory default-build graph where untagged "internal/llm/route" imports "github.com/aws/aws-sdk-go-v2/config"
    And an in-memory "dsh_bedrock" graph where only "internal/llm/provider/bedrock" imports "github.com/aws/aws-sdk-go-v2/config"
    When rule 4 evaluates both graphs
    Then exactly one rule 4 violation names "internal/llm/route" in the default graph
    And rule 4 reports no violation over the "dsh_bedrock" graph
