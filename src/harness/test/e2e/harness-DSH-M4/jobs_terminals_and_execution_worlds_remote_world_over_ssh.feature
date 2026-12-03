@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-remote-world-over-ssh @setup-inline
Feature: Remote World over SSH
  The remote world (DH-S-28, DH-D-SANDBOX-8) runs the operator's OpenSSH client
  and carries a yamux session over its standard streams to the hidden
  `dsh ssh-helper` mode on the remote host. Every file body, program output and
  terminal is its own stream. A link that dies under a call fails typed
  (ssh/connection-lost; ssh/outcome-unknown when the call was mutating), and the
  next call dials a fresh helper. `dsh ssh install` uploads the helper and
  records a receipt in the home's dsh.db.

  service:fake-ssh is the test kit's fake OpenSSH client
  (internal/testkit/fakessh), built into a temp directory. It runs the helper in
  its own process over its standard streams, so the host side is exercised end
  to end with no network.

  # proof: service:fake-ssh; deps: fake ssh built by testkit/fakessh into a temp dir, put first on PATH
  Scenario: yamux streams over the fake ssh
    Given the fake ssh executable first on PATH
    And the remote workspace holds a 1048576-byte file "big.bin"
    When the connection opens three concurrent streams: a read of "big.bin", a run of the echo program and a terminal
    Then the read returned the bytes of "big.bin"
    And the run printed "echo: ok" then "bye" and exited 0
    And the terminal echoed "hello" and its program exited 0
    And the fake ssh started exactly 1 helper
    When the connection is closed
    Then the helper has exited and the connection is closed
    And a read of "big.bin" after the close fails with "ssh/closed"

  # proof: service:fake-ssh; deps: same fake executable
  Scenario: Connection loss is typed
    Given the fake ssh executable first on PATH
    And the remote workspace holds a 1048576-byte file "big.bin"
    And the remote workspace holds a 100-byte file "small.txt"
    And the fake ssh cuts the connection after 65536 bytes of helper output
    And the connection has reached its first helper
    When a remote read of "big.bin" is in flight when the fake ssh exits
    Then the in-flight read fails with "ssh/connection-lost" and not "ssh/outcome-unknown"
    When the next remote read of "small.txt" runs
    Then it returns the bytes of "small.txt"
    And the connection dialled 2 times and the fake ssh recorded 2 helper starts and 1 cut
    And the reconnected helper is a fresh instance

  # proof: service:ssh-scratch-account; deps: guarded venue (tools/harness-gate batch 28.3).
  # Provided instance (DSH_SSH_HOST_ALIAS set): the operator's scratch account
  # is reached through OpenSSH. The preflight is `ssh -o BatchMode=yes host true`,
  # the batch's three scenario tests run against it, and its home is listed
  # with the batch's ScratchListing.
  # Ephemeral instance (unset): a scratch account stood up for the run, no fake
  # ssh. Its home is a temp directory served by an SSH server on 127.0.0.1
  # (ed25519 host key, one authorized client key, each exec run as `sh -c` in
  # the home). The operator's OpenSSH client reaches it as alias "scratch" with
  # a generated ssh_config, key and known_hosts. dsh runs that client with its
  # own batch-mode, strict-host-key argv. The preflight is dsh's `ssh ... scratch
  # true`. The helper is the dsh that `dsh ssh install` uploaded, run by the
  # account's shell. On Windows the shell is Git's sh, with uname answering Linux.
  # Each leg replays its declared test's scripted tool calls through the built dsh
  # (headless --replay; testhook build for the one-shot bash tool) with fs.ssh
  # and shellexec.ssh mounted on the account. The verdicts come from those tool
  # outcomes:
  # - DH-E-SANDBOX-6: OpenSSH refuses a host key known_hosts does not hold;
  #   `dsh ssh check` is pinned; a replaced helper is refused, then reinstalled;
  #   a write whose ssh child is cut mid-body.
  # - DH-E-FS-5: file tools local vs remote, the fstest suite over fs.ssh, and
  #   a cut edit.
  # - DH-E-STORAGE-4: 2 MB of remote stdout spilled and read back through
  #   spill_read's Read, owner-checked.
  Scenario: Guarded 28.3 against a scratch account
    Given an operator SSH host with a scratch account holding a bystander file
    And the guarded venue declares batch "28.3" running "DH-E-SANDBOX-6", "DH-E-FS-5" and "DH-E-STORAGE-4" on input "DSH_SSH_HOST_ALIAS"
    And the preflight reaches the scratch account in batch mode
    And the scratch account's home is listed before the batch
    When the 28.3 batch installs the helper, runs file tools remotely and kills the connection
    Then "DH-E-SANDBOX-6", "DH-E-FS-5" and "DH-E-STORAGE-4" record "pass"
    And each of them logged the evidence its verdict rests on
    And the after-listing of the scratch account shows only the helper and the run's files
    And the bystander file is unchanged

  # proof: service:ssh-scratch-account; deps: the ephemeral account's server stopped, so
  # the operator's OpenSSH meets a closed port as with an unreachable host
  Scenario: Preflight fails the row when the scratch account is unreachable
    Given a scratch account whose ssh refuses the connection
    And the scratch account's home is listed before the batch
    When the preflight runs
    Then the preflight fails with "ssh/connect-failed" quoting "Connection refused"
    And nothing was written to the scratch account

  # proof: service:sqlite-embedded; deps: modernc SQLite temp home plus service:fake-ssh
  Scenario: Install receipt persisted
    Given the release dsh built from ./cmd/dsh on a temp home
    And the fake ssh standing for host "scratch" over an empty remote root
    When `dsh ssh install --path /opt/dsh/bin/dsh` runs against the fake ssh with a helper build
    Then it exits 0 and the remote root holds the helper's bytes at "/opt/dsh/bin/dsh"
    When the home is closed and reopened by a second dsh process listing the receipts
    Then exactly one receipt row names host "scratch", the helper's digest and an install time
    And the home's dsh.db holds exactly one row in namespace "ssh.install-receipts" keyed "scratch"
    And `dsh ssh check` on the reopened home answers pinned to that digest
