@story-harness:DSH-M5 @phase-live-sharing-translation-and-remaining-ui @stage-image-viewer-file-drag-restart-preview-and-six-languages @setup-inline
Feature: Image viewer and file drag
  A sent message's files are drawn under it by ui.chat's gallery (C235,
  DH-D-UICHAT-9) on the product's own session page: host/routes/sessions draws
  the transcript of a session over its modernc SQLite store and answers every
  file from A19's byte route, session.attachment. In headless Chromium the
  gallery's filedrag island opens an image in a modal lightbox on a page that
  loaded no dialog before, its fit view bounds the image by the viewport and
  its actual view draws it at its own pixels in a scrolling stage, a file
  dragged out of the page carries its byte route URL and its reference for the
  composer, and the image's copy writes the host-made PNG to the clipboard
  (M5-TC-45, browser lane).
  The stale-revision refusal of the restart apply is the gate half of
  M5-TC-45, settingspage_test.go's TestApplyRefusedAtStaleRevision.

  @M5-TC-45 @proof:service:chromium @venue:browser-lane
  Scenario: An image opens and a file drags out in Chrome
    Given the browser lane and a transcript with one image and one file
    When the user opens the session page with no dialog loaded
    And the user clicks the image
    Then the lightbox shows the image modal
    And the fit view draws the image within the viewport
    When the user switches the lightbox to actual size
    Then the image is drawn at its own pixels and the stage scrolls
    When the user drags the file
    Then the drag carries the file's byte route URL
    And the byte route answers the file's bytes
    When the user copies the image
    Then the clipboard holds the image as PNG
