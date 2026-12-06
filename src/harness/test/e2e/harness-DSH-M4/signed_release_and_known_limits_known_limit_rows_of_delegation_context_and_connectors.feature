@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-known-limit-rows-of-delegation-context-and-connectors @setup-inline
Feature: Known limit rows of delegation, context and connectors (Stage 9.4, DH-S-47 47.9..47.15 and D-7)
  The DH-S-47 publication set is built by `harness-trace limits` from the merged
  ledger plus the fixed D-7 list. Stage 9.4 publishes areas 47.9..47.15 and the
  two vendor contract gaps of tech-spec D-7 (M4-C-24), and proves the document
  and vendor-error surfaces those rows describe. Counts follow the plan as
  amended after DH-ADR-41: 47.14 holds 15 rows and the set 177 + 2 = 179 ids.

  @proof:golden
  Scenario: Per-area counts from the ledger
    Given the committed ledger "docs/harness/trace/ledger.jsonl"
    When the publication-set builder counts the areas 47.9..47.15
    Then the counts of 47.9, 47.10, 47.11, 47.12, 47.13, 47.14 and 47.15 are "26, 13, 30, 19, 3, 15, 2"
    And every area member is a ledger row with stage "DH-S-47"
    And each generated area page of 47.9..47.15 states its count and equals the committed page under "docs/harness/limits"
    And the set listing equals the committed golden "tools/harness-trace/testdata/limits/set.golden"

  @proof:golden
  Scenario: D-7 rows are members of the publication set exactly once
    Given the committed ledger "docs/harness/trace/ledger.jsonl"
    When the publication set is built
    Then "UP-DEBT-limit.packages.llm.llm-deepseek-account.4" is a member of group "D-7" exactly once
    And "UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245" is a member of group "D-7" exactly once
    And the committed ledger still records both D-7 ids with stage "DH-S-35" and class "unresolved"
    And the set lists both D-7 ids with their ledger stage "DH-S-35"
    And the set has 179 members and 179 unique ids
    And the D-7 page describes "UP-DEBT-limit.packages.llm.llm-deepseek-account.4" with "reasoning effort levels in the vendor's model listing"
    And the D-7 page describes "UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245" with "vendor business failure is shown with its numeric code"
    And the generated D-7 page equals the committed "docs/harness/limits/vendor-contract-gaps.md"
    And the set listing equals the committed golden "tools/harness-trace/testdata/limits/set.golden"

  @proof:service:loopback-http
  Scenario Outline: Vendor business code surfaces as the generic error (<envelope> envelope)
    Given a fake vendor endpoint on loopback returning HTTP 200 with business code "40001" in the <envelope> envelope
    When a turn calls the provider
    Then the vendor received exactly one request
    And the turn ends with the generic provider error "llm/server" on status 200 showing "40001"
    And the caller settled exactly one attempt carrying the same failure
    And the error carries no code-specific text

    Examples:
      | envelope |
      | business |
      | error    |

  @proof:in-process
  Scenario: Missing program named
    Given a PATH seam without "soffice"
    When the document tools run
    Then office_render, office_convert and office_recalculate each report "office/unavailable" naming "soffice"
    And no refused document tool wrote its output
