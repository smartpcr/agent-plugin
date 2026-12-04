@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-composer-island-and-completion @setup-inline
Feature: Composer island and completion (Stage 8.3, DH-S-41, TC-29)
  The completion registry (ui/complete) answers "/" and "@" queries over a fake
  catalogue in-process; the draft is the host's record, so a real dsh web on a
  temporary home (modernc SQLite) gives it back unchanged after a restart; and
  the Lexical composer island turns a picked "@" candidate into a chip that undo
  takes back out, in a real headless Chromium (DSH_BROWSER, else the machine's
  Chrome; the preflight fails, never skips).

  # [proof: in-process; deps: none]
  Scenario: Completion candidates
    Given a fake completion catalogue registered in this order:
      | trigger | group     | kind     | items                                                                                                |
      | @       | Sessions  | session  | Docs pass, Migrate src/main                                                                          |
      | /       | Commands  | command  | help, recompile, compact, git:combine, commit, model                                                 |
      | @       | Subagents | subagent | explorer                                                                                             |
      | @       | Files     | file     | src/map.go, README.md, docs/src/main.md, src/cmd/main.go, src/main.go, src/manifest.json, src/util/math.go |
      | /       | Add       | command  | upload, compare                                                                                      |
    When "/com" and "@src/ma" are completed
    Then the candidates for "/com" are, in order:
      | group    | token        | kind    |
      | Add      | /compare     | command |
      | Commands | /commit      | command |
      | Commands | /compact     | command |
      | Commands | /git:combine | command |
      | Commands | /recompile   | command |
    And the candidates for "@src/ma" are, in order:
      | group    | token             | kind    |
      | Files    | @src/main.go      | file    |
      | Files    | @src/manifest.json | file   |
      | Files    | @src/map.go       | file    |
      | Files    | @docs/src/main.md | file    |
      | Sessions | @Migrate src/main | session |
    And no group of either menu is marked failed
    And completing both again gives the same candidates in the same order

  # [proof: service:dsh-process; deps: real `dsh web` with modernc SQLite on a temp home]
  Scenario: Draft survives host restart
    Given the built dsh runs "dsh web" on a fresh temporary home and the owner is signed in
    And a session whose saved draft reads "a half-typed answer, with " followed by the chip of its one attachment "notes.txt"
    When the host is stopped and started again on the same home
    Then the second host is a different process than the first
    And the draft read by a client signed in afresh has the same text as before the restart
    And it lists the same single attachment id as the upload returned
    And its request id is unchanged

  # [proof: service:chromium; deps: hosted Chrome via `DSH_BROWSER`, `browser.Require` preflight]
  Scenario: Chips typed in the Lexical island
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And the composer page with the vendored Lexical island is open and offers the file "@src/main.go" for "@"
    When the user types "see @" and picks the highlighted file with Enter
    And then presses undo
    Then after the pick the editor holds exactly one chip "@src/main.go" and the menu is closed
    And after the pick the message reads "see @src/main.go " and the saved draft says the same
    And picking the file sent no message
    And after undo the editor holds no chip and the message reads "see @"
    And after undo the saved draft reads "see @"
    And the page raised no script error
