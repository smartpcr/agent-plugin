@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-seatbelt-and-windows-restricted-token-backends @setup-inline
Feature: Seatbelt and Windows restricted token backends
  Each platform confines a command with its own backend: Seatbelt on macOS (a
  profile built as a pure function of the policy), a write-restricted token on
  Windows (each directory's access list changed only after the change is
  journalled, and undone by `dsh sandbox cleanup`), and bubblewrap on Linux,
  which unshares the network but still admits the call's tool endpoint.

  Rows tagged @lane-windows run on the win.ps1 lane (this host when it is
  Windows); rows tagged @lane-linux run on the wsl.sh lane: natively on Linux,
  or, from a Windows host, by cross-compiling this suite and running the row
  inside WSL. Untagged rows run on every lane. A missing lane fails the row;
  nothing is skipped.

  @DH-T-SANDBOX-6 @golden
  Scenario: Seatbelt profile text stable
    Given a workspace-write policy with one writable root, network denied and the tool endpoint's directory admitted
    When the darwin profile builder runs as a pure function on this lane
    Then the profile equals the committed "internal/world/sandbox/local/testdata/sandbox/seatbelt.golden"
    And building the profile again gives the same text

  @lane-windows @DH-T-SANDBOX-8 @INV-5
  Scenario: ACL grant journalled before applied and undone
    Given the win.ps1 lane, non-elevated, with a temp home and a scratch directory
    When a restricted-token preparation of the scratch directory is killed between its journal insert and its grant
    Then the home's grant journal holds one "intent" row for the scratch directory
    And the scratch directory's ACL equals its pre-run ACL
    When `dsh sandbox cleanup` runs
    Then cleanup reports the scratch directory undone and nothing left
    And the scratch directory's ACL equals its pre-run ACL
    And the home's grant journal is empty

  @lane-linux @DH-T-SANDBOX-13
  Scenario: Endpoint reachable, network denied inside bwrap
    Given the wsl.sh lane with `bwrap --version` passing preflight
    And dsh headless on a temp home under a read-only, network-denied policy whose bash tool runs `dsh tool call list_session` then `curl http://1.1.1.1`
    When the turn runs
    Then the dsh run exits 0
    And exactly one endpoint call is logged, for tool "list_session" with outcome "ok"
    And the script's `dsh tool call list_session` exited 0
    And the script's curl to http://1.1.1.1 failed
    And the shell result is confined by "bwrap" with the typed denial report "network-denied"
