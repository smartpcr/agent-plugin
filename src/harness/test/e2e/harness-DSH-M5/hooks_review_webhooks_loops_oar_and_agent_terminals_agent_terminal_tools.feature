@story-harness:DSH-M5 @phase-hooks-review-webhooks-loops-oar-and-agent-terminals @stage-agent-terminal-tools @setup-inline
Feature: Agent Terminal Tools
  The first three scenarios run dsh web in the test's process with the shipped
  x.termtools bundle, a scripted model and the machine's own pseudo-terminal. The last
  two read this stage's merged pull request and the lane files it left.

  @proof:service:pty @venue:gate
  Scenario: Model terminal round-trip
    Given a dsh web host with the x.termtools bundle turned on and a real pseudo-terminal
    When the model opens a terminal, sends "echo hi" and reads it
    Then the read contains the line "hi"
    And after the model closes it no terminal is listed and no shell process is left

  @proof:service:pty @venue:gate @edge
  Scenario: Takeover transfers control
    Given a dsh web host with the x.termtools bundle turned on and a real pseudo-terminal
    And a terminal that the model opened, which the agent controls
    When a person types "echo mine" into it through the browser's socket
    Then the terminal is under person control
    And a following terminal_send from the model fails "terminal/person-control" and types nothing
    And terminal_read still returns the screen, with the line "mine"
    And terminal_close reports "released" and the person's shell is still running
    And the shell ends when the person types "exit"

  @proof:in-process @venue:gate
  Scenario: User terminals hidden by default
    Given a dsh web host with the x.termtools bundle turned on and a real pseudo-terminal
    When the tool catalogue is listed
    Then it has the model's own terminal tools:
      | terminal_open   |
      | terminal_send   |
      | terminal_read   |
      | terminal_signal |
      | terminal_close  |
      | terminal_list   |
    And "user_terminal_list" and "user_terminal_read" are absent
    And a host whose layer sets readUserTerminals lists both

  @proof:service:github-test-repo @venue:gate
  Scenario: The agent terminal code is proved in WSL on the commit of its Windows record (P-248)
    Given this stage's pull request #943, read with gh, with origin/main and the PR head fetched
    And its latest "WSL proof without a lane (P-248)" block, which names H
    When the packages H changes, their pins on H and on the merge base, and the commits after H are read from git
    Then the block names H's merge base, and its packages and pins are those P-248 (5) gives for H
    And no changed package has a pin on H that is absent from the merge base, or higher there, which would be a pin the stage lowered
    And the block names no WSL lane record of this stage
    And every commit after H is a clean merge of main or changes only files under docs/
    And H is a later commit than "6c6435d88ea8549dbdfa436b1b6f99ea0695d192", so its Windows record no longer counts and Windows needs the runs that WSL needs
    And no run on H has a failure of the stage's own, and each started after H was committed
    And the last Tests run on H exits 0 with an ok line for every changed package that has tests, but for tests P-242 (4) sets aside
    And the last Tests run on H shows a PASS line for each of these tests:
      | TestModelTerminalRoundTrip              |
      | TestTakeoverTransfersControl            |
      | TestUserTerminalsHiddenByDefault        |
      | TestAPersonsControlLeavesReadAndRelease |
      | TestCloseOwnerReleasesATakenTerminal    |
    And the last Coverage run on H shows no failed rule, no paid-off pin and no failed test binary of a changed package but for tests set aside there, which "own failures:" names
    And every changed package that has statements and no pin has a figure of 85 or more in that run, or a fallback run whose counts reach 85%
    And every failed Pins run on H, the earlier ones included, failed only in tests P-242 (4) or P-248 (3) sets aside, and no run skips any other test
    And every changed package with a pin has a Pins run on H that exits 0 and whose counts reach the pin or the merge base's figure

  @proof:service:repo-files @venue:gate
  Scenario: The Windows lane files are filed unchanged and no lane file follows them (P-248 (1), (4))
    Given this stage's pull request #943, read with gh, with origin/main and the PR head fetched
    When the PR's own commits after "b3d9eb77380575243fe5bcfb569455c11ce654c0" and the lane files at the PR head are read from git
    Then the PR head has these lane files with these blobs:
      | win-6c6435d-20261227T0824Z.txt         | 22b42f74a04ef286a1f23509171d322abb9d1922 |
      | lanerun-win-6c6435d-20261227T0824Z.txt | 718cb360cdfb6bd94ff41f464e2525cbc9ade7dc |
      | alone-win-6c6435d-20261227T0824Z.txt   | 5a2c6e9429558b04f2ef4fed59239e193e13822f |
    And exactly one of those commits changes lane files, and its whole diff adds those three
    And no lane file at the PR head, in a subfolder either, is a WSL lane record or runner log of "6c6435d"
