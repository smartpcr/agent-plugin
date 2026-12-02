@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-ui-kit-and-core-additions @setup-inline
Feature: UI kit and core additions (Stage 8.2, DH-S-40 part 2, TC-28)
  The pick-list filter (util/textsearch) and the streaming argument reader
  (util/jsonscan) run in-process; the kit pages of ui/kit/dock and ui/menu are
  rendered server-side through ui/gallery and compared with committed goldens,
  with the island scripts' manifest hashes (ui/assets); the composer's
  <dsh-upload> island runs on the testhook dsh web in a real headless Chromium
  (DSH_BROWSER, else the machine's Chrome; the preflight fails, never skips).

  # [proof: in-process; deps: none]
  Scenario: Pick-list filter and argument reader
    Given 200 pick-list candidates, fillers named "cmd-NNN" except these rows:
      | position | name                | description           |
      | 7        | rvfl                |                       |
      | 12       | river flood         |                       |
      | 33       | fl-rv               |                       |
      | 60       | fluvial reviewer    |                       |
      | 99       | rv only             | fl in the description |
      | 120      | variant floor       |                       |
      | 140      | flavour             |                       |
      | 150      | Read Very Fast Lane |                       |
      | 180      | ravel               |                       |
    And a tool call's JSON arguments:
      """
      {"path":"src/ü.go","line":42,"opts":{"a":[1,"}"]},"content":"héllo\nwörld"}
      """
    When the filter runs with "rv fl"
    And the reader consumes the arguments in chunks ending at bytes 4, 14, 28, 46, 64, 69, 77 and 78
    Then the ranked matches are the positions 7, 33, 60, 12, 150, 99
    And the filter gives the same order on every repeated run
    And after each chunk the reader yields the fields complete so far:
      | chunk | fields                  | path     | path whole | content      | content whole | object whole |
      | 1     |                         | -        | no         | -            | no            | no           |
      | 2     |                         | src/     | no         | -            | no            | no           |
      | 3     | path                    | src/ü.go | yes        | -            | no            | no           |
      | 4     | path,line               | src/ü.go | yes        | -            | no            | no           |
      | 5     | path,line,opts          | src/ü.go | yes        | h            | no            | no           |
      | 6     | path,line,opts          | src/ü.go | yes        | héllo        | no            | no           |
      | 7     | path,line,opts,content  | src/ü.go | yes        | héllo\nwörld | yes           | no           |
      | 8     | path,line,opts,content  | src/ü.go | yes        | héllo\nwörld | yes           | yes          |
    And the field "line" reads as the JSON 42 and "opts" as {"a":[1,"}"]}

  # [proof: golden; deps: committed testdata/ui/kit/*.golden]
  Scenario: Rendered kit HTML and island hashes stable
    Given the kit pages "kit/panes", "menu/context", "menu/more" and "menu/contexthost" of the gallery
    When every example of those pages is rendered server-side in each language
    Then each rendered example equals its committed gallery golden
    And the islands the examples draw and the island scripts' hashes equal the golden "testdata/ui/kit/islands.golden"
    And every embedded asset matches its manifest hash

  # [proof: service:chromium; deps: hosted runner Chrome exported as DSH_BROWSER by harness-browser-lane.yml, browser.Require preflight]
  Scenario: Drop and paste upload in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And the testhook dsh web runs on a fresh home with "storage.attachments" mounted and its session page open
    When a 6x4 PNG is pasted into the composer and the file "notes.txt" holding "dropped by the e2e suite" is dropped on it
    Then the composer shows the pending attachments "shot.png" and "notes.txt"
    And the host stored exactly 2 new objects, each with one named link
    And one object is the admitted 6x4 PNG and the other is the dropped text verbatim
    And the chips name "file:<digest>" of the PNG then of the text
    And no tripwire fired on the lane
