@story-harness:DSH-M5 @phase-account-linking-review-recovery @stage-account-linking-security-review @setup-inline
Feature: Account Linking Security Review (Stage 13.1, P-37, P-135)
  Stage 13.1 committed a cited verdict on each P-37 item in reviews/P-37.md. <n> is its merged PR, found
  from the squash commit <s> that added the review file to main; <h> is the PR's head, <p> the commit the
  verdicts name and <r> the first commit after <p> that writes the review file. <c> is this e2e stage's
  first commit, which adds the findings record and the row. Git reads need a full-history clone and
  origin; gh reads are live after a gh auth status preflight, and a missing one fails, never skips.

  Scenario: Review file verdicts cite the reviewed tree
    Given the review file at the PR head and the commit p its verdicts name
    When each Item section is read and each cited line is read at p with git show
    And each cited test runs in a fresh worktree of p
    Then there are five Item sections, each opening with the line "pass at p" for the same full p
    And each citation names a line that exists at p in a P-37 file or a test file of its package
    And each test a section names has its pass event in that section and passes at p

  Scenario: Reviewed commit covers the PR head
    Given p, r, the PR head h and the review pathspec of the review file at r
    When each first-parent commit of p..h is compared with its first parent over the review pathspec
    And the review file is compared from r to h and the reviews directory is listed at h
    Then the review pathspec is the 13 P-37 files, the cited paths and the file of each cited test
    And r changes one path, the review file, and no later commit up to h changes it
    And h holds no findings record
    And only post-review commits change a review-pathspec path, and any that does fails every item of the row

  Scenario: P-37 row recorded from the merged review covers main
    Given Stage 13.1's merged PR read with gh and the e2e stage's first commit c
    When the diff of c, the row and the findings record at c are read
    And the findings, replies and post-review commits are listed from the PR's comments and commits
    Then c starts from main and changes exactly DH-S-52.md, modified, and P-37-findings.md, added
    And the row is the one line of its section, names p as its only full commit and gives each item the text of P-135 (4)
    And Stage 5.4's check "Review outcome covers the merged files" agrees with the row on the e2e branch
    And the record equals the expected record byte for byte
    And no gh read asked for the PR body
    And a P-37 section that is missing, repeated, misplaced or longer than its row is refused
    And on fixture reviews the row code gives all five items these texts, reports each fail as a plan gap and refuses the opposite row:
      | review                                             | each item reads                                   |
      | an unpaired fix elsewhere                          | pass                                              |
      | a finding elsewhere, answered                      | pass                                              |
      | a comment made after the merge                     | pass                                              |
      | a finding on an uncited test of the package        | fail (finding 1)                                  |
      | a finding elsewhere whose fix changes a cited file | fail (diff a/a.go; finding 1; commit <x>)         |
      | a fix after the last reply                         | fail (commit <x>)                                 |
      | a verdict taken back                               | fail (verdict 3; review file changed; commit <x>) |
      | a record that hides the finding                    | fail (unlisted 1; unknown line 2; finding 1)      |
      | a squash that is not on main                       | fail (squash)                                     |
    And a findings record with one of these differences gives these tokens in the failed row and its plan gap:
      | difference                    | tokens                                                               |
      | no difference                 | no token                                                             |
      | a finding missing             | unlisted 12                                                          |
      | a finding twice               | duplicate 11                                                         |
      | another reply                 | mispaired 11                                                         |
      | another class                 | misclassed 11                                                        |
      | another line                  | misrecorded 11                                                       |
      | another reply, class and line | mispaired 11; misclassed 11; misrecorded 11                          |
      | a commit unpaired             | mispaired <x>                                                        |
      | a commit's class              | misclassed <x>                                                       |
      | a commit's paths              | misrecorded <x>                                                      |
      | a finding the PR has not      | unknown line 4                                                       |
      | none beside entries           | unknown line 4                                                       |
      | a line off the format         | unlisted 12; unknown line 3                                          |
      | findings swapped              | misordered findings                                                  |
      | commits swapped               | misordered commits                                                   |
      | sections reversed             | sections                                                             |
      | a heading missing             | unlisted <x>; unlisted <y>; unknown line 5; unknown line 6; sections |
      | a heading more                | unknown line 9; sections                                             |
      | a trailing space              | layout                                                               |
      | CRLF line ends                | layout                                                               |
      | no final newline              | layout                                                               |
      | a line above the headings     | layout                                                               |
      | a blank line missing          | layout                                                               |
      | no entries: no difference     | no token                                                             |
      | no entries: none missing      | unlisted none-findings                                               |
      | no entries: none twice        | duplicate none-commits                                               |
      | no entries: a finding instead | unlisted none-findings; unknown line 2                               |

  Scenario: Each crew finding keeps its own fixing commits (P-135 (3c))
    Given PR 707's comments read with gh and the post-review commits of da0fd378..0d60d1d8
    When the pairing code runs on them with da0fd378 in r's place
    Then the seven findings have these fixing commits and classes:
      | finding           | commit   | class         |
      | builtin.go:396    | none     | other         |
      | builtin.go:504    | 66746844 | other         |
      | limits.go:124     | 476ca679 | other         |
      | link.go:289       | 0c5260b5 | reviewed-file |
      | accounts.go:213   | e11d9a5e | reviewed-file |
      | skillset.go:607   | 64270740 | reviewed-file |
      | cliaccount.go:316 | 02e462ec | reviewed-file |
    And no commit is unpaired
    And the pairing and classes are the same when every commit has another author

  Scenario: A change restored later still fails the row (P-135 (4) (v))
    Given a fixture repository where main changes and restores a cited file on both sides of the squash
    And the same fixture without the changes to cited files
    When the row code runs P-135 (4) on both with an empty comment list
    Then the diff from p to main's tip over the review pathspec prints nothing and no diff token is given
    And all five items name M1, M2, ma, mb, m1 and m2 as changed, in that order, and no other commit
    And without those changes all five items read pass
