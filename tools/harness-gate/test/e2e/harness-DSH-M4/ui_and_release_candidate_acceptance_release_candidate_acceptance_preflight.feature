@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-release-candidate-acceptance-preflight @setup-inline
Feature: Release candidate acceptance preflight
  Before any DH-S-48 scenario starts (implementation-plan Stage 10.1), the entry check
  holds the run to DH-S-40..DH-S-47 built, DH-S-39 closed and, for a scored run,
  DH-S-22 closed (closure.M4StageEntries, "harness-gate entry"), and each machine
  installs the release candidate only when the SHA-256 of the downloaded archive
  matches the release's dsh_checksums.txt ("harness-gate rc-preflight",
  publish.InstallCandidate).

  Scenario: Entry refuses an unbuilt stage
    Given an evidence set where DH-S-40 to DH-S-47 are built except DH-S-45, DH-S-39 is closed and DH-S-22 is closed
    When the DH-S-48 entry check runs for a scored run
    Then it fails naming DH-S-45
    And DH-S-45 is the only stage it refuses
    And once DH-S-45 is built the same evidence set is admitted

  Scenario: Candidate checksum matches
    Given the downloaded candidate of this host's platform and the release "dsh_checksums.txt"
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the SHA-256 of the downloaded archive matches its line in the release checksums file
    And the release-candidate row of this host's lane passes with that SHA-256
    And the installed dsh is the one the archive carries and prints the candidate's version

  Scenario: A tampered candidate does not match
    Given the downloaded candidate of this host's platform and the release "dsh_checksums.txt"
    And one byte of the downloaded archive is changed
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the release-candidate row of this host's lane fails naming both SHA-256 digests
    And no dsh is installed
