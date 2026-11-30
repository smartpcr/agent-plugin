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
  Proof: every leg runs on its own OS -- natively when the gate host is that OS,
  and the Linux leg from a Windows host inside WSL, where this suite runs the
  Linux scenario natively and hands its results back. service:chromium is
  DSH_BROWSER when set, else the installed Chrome, else Chrome for Testing
  provisioned into the user cache; it must pass the preflight. The bridge then
  runs the real scenario TestFailedLaunchFailsLoudlyAndServingOneServes (all four
  steps, the first page in Chromium included), which must pass. A required leg
  whose host or browser cannot be had fails; it is never skipped or passed as
  not run. The both-legs half is golden (testdata/closure/m3/expected.golden).

  @leg-windows-11
  Scenario: Windows 11 leg
    Given the "Windows 11" leg of DH-E-BOOT-1 on the provided "windows-host" with Chromium from DSH_BROWSER provisioned there and passing its browser preflight first
    And the dsh binary built from this checkout, an empty temporary home, the port of "host.listen" held by a second program and an overlay giving the optional tool entry "tools.broken" an invalid config value
    When steps 1-4 run on that leg's host
    Then step 1 exits 78 within the start-up bound, stderr naming "host.listen" as required with the bind error and "tools.broken" at the overlay's file, line and column with the diagnostic file's path, stdout empty and no child process left
    And step 2 reaches readiness with exactly one warning, naming "tools.broken"
    And step 3 shows the first page in Chromium with the launch token: the bridged real scenario passes, failing and skipping nothing
    And step 4 exits 0 after the termination signal and the port is free
    And the "Windows 11" row reads "passed" and "ready --story harness:DSH-M3 --stage DH-S-22" over the boot1_one_leg tree no longer owes it

  @leg-linux
  Scenario: Linux leg
    Given the "Linux" leg of DH-E-BOOT-1 on the provided "linux-scratch-home" with Chromium from DSH_BROWSER provisioned there and passing its browser preflight first
    And the dsh binary built from this checkout, an empty temporary home, the port of "host.listen" held by a second program and an overlay giving the optional tool entry "tools.broken" an invalid config value
    When steps 1-4 run on that leg's host
    Then step 1 exits 78 within the start-up bound, stderr naming "host.listen" as required with the bind error and "tools.broken" at the overlay's file, line and column with the diagnostic file's path, stdout empty and no child process left
    And step 2 reaches readiness with exactly one warning, naming "tools.broken"
    And step 3 shows the first page in Chromium with the launch token: the bridged real scenario passes, failing and skipping nothing
    And step 4 exits 0 after the termination signal and the port is free
    And the "Linux" row reads "passed" and "ready --story harness:DSH-M3 --stage DH-S-22" over the boot1_one_leg tree no longer owes it

  @golden
  Scenario: BOOT-1 needs both legs
    Given the committed fixture tree "testdata/closure/m3/boot1_one_leg/" whose DH-E-BOOT-1 obligation has only its "Linux" row with leg "required"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs over it
    Then it exits 1 with one blocker naming the owed "Windows 11" row of DH-E-BOOT-1 as missing
    And its exit code and stdout equal the "boot1_one_leg" DH-S-22 section of "testdata/closure/m3/expected.golden"
    And the committed fixture tree is unchanged
