@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-remote-watch-terminal-location-and-prompt-commands @setup-inline
Feature: Remote watch, terminal location and prompt commands (harness:DSH-M5 Stage 2.3)
  A remote directory is watched through the SSH world's helper (DH-D-SANDBOX-10,
  C168): changes stream on a yamux stream of their own, a helper that cannot
  watch is polled instead, and a lost connection is redialled and followed by a
  resync. A command-line session names its tmux pane only when the pane answers
  a probe through the shell seam (DH-D-CONTEXT-11, C165). An MCP server's prompt
  template is the person's command /mcp:<server>:<prompt>, never a model tool
  (DH-D-CONNECT-10, C169). Every service is started by the test: the fake ssh
  and the stub MCP server are real programs built into temp directories.

  # proof: service:fake-ssh; deps: testkit/fakessh started and closed by the test
  Scenario: Remote watch resyncs after reconnect
    Given a fake ssh remote whose helper watches, with a drop-connection switch
    And a watch on the remote directory is started
    Then the watch stream says mode "notify"
    When the file "one" is created on the remote
    Then the watcher reports create "one"
    When the connection is dropped
    And the file "two" is created on the remote
    And the connection is restored
    Then the watcher reports resync
    And the watcher reports create "two"
    When the file "three" is created on the remote
    Then the watcher reports create "three"
    And the watcher reported exactly, in order:
      | kind   | name  |
      | create | one   |
      | resync |       |
      | create | two   |
      | create | three |
    And the connection was dialled 2 times

  # proof: service:fake-ssh; deps: testkit/fakessh, testkit/clock
  Scenario Outline: Polling fallback when the helper cannot watch
    Given a fake ssh remote whose helper <helper>
    And the remote directory holds the file "notes.txt" of 10 bytes
    And a watch on the remote directory is started, polling every 1 second on the fake clock
    Then the watch stream says mode "poll"
    When the file "notes.txt" is rewritten with 20 bytes on the remote
    Then the watcher reports change "notes.txt" within 2 poll intervals of the fake clock
    When the file "notes.txt" is removed on the remote
    Then the watcher reports remove "notes.txt" within 2 poll intervals of the fake clock

    Examples:
      | helper                    |
      | reports watch unsupported |
      | predates fs.watch         |

  # proof: in-process; deps: none -- fake shell results
  Scenario: Terminal line needs a pane answer
    Given case "a": the host is in pane "%3" on terminal "/dev/pts/7" and the probe answers pane "%3" on that terminal
    And case "b": the host is in pane "%3" on terminal "/dev/pts/7" and the session's sandbox policy denies the probe
    And case "c": the host inherits only TMUX and the probe would answer pane "%3"
    When the context line is built for each case
    Then case "a" yields a line starting "terminal: tmux pane %3"
    And case "b" yields no line
    And case "b" started no shell command and its error says "denied"
    And case "c" yields no line
    And case "c" ran no probe

  # proof: service:stub-mcp; deps: testkit/stubmcp over stdio, started by the test
  Scenario: Prompt becomes a human command, not a tool
    Given the stub MCP server is built as a stdio program exposing the prompt "review(file)"
    When the fleet starts with the stub as server "stub"
    Then "/mcp:stub:review" is in the human command list
    And the command "/mcp:stub:review" takes the required string argument "file"
    And the model tool list has "mcp__stub__echo" and no prompt entry
    When the owner runs "/mcp:stub:review" with arguments '{"focus":"errors"}'
    Then the command is refused as invalid and nothing is sent
    When the owner runs "/mcp:stub:review" with arguments '{"file":"main.go"}'
    Then the owner's next-turn message is prompt "review" of server "stub" rendered as "Review main.go."
