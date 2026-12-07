@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-zone-data-source-in-host-status @setup-inline
Feature: Zone Data Source in Host Status (implementation-plan Stage 9.6)
  The host works out where it loads time-zone data once, at its start
  (caltime.ZoneDataSource, 23.17, DH-LIB-TEMPORAL-R9), and `dsh status` names it
  for each live host: the line "zone data: <source>" under the host's line, and
  zoneData in --json (30.1, DH-D-JOBS-4). The source is ZONEINFO=<value>,
  system:<dir>, goroot:<zip> or embedded, in the search order of
  time.LoadLocation.

  # [proof: in-process; deps: none -- seams injected]
  @venue:gate
  Scenario Outline: Each zone-data answer is reachable (<case>)
    Given injected zone seams on a "<goos>" lane with ZONEINFO "<zoneinfo>" and only the files "<present>" present
    When ZoneDataSource runs with those seams
    Then it returns "<answer>"

    Examples:
      | case                                     | goos    | zoneinfo   | present                                                        | answer                                 |
      | (a) ZONEINFO wins over every file        | linux   | custom.zip | /usr/share/zoneinfo/UTC, {goroot}/lib/time/zoneinfo.zip        | ZONEINFO=custom.zip                    |
      | (b) the system database                  | linux   |            | /usr/share/zoneinfo/UTC                                        | system:/usr/share/zoneinfo/            |
      | (b) a system database wins over goroot   | linux   |            | /usr/share/zoneinfo/UTC, {goroot}/lib/time/zoneinfo.zip        | system:/usr/share/zoneinfo/            |
      | (c) the Go installation's copy           | linux   |            | {goroot}/lib/time/zoneinfo.zip                                 | goroot:{goroot}/lib/time/zoneinfo.zip  |
      | (c) Windows never reads a system dir     | windows |            | /usr/share/zoneinfo/UTC, {goroot}/lib/time/zoneinfo.zip        | goroot:{goroot}/lib/time/zoneinfo.zip  |
      | (d) none of them                         | linux   |            |                                                                | embedded                               |
      | (d) Windows with a system dir only       | windows |            | /usr/share/zoneinfo/UTC                                        | embedded                               |

  # [proof: service:dsh-process; deps: two real dsh processes on one temp home]
  @venue:gate
  Scenario: dsh status names the zone data source
    Given a copy of Go's zoneinfo.zip in a temp directory
    And a real "dsh web" started on a temp home with ZONEINFO set to that copy
    When "dsh status" and "dsh status --json" run from a second dsh process whose ZONEINFO names another file
    Then the text output has the line "zone data: ZONEINFO=<that path>" right under the host's line
    And the JSON host entry has zoneData equal to "ZONEINFO=<that path>"
    And neither output names the second process's ZONEINFO

  # [proof: golden; deps: committed surface golden]
  @venue:gate
  Scenario: Status surface golden
    Given the built dsh and the committed surface golden "internal/cli/testdata/cli/surface.golden"
    When "dsh help --all --json" runs
    Then it exits 0 and its output equals the surface golden byte for byte
    And the "dsh status" entry documents the zone data line and the zoneData field
    And "dsh status --help" names the four zone data sources

  # The gate's stand-in for the clean-VM row below: the same release build flags
  # (-trimpath, CGO_ENABLED=0), so the binary carries no Go root, on this lane's
  # real file system with ZONEINFO and GOROOT unset.
  @venue:gate
  Scenario: A release-shaped build with no ZONEINFO and no Go root reports the lane's zone data
    Given a dsh built with the release flags and started on an empty home with ZONEINFO and GOROOT unset
    When "dsh status" runs from a second dsh process
    Then the line under the host's is the zone data this lane gives a release build, "embedded" on Windows

  # [proof: service:clean-vm; deps: DSH_CLEAN_VM_WIN OpenSSH alias, the 10.1 rc-preflight install of the new tag]
  # Selected when DSH_CLEAN_VM_WIN is set; once selected it is required and fails
  # when the VM or the candidate is missing. Without it the suite deselects this
  # row and logs "The new candidate reports embedded zone data skipped: ...
  # missing DSH_CLEAN_VM_WIN". The lab pipelines (.github/workflows/
  # e2e-signed-release-and-known-limits-zone-data.yml and
  # test/e2e/signed-release-and-known-limits/azure-pipeline.yml) install the
  # candidate with rc-preflight, run this suite and fail on that skip line or
  # without its "evidence: The new candidate reports embedded zone data passed" line.
  @venue:clean-vm
  Scenario: The new candidate reports embedded zone data
    Given the clean Windows VM named by DSH_CLEAN_VM_WIN, with no go on its PATH and ZONEINFO unset
    And the Stage 9.6 candidate installed on it by rc-preflight
    When its host starts on an empty home and "dsh status" runs
    Then the output has the line "zone data: embedded"
