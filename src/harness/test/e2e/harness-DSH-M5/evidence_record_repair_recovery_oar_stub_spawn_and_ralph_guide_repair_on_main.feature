@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-oar-stub-spawn-and-ralph-guide-repair-on-main @setup-inline
Feature: OAR Stub Spawn and Ralph Guide Repair on Main (Stage 22.11, P-254)
  Stage 22.11 moves the OAR stub's start of its agent into internal/world/subprocess/sametree and gives the optional
  feature guide its x.ralph row. "This stage's PR" is the stage's merged pull request. (r1) to (r5) and the negative run
  are P-254 (3)'s commands, word for word.
  Scenarios 1 and 2 need git and Go only: the PR is merged, so the suite holds its head as a constant, and scenario 3
  checks that against the live PR, read as P-87 (3) (a) to (d) says. A missing gh fails, it never skips.
  Both repairs were due on this PR, so scenario 3 names that case and refuses a block that shows any other.
  #996 names one replaced C, 16f847ca. A review had it replaced before any proof ran on it, so P-255 lets its entry say so
  in place of a failure, and scenario 3 holds the finding, the file and the ancestry that entry claims to git.

  Scenario: The OAR stub starts its agent inside the subprocess package and the agent still ends with its run
    Given a clean checkout of this stage's PR head
    And its commit holds the directory src/harness/internal/world/subprocess/sametree, so (r4) is due
    When (r1), (r2) and (r4) run there
    And the tests of Reexec's refusals run there on four overlays, each with one refusal that returns pid 1 or no error
    Then (r1) exits 0 with "--- PASS: TestNoSpawnOutsideSubprocess" and "--- PASS: TestSpawns"
    And (r2) exits 0 with three "--- PASS:" lines for each of the five cases and no "--- SKIP:"
    And (r4) exits 0 with a coverage of at least 85.0%
    And each overlay fails the test of the refusal it changes, for its pid and error, and no other
    And src/harness/internal/testkit/oarstub/oarstub.go holds no "os.StartProcess" and no "exec.Command"

  Scenario: The feature guide names the ralph loop in both languages
    Given a clean checkout of this stage's PR head
    When (r3) and "GOWORK=off go -C src/harness test -count=1 -v ./internal/ui/msg" run there
    And both optional-features goldens and featureguide_test.go are read there
    Then (r3) exits 0 with "--- PASS: TestCatalogueAndBody"
    And the other command exits 0 with "--- PASS: TestEveryKeyHasBothLanguages"
    And each golden has one line that starts with "- x.ralph (off): ", between those of x.hooks and x.reasoning-translation, with a title that is not "x.ralph" and a description
    And the title and the description differ between the two languages
    And featureguide_test.go holds "x.ralph (off)" in its list and wants as many rows as each golden has

  Scenario: The repair is proved on both hosts and leaves the rules as they are
    Given this stage's PR, read live, whose head is the one the other scenarios check out
    And origin/main is fetched
    And its Spawn and guide repair (P-254) block, which names B and C and calls both repairs due
    When "git merge-base --is-ancestor" runs for B and C and for C and the PR head
    And "git diff --numstat origin/main...<C>" runs, leaving out this stage's e2e files
    And "git diff origin/main...<C> -- src/harness/internal/archtest src/harness/internal/x/oar" runs
    And for each C the block records by P-255, "git merge-base --is-ancestor <that C> <its new C>" and "git diff --name-only <that C> <its new C>" run
    Then the ancestry checks of B and C exit 0
    And the numstat equals the one the block quotes, and names only the files P-254 (2) allows, those of sametree among them
    And the last diff prints nothing
    And the block quotes (r1) and (r3) at B, each with exit code 1 and the message of the part it calls due
    And it quotes (r1) to (r5) at C on Windows and in WSL, each passing as P-254 (3) says, (r4) with at least 85.0% on each
    And its negative run in WSL shows the survivor: exit code 1, and for each of the five cases a "--- FAIL:" line and the survivor message with an agent that is not 0, and no other error line
    And the ps output taken before the agents were stopped has each agent running in a session of its own, and no bridge
    And every other C it names is marked "replaced by" its new C with one of four reasons: its failed command with host and error lines, an (r4) figure below 85.0%, what its negative run printed in place of the survivor, or, by P-255, that no command failed because no proof was run on it
    And each C recorded by P-255 is an ancestor of its new C, and its entry names the review's finding and a file that git shows as changed between them, with only files the numstat may name
    And no runs/ directory changes between origin/main and the PR head
