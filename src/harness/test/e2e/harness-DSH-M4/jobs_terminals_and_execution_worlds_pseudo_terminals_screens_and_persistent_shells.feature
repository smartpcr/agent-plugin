@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-pseudo-terminals-screens-and-persistent-shells @setup-inline
Feature: Pseudo terminals, screens and persistent shells
  A terminal session runs a real shell in a pseudo-terminal (ConPTY on Windows,
  a POSIX pty on Linux), feeds its bytes to a host-side screen that any number
  of readers can attach to, and the persistent shell tool keeps one such shell
  per agent so its directory and variables carry from call to call.

  Rows tagged @lane-windows run on the win.ps1 lane (this host when it is
  Windows); rows tagged @lane-linux run on the wsl.sh lane: natively on Linux,
  or, from a Windows host, by cross-compiling this suite and running the row
  inside WSL. A missing lane fails the row; nothing is skipped.

  @lane-windows @conpty
  Scenario: ConPTY session on native Windows
    Given the win.ps1 lane, non-elevated, with "ver" and a ConPTY probe passing preflight
    When a terminal session runs "pwsh -NoProfile" and echoes "ready"
    Then the screen text contains "ready"
    And a resize to 90 columns by 25 rows is reported to the child
    And closing the session leaves no child in the job object

  @lane-linux @wsl-pty
  Scenario: POSIX pty session under WSL
    Given the wsl.sh lane
    When "bash --noprofile" runs in a pty and prints "$TERM"
    Then the screen shows the configured terminal type
    And Attach from a second reader receives the same frames

  Scenario: Screen serializer restores a view
    Given a recorded byte stream with colour, cursor moves and an alternate screen
    When it is fed to the screen and serialized
    Then the output equals "testdata/screen/restore.golden"
    And the serialized output restores the same view on a fresh screen

  @lane-linux @wsl-persistent
  Scenario: Persistent shell keeps state between calls
    Given the wsl.sh lane
    And a persistent "bash" session
    When call 1 runs "cd /tmp && export X=1"
    # The trailing sleep only keeps call 2 in its shell long enough for the
    # third call to arrive while it runs; it prints nothing.
    And call 2 runs "pwd; echo $X; sleep 1" while a third call "echo third" is queued behind it
    Then call 2 prints "/tmp" and "1"
    And the third queued call waits for the second
