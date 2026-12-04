@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-sidebar-files-and-previews @setup-inline
Feature: Sidebar files and previews
  The sidebar's session actions run on the real dsh web over its modernc SQLite
  store: an archive answers the notice that offers undo, the undo restores the
  session, and a delete removes another (DH-D-UISIDE-2). The store, reopened
  after the host stops, holds what the actions left. The scenario runs the dsh
  built from this checkout on a scratch home over loopback HTTP; nothing is
  skipped.

  The preview routes draw one page per kind of file, each equal to its
  committed golden; an office document on a machine without LibreOffice shows
  the typed office/unavailable panel instead of a PDF (DH-D-UISIDE-6,
  DH-ADR-20). In headless Chromium, a session finishing its turn turns its
  sidebar row unread while a session still running keeps its spinner, over the
  page's live stream (TC-31 browser half, DH-D-UISIDE-1, DH-D-UISIDE-3).

  Scenario: Archive and undo persist
    Given dsh web on a temp home with three sessions
    When the owner archives the first session from the sidebar
    Then the answer is a notice offering undo
    When the owner undoes the archive from the notice
    Then the answer is a notice that the session is restored
    When the owner deletes the second session
    And dsh web stops
    Then the store reopened shows one deleted and two active sessions
    And the first session is not archived

  Scenario: Preview HTML per kind
    Given a session whose workspace holds a fixture file of each preview kind
    And the office service reports LibreOffice was not found on PATH
    When the owner opens the preview of each fixture:
      | golden             | path        | query          | kind     |
      | text               | notes.txt   |                | text     |
      | text-more          | notes.txt   | line=4&as=text | text     |
      | markdown           | README.md   |                | markdown |
      | image              | pixel.png   |                | image    |
      | pdf                | paper.pdf   |                | pdf      |
      | csv                | table.csv   |                | sheet    |
      | xlsx               | book.xlsx   |                | sheet    |
      | xlsx-sheet2        | book.xlsx   | sheet=1        | sheet    |
      | office-unavailable | letter.docx |                | office   |
      | not-text           | blob.bin    |                | text     |
      | sheet-too-large    | huge.csv    |                | sheet    |
    Then every preview answers 200 with the kind in its table row
    And every preview passes the kit lint
    And every preview equals its committed golden
    And the office preview shows the unavailable message with reason "office/unavailable" and embeds no PDF
    And the office PDF route answers 503 with reason "office/unavailable"

  Scenario: Sidebar state in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And the session page of "s1" is open in Chromium with sessions "s3" and "s2" running beside it
    When session "s2" finishes its turn while the page is open
    Then before the finish the rows of "s2" and "s3" showed the running spinner
    And the row of "s2" shows unread without a spinner
    And the row of "s3" still shows running with its spinner
    And the rows changed over the live stream without a reload
