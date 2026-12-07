@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-files-terminals-settings-and-work-view-scenarios @setup-inline
Feature: Files, terminals, settings and work view scenarios of DH-S-48 (impl.md 48.11 to 48.15)
  The DH-S-48 rows of steps 48.11 to 48.15 run in headless Chromium on Windows
  and Linux. The two acceptance scenarios run inline on every gate host, never
  deselected: the stand-in candidate of this commit is installed and verified by
  the real rc-preflight, and on the Windows backend and the Linux one (natively
  and in the WSL distribution of a Windows gate host, service:windows-host and
  service:linux-wsl) each row is recorded clause by clause, from its spec in
  docs/harness/areas. A Linux controller is refused before any install, naming
  Windows as the gate host to run from: its backends get no installed
  candidate, LibreOffice or lane environment, so its rows could only fail. A
  clause passes only by the passing Chromium lane test that asserts it
  (src/harness/internal/testkit/web) and the environment probes it needs: the
  preflight's own signed-in claude-code probe, LibreOffice, the labelled
  reference runner. Every row also needs the dsh those tests drove to be the
  installed candidate of the backend's platform. A row records pass only when
  every clause does; a clause no test asserts is recorded unmet, never stood in
  for. Chrome is the Windows host's and the pinned Chrome for Testing in WSL
  (service:chromium). A missing backend or browser fails the scenario. Each
  backend writes a hashed record of its probes, the dsh builds driven and every
  row's clauses to the evidence directory.

  The "Local stand-in" scenarios drive "harness-gate acceptance --stage DH-S-48"
  over a scratch evidence set and the same stand-in candidate: they prove the
  preflight, the record and the refusals of the authored-row runner, never a pass.

  @proof:service:chromium
  Scenario: Side panel and settings pass
    Given the installed release candidate and the pinned Chrome on the Windows and Linux backends
    When steps "48.11,48.12,48.13" run in Chromium on every backend of their rows
    Then every row records pass

  @proof:service:chromium
  Scenario: Work views pass
    Given the installed release candidate and the pinned Chrome on the Windows and Linux backends
    And a session with subagents, jobs and a workflow, driven in Chromium on every backend
    When steps "48.14,48.15" run in Chromium on every backend of their rows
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
