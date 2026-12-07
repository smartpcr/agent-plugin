@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-files-terminals-settings-and-work-view-scenarios @setup-inline
Feature: Files, terminals, settings and work view scenarios of DH-S-48 (impl.md 48.11 to 48.15)
  The DH-S-48 rows of steps 48.11 to 48.15 run in the pinned Chrome against the
  release candidate rc-preflight installed, through "harness-gate acceptance
  --stage DH-S-48 --step 48.n". A row is started only once its preflight (host,
  signed-in route, Chromium, candidate, LibreOffice, reference runner) is ready,
  and the stage closes only on rows that record pass.

  The two @setup-lab-dsh-s48 scenarios are the acceptance: they run only on the
  provided Windows host with its WSL distribution (service:windows-host,
  service:linux-wsl, service:chromium) and are deselected elsewhere, so they never
  report passed. The "Local stand-in" scenarios drive the same runner over a
  scratch evidence set and a stand-in candidate rc-preflight installed from this
  checkout; they prove the preflight, the record and the refusals, never a pass.

  @setup-lab-dsh-s48 @proof:service:chromium
  Scenario: Side panel and settings pass
    Given the installed release candidate and the pinned Chrome on the Windows host and its WSL distribution
    When steps "48.11,48.12,48.13" run in Chromium on lanes "win,wsl"
    Then every row records pass

  @setup-lab-dsh-s48 @proof:service:chromium
  Scenario: Work views pass
    Given the installed release candidate and the pinned Chrome on the Windows host and its WSL distribution
    And a session with subagents, jobs and a workflow on the signed-in model route and the labelled reference runner
    When steps "48.14,48.15" run in Chromium on lanes "win,wsl"
    Then every row records pass

  @proof:in-process
  Scenario Outline: Local stand-in: step <step> preflights the installed stand-in candidate and records no pass
    Given an admitted DH-S-48 evidence set and the stand-in candidate "0.0.0-e2e.48" installed by rc-preflight
    And the pinned Chrome, with no signed-in claude-code route and no LibreOffice on this host
    When step "<step>" runs on this host's lane
    Then the rows "<ready>" are ready and the rows "<failed>" fail their preflight at "<service>"
    And the record names the installed candidate's SHA-256, archive and version and the pinned Chrome
    And no row records pass, the scenarios gate fails and the record exits 1

    Examples:
      | step  | ready                                      | failed                                               | service                 |
      | 48.11 | DH-E-UISIDE-5,DH-E-API-4                   | DH-E-UISIDE-2                                        | libreoffice             |
      | 48.12 | DH-E-UISIDE-3,DH-E-API-3,DH-E-EXEC-9,DH-E-API-5 |                                                 |                         |
      | 48.13 | DH-E-HOST-6                                | DH-E-UISET-6                                         | model-route-claude-code |
      | 48.14 | DH-E-UIWORK-3                              | DH-E-UIWORK-1,DH-E-UIWORK-4,DH-E-UIWORK-5,DH-E-FS-6 | model-route-claude-code |

  @proof:in-process
  Scenario Outline: Local stand-in: a DH-S-48 row never runs anything but the installed candidate (<candidate>)
    Given an admitted DH-S-48 evidence set and the stand-in candidate "0.0.0-e2e.48" installed by rc-preflight
    And the pinned Chrome, with no signed-in claude-code route and no LibreOffice on this host
    And DSH_BIN and DSH_RELEASE_TAG name <candidate>
    When step "48.11" runs on this host's lane
    Then every row of step 48.11 fails its preflight at "release-candidate" naming "<reason>"
    And no scenario is started and the record exits 1

    Examples:
      | candidate                                   | reason                                      |
      | a build of the tree with no install manifest | has no install manifest of rc-preflight     |
      | the installed candidate with one byte added | it is not the installed release candidate   |
      | the installed candidate under another tag   | records version 0.0.0-e2e.48, not 0.0.0-e2e.49 |
      | no DSH_BIN                                  | DSH_BIN is not set                          |

  @proof:in-process @host-windows
  Scenario: Local stand-in: the speed budgets of 48.15 run only on the labelled reference runner
    Given an admitted DH-S-48 evidence set and the stand-in candidate "0.0.0-e2e.48" installed by rc-preflight
    And the pinned Chrome, with no signed-in claude-code route and no LibreOffice on this host
    When step "48.15" runs on lane "win" without DSH_REFERENCE_RUNNER
    Then every row of step 48.15 fails its preflight, DH-E-UICONV-7 at "reference-runner"
    When step "48.15" runs on lane "win" on the reference runner labelled "e2e stand-in runner"
    Then DH-E-UICONV-7 is ready and the record names the runner's label, CPU model and governor
    And no row records pass, the scenarios gate fails and the record exits 1

  @proof:in-process
  Scenario Outline: Local stand-in: a request is run whole or refused
    Given an admitted DH-S-48 evidence set and the stand-in candidate "0.0.0-e2e.48" installed by rc-preflight
    When harness-gate acceptance runs DH-S-48 with "<args>"
    Then it exits 2 naming "<error>" and writes no record

    Examples:
      | args                                                | error                                       |
      | --lane wsl --step 48.15                             | --step 48.15: no DH-S-48 row runs on lane wsl |
      | --lane win --step 48.14 --scenario DH-E-UICONV-7    | --step 48.14: DH-E-UICONV-7 is step 48.15, not 48.14 |
      | --lane win --step 48.11 --scenario DH-E-UIWORK-1    | --step 48.11: DH-E-UIWORK-1 is step 48.14, not 48.11 |
