@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-message-catalogue-in-english-and-chinese @setup-compose
Feature: Message catalogue in English and Chinese
  C66, the message catalogue (DH-D-UICORE-7): one typed key per user-visible
  string, its English and Chinese text compiled in through embed.FS, drawn in the
  language host/web resolves per request (lang cookie, then Accept-Language, then
  English). Proofs are in-process: the embedded catalogue, and an in-process
  host/web route table served on httptest recorders. No service, no skip.

  # DH-T-UICORE; TC-08a [proof: in-process; deps: none -- embed.FS]
  Scenario: Every key has both languages
    Given the compiled catalogue
    When the completeness test enumerates the typed keys
    Then each typed key has a non-empty "en" and "zh" value
    And the "en" and "zh" values of each key agree on their format verbs
    And no catalogue entry is orphaned
    And every key host/web and host/stream draw a Problem detail from is a typed key

  # TC-08a [proof: in-process; deps: none -- recorder only]
  Scenario Outline: Language chosen per request
    Given an in-process route table with a page that records its ui.Req and a form action
    When a request with Accept-Language "<accept>" and lang cookie "<cookie>" resolves its ui.Req
    Then its Lang reads "<lang>"
    And a Problem for "web/forgery" renders its detail in "<detail>"
    And the Problem page for "web/forgery" is marked lang "<lang>" and carries the "<detail>" detail

    # A later language (fr) is resolved, and a text it lacks is English; a
    # language with no catalogue (ru) resolves to English.
    Examples:
      | accept | cookie | lang | detail |
      | zh-CN  |        | zh   | zh     |
      |        | en     | en   | en     |
      |        |        | en   | en     |
      | zh-CN  | en     | en   | en     |
      |        | zh     | zh   | zh     |
      | en     | zh     | zh   | zh     |
      | fr-FR  |        | fr   | en     |
      | ru-RU  |        | en   | en     |
