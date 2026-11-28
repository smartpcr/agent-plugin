@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-access-rule-contract-and-principal-rename @setup-compose
Feature: Access rule contract and principal rename
  The access package declares the rule a route carries (Owner, On, Admitted,
  Public) apart from the principal a request acts as; the owner principal
  constructor is now OwnerPrincipal, and every M2 host package still passes.

  # proof: in-process; deps: none (TC-03a)
  Scenario: Owner rule and owner principal are distinct
    Given access.Owner() and access.OwnerPrincipal()
    When the test inspects them
    Then the first is a non-zero Rule of kind "owner"
    And the second is a Principal with IsOwner() true and an empty ID
    And a zero-value access.Rule reports IsZero() true

  # proof: in-process; deps: none (TC-03a)
  Scenario: Public needs a class and a reason
    Given the public rule inputs:
      | class     | reason        |
      | anonymous |               |
      |           | sign-in link  |
      | callback  | auth callback |
    When each public rule is constructed
    Then construction of class "anonymous" with reason "" fails naming "reason"
    And construction of class "" with reason "sign-in link" fails naming "class"
    And construction of class "callback" with reason "auth callback" succeeds as a public rule

  # proof: service:loopback-http; deps: ephemeral loopback sockets opened by the M2 listener tests (M3-C-13; TC-01s)
  Scenario: M2 host groups still pass after the rename
    Given the migrated tree and an ephemeral IPv4 loopback socket on port 0
    When go test ./internal/host/... runs on this lane
    Then every package under internal/host passes
    And the listener test "TestBindTable" in package "internal/host/listen" passes
