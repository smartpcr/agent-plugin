@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-safe-rendering-of-model-and-tool-text @setup-compose
Feature: Safe rendering of model and tool text
  C76, the one sanitizer internal/ui/render (DH-D-UICONV-2, DH-ADR-UICONV-4):
  the only path from model or tool text to HTML. Markdown is parsed by goldmark
  with raw HTML off, passed through a bluemonday allow-list and wrapped by
  ui.FromSanitizer in the trusted hx-disable root. Proofs are the committed
  TC-11g corpus goldens, archtest rule 1 over packages the go tool loads, and an
  in-process 4 MiB render. No service, no skip.

  # TC-11g; DH-T-UICONV-7, DH-T-UICONV-8 [proof: golden; deps: ui/render/testdata/corpus/*.golden]
  Scenario: Hostile corpus renders inert
    Given every case in the committed TC-11g corpus
    When render.Markdown renders each case
    Then every output equals its committed golden
    And every output's root element is the single trusted wrapper carrying only class "sanitized" and "hx-disable"
    And below the root no output carries an "hx-*" attribute of any kind
    And below the root no output contains "<script", an "on*=", "id" or "style" attribute, or a "javascript:" or "data:" URL
    And below the root no output contains an "svg", "math", "form" or "iframe" element
    And every attacker-supplied "hx-*" attribute in the corpus sources was stripped

  # TC-10s; DH-T-UICONV-8 [proof: service:go-toolchain; deps: ephemeral package loader]
  Scenario: Only the sanitizer mints SafeHTML from model text
    Given the harness module tree loaded by the go tool
    When archtest rule 1 runs over it
    Then "internal/ui/render" imports goldmark and bluemonday and no other package does
    And ui.FromSanitizer is called only from "internal/ui/render"
    When archtest rule 1 runs over the seeded fixture where "internal/ui/transcript" imports goldmark
    Then the rule fails naming "internal/ui/transcript" importing goldmark
    When the sanitizer-call check runs over the seeded fixture where "internal/ui/transcript" calls ui.FromSanitizer
    Then the check fails naming "internal/ui/transcript/transcript.go"

  # TC-11g; DH-T-UICONV-11 [proof: in-process; deps: none]
  Scenario: Oversized input is bounded
    Given the default render.Config has MaxBytes 1048576
    And a 4 MiB Markdown body with the marker "KEPTMARKER" at byte offset 1000000 and the marker "CUTMARKER" at byte offset 1048577
    When it is rendered
    Then the marker "CUTMARKER" is absent from the output
    And the marker "KEPTMARKER" is present in the output
    And the "truncated" catalogue notice appears exactly once, at the end of the output
