@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-HOST-2 @TC-22s @venue:acceptance
Feature: DH-E-HOST-2 -- The network listener: TLS, a path prefix, a proxy and renewal
  impl.md step 22.2, run at the acceptance venue by implementation-plan Stage
  5.3. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestNetworkListenerTLSPrefixAndRenewal of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Network listener behind the trusted TLS proxy
    Given the browser preflight passes
    Then the bridge runs TestNetworkListenerTLSPrefixAndRenewal for DH-E-HOST-2 and the row reads passed
