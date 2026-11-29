@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-typed-partial-library @setup-compose
Feature: Typed partial library
  C72, the typed partial library ui/kit (DH-D-UIKIT-1): every reusable part of a
  page is a parameter struct with a Validate method and a registered view. A
  struct that fails Validate fails the view, which writes nothing; data is drawn
  as escaped text only. Proofs are in-process: the kit views render into a
  buffer. No service, no skip.

  # DH-T-UIKIT-2; TC-09a [proof: in-process; deps: none]
  Scenario: Button without a name fails validation
    Given a kit.Button whose action is the "session.cancel" request with no label key
    When it is validated
    Then it returns an error naming the missing accessible name of "session.cancel"
    And rendering it fails and writes nothing
    When the button is given the label key "kit.close" and rendered in "en"
    Then the output is a "<button" element labelled "Close"
    And the output carries the route name "session.cancel" and the form token "form-p1"
    And the output passes the kit lint

  # TC-09a, H-8 [proof: in-process; deps: none]
  Scenario: Data renders escaped text only
    Given a kit.Data whose value is "<b>x</b>"
    When it is rendered
    Then the output is exactly "&lt;b&gt;x&lt;/b&gt;"
    And the output contains no element
