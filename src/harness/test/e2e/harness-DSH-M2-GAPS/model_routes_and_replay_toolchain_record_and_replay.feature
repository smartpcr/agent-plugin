@story-harness:DSH-M2-GAPS @phase-model-routes-and-replay @stage-toolchain-record-and-replay @setup-inline
Feature: Toolchain record and replay
  TOOLCHAIN-1 gains a record path and a committed replay directory layout, and
  TOOLCHAIN-2's replay clause gains `dsh headless --replay` to run. Every
  scenario is keyless and offline: the release dsh, claude-standin and
  dsh-replay are built by the suite, every home is an empty temp directory and
  every model-key variable is removed. Probes that need a package's unexported
  seams are compiled into that package with `go test -overlay`, so no file of
  the tree is added or changed.

  The plan's record fixture, claudecode/testdata/tool-ran.jsonl, is a client
  that ran a tool itself: the claude-code route refuses it as
  llm/client-contract (DH-ADR-LLM-10), so it can never yield a recording. The
  suite runs record over tool-ran.jsonl exactly as the plan names it and asserts
  that fail-closed outcome (exit 1, nothing written), and proves the
  successful record path with text.jsonl, the fixture dsh-replay's own
  TestTemplatesRunTheFront records. Which fixture the plan should name is an
  open question for the stage owner.

  Scenario: keyless release replay passes
    Given a release dsh built with no tags and every home pointed at an empty temp dir
    When "dsh headless --replay" runs the committed rehearsal-replay scenario
    Then the run exits 0
    And the run reports neither "replay/unscripted" nor "replay/unconsumed"
    And every model reply of the run is served by the replay route
    And the kept workspace copy equals the scenario's workspace.expected
    And the committed rehearsal-replay directory is unchanged

  Scenario Outline: replay failures are exit 1
    Given a release dsh built with no tags and every home pointed at an empty temp dir
    And a copy of rehearsal-replay tampered with "<tamper>"
    When "dsh headless --replay" runs the tampered copy
    Then the run exits 1
    And the run output names "<failure>"

    Examples:
      | tamper                       | failure            |
      | one extra recorded turn      | replay/unconsumed  |
      | a truncated session.jsonl    | replay/unscripted  |
      | an edited workspace.expected | README.md: differs |

  Scenario Outline: bad replay usage is exit 64
    Given a release dsh built with no tags and every home pointed at an empty temp dir
    And the headless words "<usage>"
    When dsh headless parses the words in-process
    Then any parse refusal of the words is cli/usage
    And no llm.replay entry is configured for them
    When the release dsh runs "headless --json" with the words
    Then the run exits 64
    And the run output names "cli/usage"
    And no route is started

    Examples:
      | usage                                   |
      | --replay combined with --session        |
      | --replay of a missing directory         |
      | --replay of a scenario.json with an unknown field |

  Scenario: --replay never reaches a live route
    Given a valid scenario directory copied from rehearsal-replay
    When the headless run builds its launcher layer for "--replay <dir> --json"
    Then the layer is one root insert of exactly one item
    And that item is named "llm.replay" with id "replay" and no children
    And its config names the scenario directory and the manifest's route and model
    And the same words with --session build no launcher layer

  Scenario: manifest move is schema-neutral
    Given every committed scenario.json under src/harness
    When each is decoded by replay.ReadScenario and by fixture.ReadManifest
    Then both decodes are equal field by field
    And every decoded field equals the committed JSON value
    And the existing fixture package tests pass unchanged

  Scenario: committed rehearsal oracles stay as committed
    Given the committed rehearsal-replay with its log.expected.jsonl and requests.expected
    When the replay-tagged test/replay suite replays it keyless
    Then every oracle test of rehearsal-replay passes
    And no file of rehearsal-replay or test/replay/testdata is rewritten

  Scenario: seed-only live directory is skipped, never passed
    Given a temp testdata root holding a recorded copy, a live seed "toolchain-1", a layered dir and a broken dir
    When classify runs on each and the per-entry driver runs over the root with DSH_REPLAY_REFRESH=1
    Then the kinds are recorded, seed, layered and an error
    And the seed subtest is skipped with "toolchain-1 skipped (unrecorded live seed)"
    And the layered subtest is skipped
    And the broken subtest fails
    And only the recorded dir reaches play
    And the seed dir's files and bytes are unchanged

  Scenario: committed toolchain-1 seed keeps the replay suite green
    Given the committed test/replay/testdata/toolchain-1 has no session.jsonl
    When "go test -tags replay ./test/replay/..." runs in the worktree with no operator recording
    Then the replay packages exit 0
    And toolchain-1 is SKIP with "unrecorded live seed" in both oracle tests
    And every recorded scenario passes both oracle tests

  Scenario: record writes only after comparison
    Given a release dsh, claude-standin playing "text.jsonl" and dsh-replay
    And a fresh copy of toolchain-1
    When "dsh-replay record --program <claude-standin>" runs on the copy
    Then dsh-replay exits 0
    And its stdout has "toolchain-1 executed"
    And the copy gains session.jsonl, log.expected.jsonl and requests.expected
    And "dsh-replay replay" of the recorded copy prints "toolchain-1 executed"
    Given a fresh copy of toolchain-1 whose workspace.expected the run cannot leave
    When "dsh-replay record --program <claude-standin>" runs on the copy
    Then dsh-replay exits 1
    And the copy is unchanged

  Scenario: record over the plan's tool-ran.jsonl fixture fails closed and writes nothing
    Given a release dsh, claude-standin playing "tool-ran.jsonl" and dsh-replay
    And a fresh copy of toolchain-1
    When "dsh-replay record --program <claude-standin>" runs on the copy
    Then dsh-replay exits 1
    And the run output names "llm/client-contract"
    And its stdout lacks "toolchain-1 executed"
    And the copy is unchanged

  Scenario: TOOLCHAIN-2 replay clause no longer OPEN
    Given replayCheckAt pointed at the repository with a host fake bin that exits 0, one that exits 1 and a foreign-platform bin
    When (*Config).replay runs over each artifact list
    Then the passing clause prints "replay of" the host bin "passed"
    And the failing clause returns the host bin's replay failure
    And no clause prints "OPEN, not built"
    And the foreign-platform bin is never executed
    And the release dsh built in the test passes the same clause on the committed rehearsal-replay
