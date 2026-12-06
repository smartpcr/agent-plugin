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

  # The two release-candidate acceptance scenarios (proof: service:windows-host,
  # service:linux-wsl) run only on a provided Windows host or WSL machine with
  # DSH_RELEASE_TAG naming the published 46.4 release, downloaded with
  # "gh release download". Elsewhere the suite deselects them
  # (~@setup-lab-release-candidate) and logs "Candidate checksum matches skipped"
  # naming what is missing, so they stay open rather than pass. The local
  # stand-ins below do not replace them.
  # On the venue they run rc-preflight with the lane's provided-service inputs
  # (DSH_BROWSER, DSH_FIREFOX and, on the win lane, DSH_CLEAN_VM_WIN). Every
  # preflight row must pass, so the matching candidate exits 0 (on win also
  # installing on the clean VM, whose new directory is removed afterwards) and the
  # tampered one exits 1 for its checksum alone. With an input unset they are
  # pending, which the strict suite reports as a failure, never a pass.
  @setup-lab-release-candidate @proof:service:windows-host @proof:service:linux-wsl
  Scenario: Candidate checksum matches
    Given this host's lane has the inputs of its provided services
    And the downloaded candidate of this host's platform and the release "dsh_checksums.txt"
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the SHA-256 of the downloaded archive matches its line in the release checksums file
    And the release-candidate row of this host's lane passes with that SHA-256
    And every row rc-preflight prints passes and it exits 0
    And the installed dsh is the one the archive carries and prints the candidate's version

  @setup-lab-release-candidate @proof:service:windows-host @proof:service:linux-wsl
  Scenario: A tampered candidate does not match
    Given this host's lane has the inputs of its provided services
    And the downloaded candidate of this host's platform and the release "dsh_checksums.txt"
    And one byte of the downloaded archive is changed
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the release-candidate row of this host's lane fails naming both SHA-256 digests
    And every preflight row passes, so only the release-candidate rows fail and rc-preflight exits 1
    And no dsh is installed

  # Local stand-ins (in-process proof, not release acceptance): dsh is built from
  # this checkout, packed with a dsh_checksums.txt the suite writes from the same
  # archive, served on loopback and downloaded. They exercise the rc-preflight
  # install and refusal paths of the real harness-gate binary; they prove nothing
  # about a published release. They withhold the provided-service inputs, so the
  # chromium, firefox and (win) clean-vm preflights fail by construction, the clean
  # VM install is not attempted and rc-preflight exits 1 in both; every printed row
  # is asserted, and the release-candidate row is what tells the two apart.
  Scenario: Local stand-in candidate built from this checkout installs
    Given a local stand-in candidate built from this checkout with its own "dsh_checksums.txt"
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the SHA-256 of the downloaded archive matches its line in the release checksums file
    And the release-candidate row of this host's lane passes with that SHA-256
    And every row rc-preflight prints is the expected one, the provided-service rows failing for their withheld inputs, and it exits 1
    And the installed dsh is the one the archive carries and prints the candidate's version

  Scenario: Local stand-in candidate with a changed byte is refused
    Given a local stand-in candidate built from this checkout with its own "dsh_checksums.txt"
    And one byte of the downloaded archive is changed
    When rc-preflight compares the candidate's SHA-256 with the release checksums file
    Then the release-candidate row of this host's lane fails naming both SHA-256 digests
    And every row rc-preflight prints is the expected one, the provided-service rows failing for their withheld inputs, and it exits 1
    And no dsh is installed
