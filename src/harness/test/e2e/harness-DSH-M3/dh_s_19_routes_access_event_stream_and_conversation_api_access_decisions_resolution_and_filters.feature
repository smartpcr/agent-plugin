@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-access-decisions-resolution-and-filters @setup-compose
Feature: Access decisions, resolution and filters
  An On rule resolves its Session and Workspace parameters to resources before
  host.access decides, so an unknown resource is 404 before any decision; the
  owner-only service allows the owner (access/owner) and denies every other
  principal (access/no-policy); a list route's Filter keeps everything for the
  owner and nothing for anyone else.

  # DH-T-API-11; TC-03a. Proof: in-process, fake resolver.
  Scenario: Non-owner denied with no policy
    Given a principal {Kind: "share", ID: "p1"}
    And a route with On(Session("sid")) resolved by a fake resolver
    When the pipeline decides
    Then it answers 403 access/denied with decision reason access/no-policy
    And the owner principal is allowed with access/owner

  # DH-T-API-12; TC-03a. Proof: in-process, fake resolver.
  Scenario: Unknown session answers 404 before deciding
    Given a fake session resolver that knows "s1" only
    When "GET /sessions/s2" is driven through the pipeline
    Then it answers 404
    And Decide is not called

  # DH-T-API-13; TC-03s. Proof: service:sqlite-embedded under testkit/temphome.
  Scenario: Filter over a stored session list
    Given a session store in t.TempDir() holding three sessions in two workspaces
    When Filter(ctx, OwnerPrincipal(), "session") is applied to query.List
    Then all three are returned for the owner
    And none are returned for a non-owner principal
