@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-redacted-lane-record-seal-repair-on-main @setup-inline
Feature: Redacted Lane Record Seal Repair on Main (Stage 22.13, P-258)
  #906 replaced a launch token in a committed lane record with a marker and kept the old seal, so
  lanediag --check failed on main. This stage reseals the redacted bytes and says where the proof
  went. X is the stage's squash commit, found on origin/main by its subject, and B is its parent.
  The commands run here, in temporary worktrees outside the repository. Missing history or network
  fails, never skips.

  Scenario: The lane records recompute again on main's evidence
    Given a clean checkout of X
    When the lanediag check and the records check run there with GOWORK=off
    Then the lanediag check exits 0 and prints "lanediag: check: <n> records, every class recomputes"
    And the records check exits 0 and prints "11 stage records hold their shape"
    And the same lanediag check in a clean checkout of B exits 1 and names only the redacted record

  Scenario: Only the seal of the record changes and the token stays out
    Given X and B with origin/main fetched
    When the record is read as bytes with git show at B and at X
    Then the two are equal up to the last line
    And the last line is the old seal at B and the new seal at X
    And the new seal is the SHA-256 of all bytes before it
    And line 133 still holds "[launch token redacted, P-250 (4) (6)]" in the token's place
    And in a second clean checkout of X with one byte changed before the last line the lanediag check exits 1 and names the file

  Scenario: Three evidence files change and say where the proof went
    Given X and B with origin/main fetched
    When git diff --numstat B X runs without this stage's e2e files, and the README and DH-S-49.md are read at both
    Then the only paths are the record with 1 1, the README with no line removed and DH-S-49.md with 3 3
    And the README's one new paragraph names P-258, #906, both seals and Stage 3.8's two lane records
    And rows 49.12 to 49.14 keep their text and blank Commit cells, followed by the one new sentence
