@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-language-servers-for-code-navigation @setup-inline
Feature: Language servers for code navigation (harness:DSH-M5 Stage 5.5)
  The lsp tool (DH-D-CONNECT-5, C193) reads a workspace file, converts the
  model's one-based character column to the protocol's UTF-16 offset, and asks
  lsp.service, which routes by extension to an lsp.stdio provider. The provider
  runs the server as a real stdio child: it restarts a crashed server once and
  replays the open-document table to it, and stops a server that stays idle
  past its timeout. Every scenario runs the real stub-lsp program, built into a
  temp directory and set as the server's command, never found on PATH.

  # proof: service:stub-children; deps: stublsp test binary
  # Scope: this proves one restart and that the retried document is re-sent
  # before the definition. It does not prove replay of the open-document table
  # (each call opens and closes its own document, so the wire is the same
  # without replay); that stays open in implementation-plan.md, Stage 5.5.
  Scenario: Crashed server restarted once
    Given a temporary workspace with the navigation fixture "a.go"
    And stublsp that crashes on navigation request 2
    When two definition calls run for "Target" on line 5 of "a.go"
    Then both definition calls answer "a.go:3:6"
    And the language server was started exactly 2 times
    And the first server process is gone
    And the restarted server was re-sent the document "a.go" before the definition, with the table's version and text
    And the provider reports 1 running server

  # proof: service:stub-children; deps: stublsp, testkit/clock, procwait
  Scenario: Idle server exits
    Given a temporary workspace with the navigation fixture "a.go"
    And stublsp with an idle timeout of 1 minute on the fake clock
    And a definition call for "Target" on line 5 of "a.go" has started the server
    And the server is still running after 59 seconds without a request
    When no request arrives for 2 minutes
    Then the server process is gone
    And the provider reports 0 running servers
    And the idle server was asked to shut down and exit

  # proof: service:tempfs; deps: t.TempDir(), stublsp
  Scenario: Non-BMP positions converted
    Given a temporary workspace file "a.go" whose line 3 is:
      """
      var mood = "😀🎉"; var Target = 1
      """
    And stublsp
    When definition is requested at the character column of "Target" on line 3 of "a.go"
    Then the UTF-16 offset sent to stublsp counts each emoji as 2 units
    And the returned location maps back to the same line and character column
