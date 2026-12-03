@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-office-documents-through-libreoffice @setup-inline
Feature: Office Documents through LibreOffice
  Stage 6.7 (DH-S-36, DH-D-MEDIA-1..4, DH-D-CONTEXT-8, TC-23): the office tools
  run operator-installed LibreOffice headless with a bounded output tail, refuse
  with a typed error when it is missing, and the Office skills ship with the
  binary, closing H-11.

  Scenario: Missing LibreOffice is a typed refusal
    Given no soffice on PATH
    When an office tool runs
    Then it returns unavailable naming soffice
    And status missing is published

  Scenario: Fake soffice conversion handled
    Given the fake soffice that answers --version and writes a fixed PDF
    When a DOCX is converted
    Then the result file equals the fake's PDF
    And the process tree is gone after the call
    And the tail is bounded

  Scenario: Office skills ship with the binary
    Given the binary skill provider
    When the catalogue is built
    Then the Office skills are listed with text equal to testdata/skill/office.golden
    And H-11 is closed in the register
