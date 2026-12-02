@story-harness:DSH-VET-BASE @phase-non-test-source-repair @stage-ui-and-search-typeassert-with-claudestandin-spawn @setup-inline
Feature: UI and search typeassert with claudestandin spawn
  Stage 1.2 of harness:DSH-VET-BASE clears every DH-ADR-TOOLCHAIN-8 and SP-12
  finding in its slice (non-test files under src/harness/internal/ui/ and
  src/harness/internal/util/search/, internal/testkit/claudestandin and the
  s510 capture test) without touching the harness gate: renderer funcs check
  their node kind, the UI reads forms through web.FormAs, the search handle
  cache is an intrusive LRU, the two unsafe imports carry a reason naming the
  Windows API, and claudestandin starts its listing server through
  internal/world/subprocess instead of os/exec. The vet runs below are gates 1
  and 2 of the harness gate only (--through vet), never the full gate or a lane.

  Scenario: S2 slice vet-clean on Windows
    Given the stage branch on a Windows host with hg.exe built from the tree
    When the 18 vet runs execute from src/go, src/sdk and src/harness
    Then all 9 standard vet runs exit 0
    And no vettool run reports a DH-ADR-TOOLCHAIN-8 or SP-12 finding in the S2 slice
    And source_windows.go:13 and s510_capture_windows_test.go:9 carry no finding

  Scenario: renderer func rejects a wrong node
    Given (*nodes).heading called directly with a non-heading node
    When the renderer internal test "TestRendererFuncRejectsWrongNode" runs
    Then it passes, proving WalkStop and an error wrapping errNodeKind

  Scenario: html propagates the renderer error
    Given a *Renderer whose goldmark instance maps ast.KindParagraph to (*nodes).heading
    When the renderer internal test "TestHTMLPropagatesRendererError" runs
    Then it passes, proving nil output and that error with no fallback in html

  Scenario: Markdown falls back to escaped text
    Given a *Renderer whose goldmark instance maps ast.KindParagraph to (*nodes).heading
    When the renderer internal test "TestMarkdownFallsBackToEscapedText" runs
    Then it passes, proving the sanitized escaped pre fallback with no truncation notice

  Scenario: claudestandin stream unchanged across the swap
    Given the stub MCP child and the loopback response server
    When the pre-swap and post-swap claudestandin each run with --mcp-config, --session-id s-1, -p and stdin "hello"
    Then each exits 0 and the server saw the run with stdin "hello" and tools mcp__dsh__alpha, mcp__dsh__beta
    And each stdout with the cwd normalised equals testdata/stream.golden.jsonl
    And each record file reads started then exited

  Scenario: claudestandin start failure unchanged
    Given an --mcp-config naming a nonexistent command and the loopback response server
    When the pre-swap and post-swap claudestandin each run with that config
    Then each exits 1 with empty stdout and stderr starting with the start_failure golden
    And the response server was never called

  Scenario: claudestandin POST failure
    Given CLAUDESTANDIN_URL pointing at a loopback listener opened and closed in the test
    When the post-swap claudestandin runs with -p
    Then it exits 1 and stderr starts with "claudestandin:"

  Scenario: touched UI and search packages pass under race
    Given the typed holders, intrusive LRU and FormAs callers on this tree
    When go test -race -count=1 runs over the stage's UI, search and claudestandin packages
    Then every listed package passes with no data race

  Scenario: ledger grows by exactly the unsafe directives
    Given exceptionsBefore equal to the 101 baseline
    When the gate prints its exceptions: line on the stage head
    Then the gate's line equals the C2 probe's line on this tree
    And the C2 probe's line at the baseline commit 8caba586 equals the 101 baseline
    And across the stage commit typeassert grew by exactly its unsafe directives and every other bucket is unchanged
    And the baseline plus the stage's growth equals the committed 103 target golden
