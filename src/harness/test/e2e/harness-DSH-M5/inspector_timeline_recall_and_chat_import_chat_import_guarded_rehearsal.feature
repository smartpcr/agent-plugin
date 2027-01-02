@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-chat-import-guarded-rehearsal @setup-inline
Feature: Chat Import Guarded Rehearsal
  Stage 9.6 authors DH-E-XINSPECT-4 and its guarded batch 56.10. The suite runs that scenario test itself, on the built
  dsh in a real Chromium. A generated export and a local client always play the vendor's two services: the suite never
  reads DSH_VENDOR_CHAT_EXPORT. Only an operator's guarded batch 56.10 takes a real export, and until one does the
  stage's own row stays "dropped".

  Scenario: Real export imported twice
    Given a generated export and a local Claude client that stand in for the vendor's services
    And the browser and the Claude Code route pass their preflights before the first import
    When "DH-E-XINSPECT-4" runs on the built dsh
    Then it passed for that dsh and nothing was skipped
    And the export, the client and the owner's home were the suite's own, not this host's
    And its E is what a dry run of this export marks "import", with the same skipped and omitted figures
    And the form's import stored exactly E in an empty home, and the command's import added none
    And the scenario's own checks cover "the form of a host with x.chat-import on, the page's report held to the plan, the command reporting all of E as already imported"
    And those checks refuse a page whose report differs, as "TestChatSessionsAreKnownByConversation" proves
    And the three conversations opened are different ones of E

  Scenario: Host killed during a form import of the real export
    Given a generated export and a local Claude client that stand in for the vendor's services
    And the browser and the Claude Code route pass their preflights before the first import
    When "DH-E-XINSPECT-4" runs on the built dsh
    Then it passed for that dsh and nothing was skipped
    And the export, the client and the owner's home were the suite's own, not this host's
    And each of at most 3 tries began with an empty home of its own, and only the last one counted
    And the killed host left a proper, non-empty part of E and one staging file
    And after the restart the same part was listed, and the second form import stored exactly the rest
    And the scenario's own checks cover "the kill while the page shows some of E, no half-written session, the empty staging folder after the restart"
    And the kill's trigger is proved by "TestChatKillTrigger"
    And where every import ends before its kill, the row fails after 3 tries with "the import ended before the kill"
    And the gate finds no fault in the listings of this run

  Scenario: The export preflight chooses three different conversations or refuses
    Given the dry-run plans of the preflight's own test
      | plan                            | features                | answer                       |
      | one feature each                | a: i, b: s, c: r        | image a, search b, reply c   |
      | one with two features           | a: is, b: i, c: r       | image b, search a, reply c   |
      | two with all three              | a: is, b: sr            | refused: a regenerated reply |
      | only a skipped one has a search | a: i, b: s, c: r; not b | refused: a web search        |
    When the preflight's choice runs on each
    Then each plan gets its answer
    And an export of "two with all three" ends DH-E-XINSPECT-4 as "fail (preflight: vendor-chat-export)", naming "a regenerated reply"
    And an export of "only a skipped one has a search" ends DH-E-XINSPECT-4 as "fail (preflight: vendor-chat-export)", naming "a web search"

  Scenario: A missing export or a failed preflight starts no import
    When "DH-E-XINSPECT-4" runs with each service missing in turn
    Then the runs end before any import
      | missing                      | outcome                                                |
      | no export is named           | dropped (environment unavailable: vendor-chat-export) |
      | the export is no ZIP         | fail (preflight: vendor-chat-export)                   |
      | the export lists nothing     | fail (preflight: vendor-chat-export)                   |
      | no browser starts            | fail (preflight: chromium)                             |
    And the route preflight fails on a signed-out Claude Code, which the gate records as "fail (preflight: model-route-claude-code)"
    And the committed row of DH-E-XINSPECT-4 reads "dropped (environment unavailable: vendor-chat-export)" as a rehearsal

  Scenario: Scratch homes only, every try included
    Given the committed batch record with home 1, a try that ended before the kill and a counted try
    Then every written path, the killed try's staging file included, is under the home of its own step or try
    And all three homes are recorded as gone and the owner's session list is unchanged
    When the gate reads the record and one altered copy for each refusal
    Then it accepts the record
    And it refuses each altered copy
      | copy                        |
      | a path outside every home   |
      | a path in another try's home |
      | no removal line             |
      | a fourth try                |
      | no counted try              |
