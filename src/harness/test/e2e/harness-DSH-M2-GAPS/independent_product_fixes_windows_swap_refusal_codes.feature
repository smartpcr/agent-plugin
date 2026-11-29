@story-harness:DSH-M2-GAPS @phase-independent-product-fixes @stage-windows-swap-refusal-codes @setup-inline
Feature: Windows swap refusal codes
  A link swapped on a path while a fs/local mutation runs is classified into
  the FS-1 allowed refusal set (fs/sandbox-denied, fs/not-found,
  fs/not-directory); a stable or unrecorded path keeps mapErr's code.

  Scenario: swapped paths map into the allowed set
    Given the fs/local classifyWith seam with an injected errno 32
    When it classifies re-resolutions that escape the root, miss a component, hit a non-directory parent and change the target ID
    Then the fs/local tests "TestClassifyWithMapsSwappedPathsIntoTheAllowedSet" pass without skipping
    And its passing cases "escapes the write root (os.Root refusal)", "a component is missing", "a parent is not a directory" and "the target ID changed" expect "fs/sandbox-denied", "fs/not-found", "fs/not-directory" and "fs/not-found"

  Scenario: stable or unrecorded paths keep their code
    Given the fs/local classifyWith seam with an unchanged identity, a non-reparse errno 5 and an unrecorded attempt
    When classifyWith runs on each
    Then the fs/local tests "TestClassifyWithKeepsTheCodeOfStableOrUnrecordedPaths,TestClassifyWithErrno5NeedsARecordedReparseSide,TestClassifyWithCreateCase" pass without skipping

  Scenario: exhausted change budget is classified
    Given an attempt that returns changed errno 32 on every one of its 64 tries
    When mutate ends
    Then the fs/local tests "TestMutateClassifiesExhaustedChanges" pass without skipping

  Scenario: overlapping-root move stays stable
    Given write roots W and W/sub on the gate host's temp dir
    When a move of W/sub/file to W/other meets a sharing violation with and without a junction swap
    Then on Windows the fs/local tests "TestClassifyMoveOverlappingRootsStable,TestClassifyMoveOverlappingRootsJunctionSwap" pass without skipping
    And on Windows a public Move of a held-open source under overlapping roots is refused with "fs/io"
    And elsewhere the Windows half of fs/local compiles under vet

  Scenario: real link-swap loop yields only allowed codes
    Given the existing fs/local swap stress test on the gate host's temp dir
    When writes race a link swap for its configured iterations
    Then the fs/local tests "TestFenceHoldsThroughASwappedLink" pass without skipping

  Scenario: non-Windows behaviour unchanged
    Given the non-Windows build of fs/local
    When the existing fs/local tests run
    Then the whole fs/local package passes
    And the fs/local tests "TestIsSwapTransientOnlyOnWindows,TestAttemptRecCaptureAndReset" pass without skipping
    And the non-Windows build of fs/local compiles under vet
