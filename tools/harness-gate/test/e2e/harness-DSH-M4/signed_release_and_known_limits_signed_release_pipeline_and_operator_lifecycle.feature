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

  # proof: golden -- the committed evidence/DH-S-39.md and evidence/DH-S-46.md at
  # HEAD, read as they are: a platform whose release wheel is not yet paired
  # with its 39.20 acceptance wheel must be a blocker that keeps the draft.
  Scenario: Wheel provenance recorded
    Given the committed S39 and S46 evidence records
    When the provenance check reads them
    Then every release wheel the committed DH-S-46 record lists has a SHA-256 beside the acceptance-wheel SHA-256 DH-S-39 records for the same platform
    And every wheel platform without that pair in the committed records is a blocker the check names
    And while a committed blocker remains the acceptance draft is kept and the release client records no deletion

  # proof: golden -- deterministic fixture records, not the committed evidence:
  # copies of the committed DH-S-39 and DH-S-46 whose wheel tables the fixture
  # replaces whatever they hold (empty today, or rows a real 39.20 run and
  # release recorded), checked against testdata/release/wheels.golden.
  Scenario Outline: Release job records each release wheel beside its acceptance wheel (fixture records)
    Given the committed S39 and S46 evidence records
    And copies of them whose wheel tables <state>
    When the fixture 39.20 acceptance wheels replace the acceptance wheel rows of the DH-S-39 copy and the release job records its wheels into the DH-S-46 copy
    Then the DH-S-46 "Release wheels" section equals the committed golden "testdata/release/wheels.golden"
    And every recorded release wheel has a SHA-256 listed beside the acceptance-wheel SHA-256 for the same platform
    And the rest of the committed DH-S-46 record is unchanged

    Examples:
      | state                                                    |
      | are as committed                                         |
      | already hold rows from an earlier 39.20 run and release  |

  # proof: service:clean-vm with service:signing-identity -- the acceptance
  # proof, setup lab-clean-vm. It is selected only on the guarded 46.7 venue
  # (a fresh Windows VM, a standard user;
  # .github/workflows/e2e-signed-release-and-known-limits.yml) with
  # DSH_RELEASE_THUMBPRINT, DSH_UPGRADE_FROM_TAG, DSH_RELEASE_TAG and
  # DSH_SCENARIO_ELECTRONBUILDER2_SEED set: the published releases, the real
  # Get-AuthenticodeSignature, the real token, PATH and %LOCALAPPDATA%.
  # Elsewhere the suite deselects it (~@setup-lab-clean-vm) and logs
  # "DH-E-ELECTRONBUILDER-2 skipped" naming what is missing; the stand-in below
  # does not replace it.
  @setup-lab-clean-vm @venue:guarded @proof:service:clean-vm @proof:service:signing-identity @DH-E-ELECTRONBUILDER-2
  Scenario: Signed binary lifecycle keeps the home
    Given the guarded venue that batch "46.7" admits: a fresh Windows VM, a standard user and the signing identity's pinned thumbprint
    And a harness home seeded with one session
    And the published signed releases DSH_UPGRADE_FROM_TAG and DSH_RELEASE_TAG
    When DH-E-ELECTRONBUILDER-2 installs, upgrades and uninstalls as the standard user
    Then Get-AuthenticodeSignature reports "Valid" for every staged and installed dsh.exe under the pinned thumbprint
    And exactly one dsh.exe is on PATH after install and after upgrade
    And the installed dsh.exe prints its release's version, lists the seeded session and passes dsh store check
    And dsh.exe is gone after uninstall
    And the before-and-after listing shows the harness home and its session database unchanged
    And the seeded session keeps every seeded event after install, upgrade and uninstall
    And a release whose dsh.exe is unsigned is refused before it runs and leaves no binary

  # Stand-in, not acceptance proof: the same driver and assertions on a scratch
  # machine root, with two dsh builds from this tree signed by the release step
  # under the fixture signing identity (a Valid Authenticode result needs the
  # protected signing identity). The real Get-AuthenticodeSignature reads the
  # unsigned build on Windows.
  Scenario: Signed binary lifecycle stand-in keeps the home (fixture signing identity, scratch machine)
    Given a scratch Windows machine that guarded batch "46.7" admits as a standard user
    And a harness home seeded with one session
    And the releases "v1.2.2" and "v1.2.3" built from this tree and signed by the release step with the fixture signing identity
    When DH-E-ELECTRONBUILDER-2 installs, upgrades and uninstalls as the standard user
    Then the fixture signing identity, not Get-AuthenticodeSignature, reports "Valid" for every staged and installed dsh.exe under its pinned thumbprint
    And exactly one dsh.exe is on PATH after install and after upgrade
    And the installed dsh.exe prints its release's version, lists the seeded session and passes dsh store check
    And dsh.exe is gone after uninstall
    And the before-and-after listing shows the harness home and its session database unchanged
    And the seeded session keeps every seeded event after install, upgrade and uninstall
    And a release whose dsh.exe is unsigned is refused before it runs and leaves no binary