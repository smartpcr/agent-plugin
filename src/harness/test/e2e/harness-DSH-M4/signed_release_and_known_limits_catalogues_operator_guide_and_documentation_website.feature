@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-catalogues-operator-guide-and-documentation-website @setup-inline
Feature: Catalogues, operator guide and documentation website (Stage 9.1, DH-S-46)
  The six reference catalogues are regenerated from the registries of the built
  binary and must equal the committed files; Hugo is pinned in the tools module
  only; the operator guide renders to its golden; and the site that docs.yml
  deploys answers with the guide, the catalogues, the protocol reference and the
  deployed commit.

  The four @venue:gate rows are Phase 14 gate rows: nothing reaches GitHub
  Releases or Pages. The @venue:guarded row is the Phase 15 first Pages
  deployment; it runs only when the operator selects the guarded venue
  (DSH_E2E_VENUES, or a Pages URL in DSH_PAGES_URL), and
  then a failed website-host preflight fails it; it is never skipped.

  @TC-36 @proof:golden @venue:gate
  Scenario: Six catalogues equal the committed files
    Given the registries of the built binary
    When tools/catalog regenerates tools, events, configuration, services, commands and persisted types
    Then the index and the six catalogues are rendered
    And each output equals its committed file under "docs/reference" byte for byte
    And no committed page under "docs/reference" is left ungenerated
    When a fake tool "zz_fake_tool" is added to the registry and the catalogues are regenerated
    Then the tools catalogue differs from its committed file and lists "zz_fake_tool"
    And every other catalogue is unchanged by the fake tool

  @TC-36 @proof:service:go-toolchain @venue:gate @edge
  Scenario: Hugo stays out of the product module
    Given the committed "src/harness/go.mod" and the tools module "tools/hugo/go.mod"
    When the dependency guard reads them and runs "go list -deps ./cmd/dsh"
    Then Hugo is pinned as a tool in "tools/hugo/go.mod"
    And "src/harness/go.mod" does not require Hugo
    And of every committed go.mod only "tools/hugo/go.mod" requires Hugo
    And the dsh dependency list names cmd/dsh and no Hugo package

  @TC-36 @proof:golden @venue:gate
  Scenario: Operator guide covers the lifecycle
    Given the built site
    When the guide page "operator/guide" is rendered
    Then it equals its golden "tools/hugo/testdata/site/operator-guide.golden"
    And it contains the sections install, first start, upgrade, uninstall and runtime prerequisites
    And the uninstall section states that the harness home is kept
    But a rendered guide whose uninstall section drops the harness home fails the lifecycle check

  @TC-36 @proof:service:loopback-http @venue:gate
  Scenario: Deployment artifact serves the guide and the catalogues (local host, not the live deployment)
    Given the site artifact docs.yml deploys, served by an in-process host under the baseURL path
    When the artifact's site URL is fetched
    Then it returns 200
    And the index links the operator guide, the catalogues and the protocol reference
    And every linked page returns 200
    And the artifact holds no commit of its own, only the one docs.yml records from GITHUB_SHA

  @TC-36 @proof:service:website-host @venue:guarded
  Scenario: First deployment live
    Given the Pages deployment
    When the site URL is fetched
    Then it returns 200
    And the index links the operator guide, the catalogues and the protocol reference
    And every linked page returns 200
    And the deployed commit equals the recorded one
    And the deployment is not blocked by the missing known-limits pages, which the index does not yet link
