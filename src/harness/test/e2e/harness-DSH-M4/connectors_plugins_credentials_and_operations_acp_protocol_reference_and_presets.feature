@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-acp-protocol-reference-and-presets @setup-inline
Feature: ACP Protocol Reference and Presets
  dsh speaks the Agent Client Protocol on stdio (acpserver over the ACP Go SDK),
  ships a protocol reference page and a TypeScript client generated from the
  committed schema, and keeps the acp profile disabled until DH-E-BUNDLE-5 has a
  recorded pass, except for the acceptance runner's own candidate launch.

  # TC-24 -- proof: in-process; deps: none (in-memory pipes)
  Scenario: ACP round trip over pipes
    Given acpserver serving an in-memory ACP client over io.Pipe with a model replying "hello from dsh"
    When the client initializes
    And the client opens a session
    And the client prompts "hi"
    And the client closes the session
    And the client closes the session again
    Then the initialize response carries the ACP protocol version and advertises close, list, resume and status but not loadSession
    And the prompt streamed "hello from dsh" and stopped with "end_turn"
    And every frame on the wire is a JSON-RPC 2.0 message following the ACP schema
    And both closes answered with a result and the second close is a no-op
    And the closed session reads as saved and a further prompt is refused as resource-not-found

  # proof: golden; deps: committed generated files
  Scenario: Protocol reference and TS client stable
    Given the committed protocol schema "src/sdk/protocol/schema.json"
    When the protocol generators run
    Then the generated "src/sdk/protocol/REFERENCE.md" equals its committed golden
    And the generated "src/sdk/typescript/protocol.ts" equals its committed golden
    And the reference names every method, error reason and type of the schema

  # proof: in-process; deps: none (enabling table fixture)
  Scenario: Profiles gated until BUNDLE-5 passes
    Given the boot loader with "--profile acp"
    And an enabling table fixture with no "DH-E-BUNDLE-5" pass recorded
    When boot runs
    Then boot refuses with exit status unavailable and a message naming "DH-E-BUNDLE-5"
    And boot stopped before touching the home
    And the enabling table is unchanged

  # proof: in-process; deps: none (enabling table, run ledger and environment injected)
  Scenario Outline: Acceptance-candidate boot is scoped to the runner (<case>)
    Given an injected enabling table without a "DH-E-BUNDLE-5" pass
    And an injected run ledger holding run "r39" for "DH-S-39" with scratch home "/h/r39"
    When boot runs "--profile acp" with DSH_ACCEPTANCE_RUN "<run>" and home "<home>"
    Then the launch <outcome>
    And the enabling table is unchanged

    Examples:
      | case                         | run | home     | outcome                                                                   |
      | a: no DSH_ACCEPTANCE_RUN     |     | /h/r39   | is refused naming "DH-E-BUNDLE-5" because "no pass is recorded"          |
      | b: r39 on its scratch home   | r39 | /h/r39   | boots with status "acceptance-candidate" for run "r39"                    |
      | c: r39 on the user's real home | r39 | ~        | is refused naming "DH-E-BUNDLE-5" because "not the run's scratch home"    |
      | d: an unknown run id         | r40 | /h/r39   | is refused naming "DH-E-BUNDLE-5" because "not a run of the acceptance runner's ledger" |
