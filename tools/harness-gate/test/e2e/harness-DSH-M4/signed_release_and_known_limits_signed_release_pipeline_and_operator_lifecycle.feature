@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-signed-release-pipeline-and-operator-lifecycle @setup-inline
Feature: Signed release pipeline and operator lifecycle (Stage 9.2; DH-S-46)
  The release job of tools/harness-gate/publish builds a candidate from a
  GoReleaser dry run, signs and re-verifies every Windows dsh.exe before any
  tag or release is created, writes the release manifest, pairs each release
  wheel with its 39.20 acceptance wheel and refuses to publish while a wheel
  input changed after the DH-S-39 closure. The operator installs, upgrades
  and uninstalls the signed binary without touching the harness home
  (DH-E-ELECTRONBUILDER-2, guarded batch 46.7).

  # proof: golden -- tools/harness-gate/publish/testdata/release/manifest.golden
  Scenario: Release manifest complete
    Given a dry-run release build of version "1.2.3" at commit "0123456789abcdef0123456789abcdef01234567"
    When the publish step runs with the fixture signer and a recording release client
    Then the release manifest equals the committed golden "testdata/release/manifest.golden"
    And the manifest lists each public binary per platform and architecture with its SHA-256
    And the manifest lists the three module tags on the one release commit, as the client created them
    And the manifest lists the licence notices, the vulnerability-check result and each wheel beside its acceptance wheel
    And the release has no macOS asset

  # proof: in-process -- a failing signer fake and a recording release client
  Scenario Outline: Unsigned Windows build cannot publish (<fault>)
    Given a dry-run release build of version "1.2.3" at commit "0123456789abcdef0123456789abcdef01234567"
    And a release step whose injected signer <fault>
    When the publish step evaluates
    Then the publish step returns non-zero naming the unsigned Windows build
    And the injected release client records no create call

    Examples:
      | fault                 |
      | returns an error      |
      | leaves dsh.exe unsigned |

  # proof: in-process -- commit list and evidence values injected
  Scenario: Python change after S39 blocks publication
    Given the DH-S-39 closure commit "c1050000000000000000000000000000000000c1" whose only 39.20 run is at that commit
    And an injected commit list after it in which commit "a1000000000000000000000000000000000000a1" touches "src/sdk/python/harness/session.py"
    When the provenance check runs
    Then it fails naming step "39.20", commit "a1000000000000000000000000000000000000a1" and "src/sdk/python/harness/session.py"
    And a publish step gated by that check returns non-zero and its release client records no create call
    Given an injected commit list after it in which commit "a1000000000000000000000000000000000000a1" touches only the Windows signing config:
      | path                                   |
      | tools/harness-gate/publish/signtool.go |
      | .github/workflows/release.yml          |
    When the provenance check runs
    Then it passes

  # proof: golden -- committed evidence/DH-S-39.md and evidence/DH-S-46.md
  Scenario: Wheel provenance recorded
    Given the committed S39 and S46 evidence records
    When the provenance check reads them
    Then both records carry their wheel tables and no listed release wheel disagrees with the acceptance wheel of its platform
    When the 39.20 acceptance wheels are recorded in DH-S-39 and the release job records its wheels into DH-S-46
    Then the DH-S-46 "Release wheels" section equals the committed golden "testdata/release/wheels.golden"
    And every release wheel has a SHA-256 listed beside the acceptance-wheel SHA-256 for the same platform
    And the rest of the committed DH-S-46 record is unchanged

  # proof: service:clean-vm -- the guarded 46.7 venue runs the real scenario
  # (TestSignedBinaryLifecycleKeepsTheHome) when DSH_RELEASE_THUMBPRINT,
  # DSH_UPGRADE_FROM_TAG, DSH_RELEASE_TAG and DSH_SCENARIO_ELECTRONBUILDER2_SEED
  # are provided on Windows; otherwise a scratch machine root stands in for the
  # VM and the real release/lifecycle library drives the lifecycle in-process.
  Scenario: Signed binary lifecycle keeps the home
    Given a scratch Windows machine that guarded batch "46.7" admits as a standard user
    And a harness home seeded with one session
    And the signed releases "v1.2.2" and "v1.2.3" built by the release step
    When DH-E-ELECTRONBUILDER-2 installs, upgrades and uninstalls as the standard user
    Then Get-AuthenticodeSignature reports "Valid" for every staged and installed dsh.exe under the pinned thumbprint
    And exactly one dsh.exe is on PATH after install and after upgrade
    And dsh.exe is gone after uninstall
    And the before-and-after listing shows the harness home and its session database unchanged
    And the seeded session keeps every seeded event after install, upgrade and uninstall
    And a release whose dsh.exe is unsigned is refused before it runs and leaves no binary
