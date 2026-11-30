@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-launch-that-cannot-serve-fails-loudly @setup-inline
Feature: Launch that cannot serve fails loudly (Stage 5.4, impl.md 22.3, DH-E-BOOT-1, TC-23s)
  The dsh binary built from this checkout, an empty temporary home, profile
  "web", a second program holding the port of the HTTP entry and an overlay
  giving one optional tool entry an invalid config value: (1) the launch while
  the port is held fails loudly with exit 78, (2) the launch after the port is
  released reaches readiness with one warning, (3) Chromium opens the first page
  with the launch token and (4) the termination signal ends it with exit 0 and
  the port free. DH-E-BOOT-1 owes one row per leg: "Windows 11" (windows-host)
  and "Linux" (linux-scratch-home), each leg required, evidence no-model.
  Proof: steps 1, 2 and 4 need no browser and run here against the real binary
  on every host. Step 3 needs service:chromium via DSH_BROWSER: the preflight
  runs first; where it passes, the bridge runs the real scenario
  TestFailedLaunchFailsLoudlyAndServingOneServes (all four steps, Chromium
  included) and it must pass; where it does not, the same bridged scenario must
  fail on the preflight and skip nothing. A leg's row reads passed only when the
  leg's own host and Chromium are both here and the bridged run passed; else it
  reads not run naming the absent service, and the real closure gate judges
  whichever row the leg produced. The both-legs half is golden
  (testdata/closure/m3/expected.golden).

  Scenario: Windows 11 leg
    Given the "Windows 11" leg of DH-E-BOOT-1 on the provided "windows-host" with Chromium from DSH_BROWSER, its browser preflight run first
    And the dsh binary built from this checkout, an empty temporary home, the port of "host.listen" held by a second program and an overlay giving the optional tool entry "tools.broken" an invalid config value
    When steps 1-4 run
    Then step 1 exits 78 within the start-up bound, stderr naming "host.listen" as required with the bind error and "tools.broken" at the overlay's file, line and column with the diagnostic file's path, stdout empty and no child process left
    And step 2 reaches readiness with exactly one warning, naming "tools.broken"
    And step 3 shows the first page in Chromium with the launch token where Chromium passed the preflight, else the bridged scenario fails on the browser preflight and skips nothing
    And step 4 exits 0 after the termination signal and the port is free
    And the "Windows 11" row reads "passed" where its leg ran here, else "not run" naming the absent service, and "ready --story harness:DSH-M3 --stage DH-S-22" over the boot1_one_leg tree judges that row

  Scenario: Linux leg
    Given the "Linux" leg of DH-E-BOOT-1 on the provided "linux-scratch-home" with Chromium from DSH_BROWSER, its browser preflight run first
    And the dsh binary built from this checkout, an empty temporary home, the port of "host.listen" held by a second program and an overlay giving the optional tool entry "tools.broken" an invalid config value
    When steps 1-4 run
    Then step 1 exits 78 within the start-up bound, stderr naming "host.listen" as required with the bind error and "tools.broken" at the overlay's file, line and column with the diagnostic file's path, stdout empty and no child process left
    And step 2 reaches readiness with exactly one warning, naming "tools.broken"
    And step 3 shows the first page in Chromium with the launch token where Chromium passed the preflight, else the bridged scenario fails on the browser preflight and skips nothing
    And step 4 exits 0 after the termination signal and the port is free
    And the "Linux" row reads "passed" where its leg ran here, else "not run" naming the absent service, and "ready --story harness:DSH-M3 --stage DH-S-22" over the boot1_one_leg tree judges that row

  Scenario: BOOT-1 needs both legs
    Given the committed fixture tree "testdata/closure/m3/boot1_one_leg/" whose DH-E-BOOT-1 obligation has only its "Linux" row with leg "required"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs over it
    Then it exits 1 with one blocker naming the owed "Windows 11" row of DH-E-BOOT-1 as missing
    And its exit code and stdout equal the "boot1_one_leg" DH-S-22 section of "testdata/closure/m3/expected.golden"
    And the committed fixture tree is unchanged
